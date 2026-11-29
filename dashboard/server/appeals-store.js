// 申诉与解封数据聚合（C4 / task-48）。
//
// 数据源（全部**只读**，来自 BOT_DATA_DIR，生产 /opt/tg-unban-bot）：
//   · events.jsonl      —— appeal（R122+）/ decision / action 事件，当前约 15MB / 42k 行
//   · appeal_data.json  —— { "<userId>": <累计成功申诉次数> }
//   · appeal_state.json —— { "<userId>": { state, action?, target_cid?, ts } }，state=="" 表示无进行中会话
//
// 设计要点：
//   · 15MB 文件**不能**每请求解析：按 mtime+size 缓存（TTL 30s）+ 只读文件末尾 N 字节（默认 32MB）；
//   · 逐行解析、坏行/未知类型直接跳过（events.jsonl 是 append-only，可能写一半）；
//   · 跨群同步会把 action=ban 扇出 10×（实测 18,989/19,049 是 cross_group_sync），
//     所以「人数」必须按 userId 去重，「处罚原因计数」用 decision 事件数（无扇出）；
//   · summarize() 是纯函数（不读文件、不取系统时间），便于单测。
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const SERVER_DIR = path.dirname(fileURLToPath(import.meta.url))
const DEFAULT_DATA_DIR = path.join(SERVER_DIR, '..', 'data')
const DEFAULT_MAX_BYTES = 192 * 1024 * 1024
const CACHE_TTL_MS = 30_000
const DETAIL_MAX = 80
const BAN_REASON_LIMIT = 12
const RECENT_LIMIT = 50
const MAX_BUCKETS = 400 // 防御：极端跨度不至于让 series 爆掉
const CORRELATION_LIMIT = 4096 // 关联决策 Map 上限（30 天日志不能无限增长）
// 桶键固定按 UTC+8 渲染（生产时区 Asia/Shanghai），避免不同机器时区导致前端标签漂移。
const CT_OFFSET_MS = 8 * 60 * 60 * 1000

export const RANGE_KEYS = ['24h', '7d', '30d', 'all']
const RANGES = { '24h': 24 * 3600e3, '7d': 7 * 24 * 3600e3, '30d': 30 * 24 * 3600e3 }
// series 粒度：24h→1h（24 点）；7d→6h（28 点，前端可读）；30d/all→1d。
const GRANULARITY = { '24h': 3600e3, '7d': 6 * 3600e3, '30d': 24 * 3600e3, all: 24 * 3600e3 }
const DECISION_ACTIONS = new Set(['restrict', 'restrict_until', 'ban', 'vote_spam'])
const PUNISH_ACTION_EVENTS = new Set(['restrict', 'restrict_until', 'ban'])
const APPEAL_OUTCOMES = ['received', 'notRestricted', 'groupsListed', 'actionAuto', 'granted', 'rejected', 'limitReached', 'throttled']
const OUTCOME_TO_FUNNEL = {
  received: 'received',
  not_restricted: 'notRestricted',
  groups_listed: 'groupsListed',
  action_auto: 'actionAuto',
  granted: 'granted',
  rejected: 'rejected',
  limit_reached: 'limitReached',
  throttled: 'throttled',
}

let cache = { key: '', at: 0, value: null }
// 响应级缓存：键是「本次 load 的对象 + range + 两个小文件的 mtime/size」。
// 用 WeakMap 挂在 load 结果对象上，load 缓存刷新（文件变了）时旧条目自动失效。
let summaryCache = new WeakMap()

export function resetAppealsCache() {
  cache = { key: '', at: 0, value: null }
  summaryCache = new WeakMap()
}

export function dataDirOf(dataDir) {
  return dataDir || process.env.BOT_DATA_DIR || DEFAULT_DATA_DIR
}

function maxBytesOf(maxBytes) {
  const raw = maxBytes !== undefined ? maxBytes : process.env.APPEALS_MAX_BYTES
  const value = Number(raw)
  return Number.isFinite(value) && value > 0 ? Math.floor(value) : DEFAULT_MAX_BYTES
}

const asString = value => (typeof value === 'string' ? value : '')
const asNumber = value => (typeof value === 'number' && Number.isFinite(value) ? value : 0)

function compactAttributionPayload(raw) {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const ruleId = asString(raw.ruleId).trim()
  if (!ruleId) return raw.executionAttribution === 'unverified' ? { executionAttribution: 'unverified' } : null
  const label = asString(raw.label).trim()
  const score = typeof raw.score === 'number' && Number.isFinite(raw.score) ? raw.score : null
  const evidenceRefs = Array.isArray(raw.evidenceRefs)
    ? raw.evidenceRefs.filter(v => typeof v === 'string' && v.trim()).slice(0, 8).map(v => v.trim())
    : []
  const decisionEventId = asString(raw.decisionEventId)
  const executionEventId = asString(raw.executionEventId)
  const sourceChatId = asNumber(raw.sourceChatId)
  return { ruleId, label, score, evidenceRefs, ...(decisionEventId ? { decisionEventId } : {}),
    ...(executionEventId && sourceChatId ? { executionEventId, sourceChatId } : {}) }
}

// 只保留聚合需要的字段；未知类型/坏时间戳直接丢弃（不参与任何统计）。
export function compactEvent(raw) {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const type = asString(raw.type)
  if (type !== 'appeal' && type !== 'decision' && type !== 'action') return null
  const atMs = Date.parse(asString(raw.at))
  if (!Number.isFinite(atMs)) return null
  const action = asString(raw.action)
  if (type === 'decision' && !DECISION_ACTIONS.has(action)) return null
  if (type === 'action' && !PUNISH_ACTION_EVENTS.has(action)) return null
  const payload = compactAttributionPayload(raw.payload)
  return {
    at: asString(raw.at),
    atMs,
    type,
    userId: asNumber(raw.userId),
    chatId: asNumber(raw.chatId),
    action,
    outcome: asString(raw.outcome),
    detail: asString(raw.detail),
    correlationId: asString(raw.correlationId),
    ...(type === 'decision' && asString(raw.eventId) ? { eventId: raw.eventId } : {}),
    ...(payload ? { payload } : {}),
  }
}

function readTail(file, size, limit) {
  const truncated = size > limit
  const start = truncated ? size - limit : 0
  const length = size - start
  if (length <= 0) return { text: '', truncated, bytesRead: 0 }
  const fd = fs.openSync(file, 'r')
  try {
    const buffer = Buffer.allocUnsafe(length)
    let offset = 0
    while (offset < length) {
      const read = fs.readSync(fd, buffer, offset, length - offset, start + offset)
      if (read <= 0) break
      offset += read
    }
    let text = buffer.subarray(0, offset).toString('utf8')
    // 截断时首行大概率是半截记录：丢掉到第一个换行为止（含多字节字符被切开的残片）。
    if (truncated) {
      const newline = text.indexOf('\n')
      text = newline >= 0 ? text.slice(newline + 1) : ''
    }
    return { text, truncated, bytesRead: offset }
  } finally {
    fs.closeSync(fd)
  }
}

// 读取并解析 events.jsonl（mtime+size 缓存 30s；只读末尾 maxBytes）。
export function loadAppealEvents({ dataDir, maxBytes, ttlMs = CACHE_TTL_MS, now = Date.now() } = {}) {
  const file = path.join(dataDirOf(dataDir), 'events.jsonl')
  const limit = maxBytesOf(maxBytes)
  let stat
  try { stat = fs.statSync(file) } catch {
    return { events: [], truncated: false, badLines: 0, bytesRead: 0, size: 0, maxBytes: limit, missing: true }
  }
  const key = `${file}|${stat.size}|${stat.mtimeMs}|${limit}`
  if (cache.value && cache.key === key && now - cache.at < ttlMs) return cache.value

  const { text, truncated, bytesRead } = readTail(file, stat.size, limit)
  const events = []
  let badLines = 0
  for (const line of text.split('\n')) {
    if (!line.trim()) continue
    let raw
    try { raw = JSON.parse(line) } catch { badLines++; continue }
    const event = compactEvent(raw)
    if (event) events.push(event)
  }
  const value = { events, truncated, badLines, bytesRead, size: stat.size, maxBytes: limit, missing: false }
  cache = { key, at: now, value }
  return value
}

// "rule;score=85;disposition=restrict;账号签名" → { rule, label, score, disposition }
// 非结构化 detail（如 "captcha_pending"）归到 rule="unknown"，不猜测中文名。
export function parseDecisionDetail(detail) {
  const text = String(detail || '')
  const parts = text.split(';').map(part => part.trim())
  const structured = parts.length >= 3 && parts[1].startsWith('score=') && parts[2].startsWith('disposition=')
  const score = structured && /^score=-?\d+$/.test(parts[1]) ? Number(parts[1].slice(6)) : null
  return {
    rule: structured && parts[0] ? parts[0] : 'unknown',
    label: structured && parts[3] ? parts[3] : '',
    score,
    disposition: structured ? parts[2].slice('disposition='.length) : '',
  }
}

export function truncateDetail(value, max = DETAIL_MAX) {
  const text = String(value ?? '')
  return text.length > max ? text.slice(0, max) : text
}

// 桶键：固定 UTC+8；小时/6 小时粒度 → "YYYY-MM-DDTHH:00"，天粒度 → "YYYY-MM-DD"。
export function bucketKey(atMs, granularity) {
  const local = atMs + CT_OFFSET_MS
  const iso = new Date(local).toISOString()
  return granularity >= 24 * 3600e3 ? iso.slice(0, 10) : `${iso.slice(0, 13)}:00`
}

function alignDown(atMs, step) {
  // 在 UTC+8 本地时间轴上对齐（否则 6h 桶会落在 02/08/14/20 这类怪异刻度上）
  return Math.floor((atMs + CT_OFFSET_MS) / step) * step - CT_OFFSET_MS
}

const ratioOf = (numerator, denominator) => (denominator > 0 ? Math.round((numerator / denominator) * 1e4) / 1e4 : 0)

// 只保留最近 limit 条（按 atMs 倒序）：避免对 2~3 万条事件做全量排序（冷路径省 ~10ms）。
function topRecent(list, limit) {
  const out = []
  for (const item of list) {
    if (out.length >= limit && item.atMs <= out[out.length - 1].atMs) continue
    let index = out.length
    while (index > 0 && out[index - 1].atMs < item.atMs) index--
    out.splice(index, 0, item)
    if (out.length > limit) out.pop()
  }
  return out
}

function cumulativeFrom(appealData) {
  const source = appealData && typeof appealData === 'object' && !Array.isArray(appealData) ? appealData : {}
  let users = 0
  let countSum = 0
  for (const value of Object.values(source)) {
    users++
    if (typeof value === 'number' && Number.isFinite(value) && value > 0) countSum += value
  }
  return { users, countSum }
}

function pendingSessions(appealState) {
  const source = appealState && typeof appealState === 'object' && !Array.isArray(appealState) ? appealState : {}
  return Object.values(source).filter(session => session && typeof session === 'object' && asString(session.state) !== '').length
}

// 纯函数：把事件聚合成 /api/appeals/overview 的响应体。
// ── 流式聚合（R140）────────────────────────────────────────
// 30 天事件可能 >100MB：不能「整文件 split + JSON.parse 全保留」，
// 改为按行流式解析、只累加聚合量；内存与文件大小无关（仅保留有界最近列表/桶计数）。
function createAggregator({ range = '7d', now = Date.now(), appealData = {}, appealState = {}, truncated = false } = {}) {
  const key = RANGE_KEYS.includes(range) ? range : '7d'
  const until = now
  const step = GRANULARITY[key]
  return {
    key, until, step, truncated,
    fixedSince: key === 'all' ? -Infinity : until - RANGES[key],
    funnel: { received: 0, notRestricted: 0, groupsListed: 0, actionAuto: 0, granted: 0, rejected: 0, limitReached: 0, throttled: 0, pending: 0 },
    receivedSessions: new Set(),
    appealUserIds: new Set(),
    punishedUserIds: new Set(),
    reasonCounts: new Map(),
    reasonLabels: new Map(),
    grantedCorrelations: new Map(),
    correlationReasons: new Map(),
    decisionsByID: new Map(),
    userChatDecisions: new Map(),
    userDecisions: new Map(),
    resolvedAppealReasons: new WeakMap(),
    recentAppeals: [],
    recentDecisions: [],
    decisionTotal: 0,
    bucketCounts: new Map(),
    earliest: null,
    latest: null,
    appealData,
    appealState,
  }
}

function boundedSet(map, key, value, limit = CORRELATION_LIMIT) {
  map.set(key, value)
  if (map.size > limit) {
    const oldest = map.keys().next().value
    map.delete(oldest)
  }
}

function decisionReasonOf(event) {
  const parsed = parseDecisionDetail(event.detail)
  const payload = event.payload
  const rule = payload?.ruleId || (event.action === 'vote_spam' ? 'vote.spam' : parsed.rule)
  const label = payload?.label || parsed.label
  const score = payload?.score != null ? payload.score : parsed.score
  const evidenceRefs = Array.isArray(payload?.evidenceRefs) && payload.evidenceRefs.length ? payload.evidenceRefs : []
  return { rule, label, score, evidenceRefs }
}

function isHighFalsePositive(grantedCount, unbanRate) {
  return (grantedCount >= 2 && unbanRate >= 0.05) || (grantedCount >= 1 && unbanRate >= 0.1)
}

function pushRecent(list, event, limit) {
  list.push(event)
  if (list.length > limit * 2) list.splice(0, list.length - limit)
}

function bucketOf(agg, atMs) {
  const name = bucketKey(atMs, agg.step)
  let item = agg.bucketCounts.get(name)
  if (!item) {
    item = { received: 0, granted: 0, restricted: 0, banned: 0 }
    agg.bucketCounts.set(name, item)
  }
  return item
}

function penaltyKey(event, kind = 'correlation') {
  const id = kind === 'decision' ? (event.eventId || event.payload?.decisionEventId) : event.correlationId
  const sourceChat = kind === 'decision' && event.payload?.executionEventId ? event.payload.sourceChatId : event.chatId
  return id && event.userId > 0 && sourceChat
    ? JSON.stringify([kind, id, event.userId, sourceChat])
    : ''
}

function accumulateEvent(agg, event) {
  const atMs = Number(event?.atMs)
  if (!Number.isFinite(atMs)) return
  if (agg.earliest === null || atMs < agg.earliest) agg.earliest = atMs
  if (agg.latest === null || atMs > agg.latest) agg.latest = atMs
  if (atMs < agg.fixedSince || atMs > agg.until) return
  const key = penaltyKey(event)
  if (event.type === 'appeal') {
    pushRecent(agg.recentAppeals, event, RECENT_LIMIT)
    const bucket = OUTCOME_TO_FUNNEL[event.outcome]
    if (bucket) agg.funnel[bucket]++
    if (event.outcome === 'received') {
      // 去重到「发起」：优先 correlationId，没有就按用户（机器人侧 appeal 事件不带 correlationId）
      agg.receivedSessions.add(event.correlationId ? `c:${event.correlationId}` : `u:${event.userId}`)
      if (event.userId > 0) agg.appealUserIds.add(event.userId)
    }
    const grantKey = event.payload?.decisionEventId ? penaltyKey(event, 'decision') : key
    if (event.outcome === 'granted' && grantKey) {
      boundedSet(agg.grantedCorrelations, grantKey, Math.max(atMs, agg.grantedCorrelations.get(grantKey) || 0))
    }
    // R151 规则归因优先级：1) appeal.payload.ruleId 2) correlationId 3) 同用户最近处罚决策（仅终态）
    let resolved = null
    if (event.payload?.ruleId) {
      resolved = {
        rule: event.payload.ruleId,
        label: event.payload.label || agg.reasonLabels.get(event.payload.ruleId) || '',
        score: event.payload.score ?? null,
        evidenceRefs: Array.isArray(event.payload.evidenceRefs) ? event.payload.evidenceRefs : [],
      }
    } else if (key && agg.correlationReasons.get(key)?.atMs <= atMs) {
      resolved = decisionReasonOf(agg.correlationReasons.get(key))
    } else if (!event.payload?.executionAttribution && (event.outcome === 'granted' || event.outcome === 'rejected') && event.userId > 0) {
      const dec = (event.chatId ? agg.userChatDecisions.get(`${event.userId}:${event.chatId}`) : null) || agg.userDecisions.get(event.userId) || null
      if (dec && dec.atMs <= atMs) resolved = decisionReasonOf(dec)
    }
    if (resolved) agg.resolvedAppealReasons.set(event, resolved)
    const b = bucketOf(agg, atMs)
    if (event.outcome === 'received') b.received++
    else if (event.outcome === 'granted') b.granted++
    return
  }
  if (event.type === 'decision') {
    pushRecent(agg.recentDecisions, event, RECENT_LIMIT)
    agg.decisionTotal++
    const idKey = penaltyKey(event, 'decision')
    if (idKey) boundedSet(agg.decisionsByID, idKey, event)
    if (key) {
      boundedSet(agg.correlationReasons, key, agg.correlationReasons.has(key) ? null : event)
    }
    if (event.userId > 0) {
      boundedSet(agg.userDecisions, event.userId, event)
      if (event.chatId) boundedSet(agg.userChatDecisions, `${event.userId}:${event.chatId}`, event)
    }
    const parsed = decisionReasonOf(event)
    agg.reasonCounts.set(parsed.rule, (agg.reasonCounts.get(parsed.rule) || 0) + 1)
    if (parsed.label && !agg.reasonLabels.has(parsed.rule)) agg.reasonLabels.set(parsed.rule, parsed.label)
    if (event.userId > 0) agg.punishedUserIds.add(event.userId)
    const b = bucketOf(agg, atMs)
    if (event.action === 'ban') b.banned++
    else if (event.action !== 'vote_spam') b.restricted++
    return
  }
  // action：处罚执行事件（可能被跨群同步扇出），只按 userId 去重计人数
  if (event.userId > 0) agg.punishedUserIds.add(event.userId)
}

function finalizeSummary(agg) {
  const { key, until, step } = agg
  const since = key === 'all' ? (agg.earliest === null ? until - RANGES['30d'] : agg.earliest) : agg.fixedSince
  agg.funnel.received = agg.receivedSessions.size
  const sessions = pendingSessions(agg.appealState)
  agg.funnel.pending = sessions
  const cumulative = cumulativeFrom(agg.appealData)
  const punishedUsers = agg.punishedUserIds.size
  const appealUsers = agg.appealUserIds.size

  const grantedByRule = new Map()
  const matchedDecisions = new Set()
  for (const [key, grantedAt] of agg.grantedCorrelations) {
    const decision = agg.decisionsByID.get(key) || agg.correlationReasons.get(key)
    if (!decision || decision.atMs > grantedAt) continue
    const identity = penaltyKey(decision, 'decision') || decision
    if (matchedDecisions.has(identity)) continue
    matchedDecisions.add(identity)
    const { rule } = decisionReasonOf(decision)
    grantedByRule.set(rule, (grantedByRule.get(rule) || 0) + 1)
  }

  const banReasons = [...agg.reasonCounts.entries()]
    .map(([rule, count]) => {
      const grantedCount = grantedByRule.get(rule) || 0
      const unbanRate = ratioOf(grantedCount, count)
      return {
        rule,
        label: agg.reasonLabels.get(rule) || '',
        count,
        ratio: ratioOf(count, agg.decisionTotal),
        grantedCount,
        unbanRate,
        highFalsePositive: isHighFalsePositive(grantedCount, unbanRate),
      }
    })
    .sort((a, b) => b.count - a.count || String(a.rule).localeCompare(String(b.rule)))
  const topReasons = banReasons.slice(0, BAN_REASON_LIMIT)
  const restItems = banReasons.slice(BAN_REASON_LIMIT)
  const restCount = restItems.reduce((sum, item) => sum + item.count, 0)
  if (restCount > 0) {
    const restGranted = restItems.reduce((sum, item) => sum + item.grantedCount, 0)
    const restUnbanRate = ratioOf(restGranted, restCount)
    topReasons.push({
      rule: 'other',
      label: '其他',
      count: restCount,
      ratio: ratioOf(restCount, agg.decisionTotal),
      grantedCount: restGranted,
      unbanRate: restUnbanRate,
      highFalsePositive: isHighFalsePositive(restGranted, restUnbanRate),
    })
  }

  const series = []
  const firstBucket = alignDown(since, step)
  for (let at = firstBucket; at <= until && series.length < MAX_BUCKETS; at += step) {
    const name = bucketKey(at, step)
    const counts = agg.bucketCounts.get(name) || { received: 0, granted: 0, restricted: 0, banned: 0 }
    series.push({ bucket: name, received: counts.received, granted: counts.granted, restricted: counts.restricted, banned: counts.banned })
  }

  const recentAppeals = [...agg.recentAppeals]
    .sort((a, b) => b.atMs - a.atMs)
    .slice(0, RECENT_LIMIT)
    .map(event => {
      const decision = agg.correlationReasons.get(penaltyKey(event))
      const resolved = agg.resolvedAppealReasons.get(event) || (decision && decision.atMs <= event.atMs ? decisionReasonOf(decision) : null)
      return {
        at: event.at,
        userId: event.userId,
        action: event.action,
        outcome: event.outcome,
        detail: truncateDetail(event.detail),
        ...(event.payload?.executionAttribution || event.payload?.executionEventId
          ? { executionAttribution: event.payload.executionEventId ? 'verified' : 'unverified' } : {}),
        reason: resolved
          ? {
              rule: resolved.rule,
              label: resolved.label || agg.reasonLabels.get(resolved.rule) || '',
              ...(resolved.score != null ? { score: resolved.score } : {}),
              ...(resolved.evidenceRefs?.length ? { evidenceRefs: resolved.evidenceRefs } : {}),
            }
          : null,
      }
    })
  const recentPunished = [...agg.recentDecisions]
    .sort((a, b) => b.atMs - a.atMs)
    .slice(0, RECENT_LIMIT)
    .map(event => {
      const parsed = decisionReasonOf(event)
      return { at: event.at, userId: event.userId, rule: parsed.rule, label: parsed.label, score: parsed.score, action: event.action }
    })

  const earliest = agg.earliest
  return {
    schemaVersion: 1,
    generatedAt: new Date(until).toISOString(),
    range: {
      key,
      since: new Date(since).toISOString(),
      until: new Date(until).toISOString(),
      truncated: Boolean(agg.truncated),
      // 实际可用数据区间（日志保留上限内）：用于前端提示"所选范围大于日志覆盖时以实际区间为准"。
      dataFrom: earliest === null ? null : new Date(earliest).toISOString(),
      dataTo: agg.latest === null ? null : new Date(agg.latest).toISOString(),
      coverageLimited: earliest !== null && since < earliest,
    },
    funnel: agg.funnel,
    kpis: {
      appealUsers,
      punishedUsers,
      appealRate: ratioOf(appealUsers, punishedUsers),
      successRate: ratioOf(agg.funnel.granted, agg.funnel.received),
      cumulativeUsers: cumulative.users,
      cumulativeCountSum: cumulative.countSum,
      inProgressSessions: sessions,
    },
    banReasons: topReasons,
    series,
    recentAppeals,
    recentPunished,
  }
}

// 纯函数入口（测试/小窗口）：事件数组 → 聚合响应。行为与 R139 及以前完全一致。
export function summarize({ events = [], range = '7d', now = Date.now(), appealData = {}, appealState = {}, truncated = false } = {}) {
  const agg = createAggregator({ range, now, appealData, appealState, truncated })
  for (const event of Array.isArray(events) ? events : []) accumulateEvent(agg, event)
  return finalizeSummary(agg)
}

// 流式入口（生产路由）：只读 events.jsonl 尾部 maxBytes，按行解析并聚合。
const fileSummaryCache = new Map()
export function summarizeFile({ dataDir, range = '7d', now = Date.now(), maxBytes, ttlMs = CACHE_TTL_MS } = {}) {
  const dir = dataDirOf(dataDir)
  const file = path.join(dir, 'events.jsonl')
  const limit = maxBytesOf(maxBytes)
  const key = RANGE_KEYS.includes(range) ? range : '7d'
  const dataSig = `${fileSig(path.join(dir, 'appeal_data.json'))}|${fileSig(path.join(dir, 'appeal_state.json'))}`
  let stat = null
  try { stat = fs.statSync(file) } catch {}
  const cacheKey = `${file}|${stat ? `${stat.size}:${stat.mtimeMs}` : 'missing'}|${limit}|${key}|${dataSig}`
  const hit = fileSummaryCache.get(cacheKey)
  if (hit && now - hit.at < ttlMs) return hit.value

  const agg = createAggregator({
    range: key,
    now,
    appealData: readJsonFile(path.join(dir, 'appeal_data.json')) || {},
    appealState: readJsonFile(path.join(dir, 'appeal_state.json')) || {},
  })
  if (!stat) {
    const value = finalizeSummary(agg)
    fileSummaryCache.set(cacheKey, { at: now, value })
    return value
  }

  const truncated = stat.size > limit
  agg.truncated = truncated
  const start = truncated ? stat.size - limit : 0
  const end = stat.size
  const fd = fs.openSync(file, 'r')
  const chunk = Buffer.allocUnsafe(1 << 20)
  let carry = Buffer.alloc(0)
  let skipPartialFirstLine = truncated
  let readBytes = 0
  try {
    while (start + readBytes < end) {
      const want = Math.min(chunk.length, end - start - readBytes)
      const n = fs.readSync(fd, chunk, 0, want, start + readBytes)
      if (n <= 0) break
      readBytes += n
      let data = carry.length ? Buffer.concat([carry, chunk.subarray(0, n)]) : chunk.subarray(0, n)
      // 从文件中间开始时，首行是半截记录：跳到第一个换行之后。
      if (skipPartialFirstLine) {
        const nl = data.indexOf(0x0a)
        if (nl < 0) { carry = Buffer.alloc(0); continue }
        data = data.subarray(nl + 1)
        skipPartialFirstLine = false
      }
      let lineStart = 0
      for (let i = 0; i < data.length; i++) {
        if (data[i] !== 0x0a) continue
        const line = data.subarray(lineStart, i).toString('utf8')
        lineStart = i + 1
        if (!line.trim()) continue
        let raw
        try { raw = JSON.parse(line) } catch { continue }
        const event = compactEvent(raw)
        if (event) accumulateEvent(agg, event)
      }
      carry = data.subarray(lineStart)
    }
    if (carry.length) {
      const line = carry.toString('utf8')
      if (line.trim()) {
        try {
          const event = compactEvent(JSON.parse(line))
          if (event) accumulateEvent(agg, event)
        } catch {}
      }
    }
  } finally {
    fs.closeSync(fd)
  }

  const value = finalizeSummary(agg)
  fileSummaryCache.set(cacheKey, { at: now, value })
  if (fileSummaryCache.size > 8) {
    const oldestKey = fileSummaryCache.keys().next().value
    if (oldestKey !== cacheKey) fileSummaryCache.delete(oldestKey)
  }
  return value
}

export const APPEALS_DETAIL_MAX = DETAIL_MAX
export { DEFAULT_MAX_BYTES, CACHE_TTL_MS }

// ── IO 包装 + 响应级缓存（供路由直接调用） ──
function fileSig(file) {
  try { const stat = fs.statSync(file); return `${stat.size}:${stat.mtimeMs}` } catch { return 'none' }
}

function readJsonFile(file) {
  try { return JSON.parse(fs.readFileSync(file, 'utf8')) } catch { return null }
}

// 组装 /api/appeals/overview 的响应体。
//   · events 解析结果由 loadAppealEvents 缓存（mtime+size，TTL 30s）；
//   · 汇总结果再缓存一层（键：本次 load 对象 + range + appeal_data/appeal_state 的 mtime+size），
//     命中时**不做任何遍历**，保证缓存命中首字节 < 5ms；TTL 同为 30s，generatedAt 最多落后 30s。
export function buildOverview({ dataDir, range = '7d', now = Date.now() } = {}) {
  // R140：改为流式聚合（30 天日志可能 >100MB，不能整体载入内存）；
  // 缓存键含文件 size/mtime/range/appeal 文件签名，命中不做任何遍历。
  return summarizeFile({ dataDir, range, now })
}
