import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import {
  bucketKey,
  compactEvent,
  loadAppealEvents,
  parseDecisionDetail,
  resetAppealsCache,
  summarize,
  truncateDetail,
} from '../server/appeals-store.js'

// C4 / task-48：/api/appeals/overview 的聚合口径与契约。
// 口径要点：跨群同步会把 action=ban 扇出 10× → 人数按 userId 去重；
// 处罚原因计数用 decision 事件数（无扇出）；funnel.received 按会话去重。

const dashboardRoot = fs.existsSync(path.resolve('server/index.js')) ? path.resolve('.') : path.resolve('dashboard')
const tmp = prefix => fs.mkdtempSync(path.join(os.tmpdir(), prefix))
const freePort = () => new Promise(resolve => { const server = net.createServer(); server.listen(0, '127.0.0.1', () => { const port = server.address().port; server.close(() => resolve(port)) }) })

const NOW = Date.parse('2026-10-20T12:00:00Z')
const iso = ms => new Date(ms).toISOString()
const toLines = list => list.map(item => (typeof item === "string" ? item : JSON.stringify(item))).join("\n")
const HOUR = 3600e3
const DAY = 24 * HOUR

// 构造 events.jsonl 的原始行（与机器人侧 telemetry.Event 字段一致）
const appealEvent = (atMs, overrides = {}) => ({ schemaVersion: 1, at: iso(atMs), type: 'appeal', chatId: -1001, userId: 1, action: 'unban', outcome: 'received', detail: 'start', ...overrides })
const decisionEvent = (atMs, action, detail, overrides = {}) => ({ schemaVersion: 1, at: iso(atMs), type: 'decision', chatId: -1001, userId: 1, action, outcome: 'queued', detail, ...overrides })
const actionEvent = (atMs, action, detail, overrides = {}) => ({ schemaVersion: 1, at: iso(atMs), type: 'action', chatId: -1001, userId: 1, action, outcome: 'success', detail, ...overrides })

// 固定夹具：覆盖 funnel 全部 outcome、去重、扇出、坏行、未知类型、窗口外事件、correlation 关联。
// 纯函数用例用固定时钟 NOW；BFF 集成用例必须用**真实当前时间**做基准（server 进程用 Date.now()
// 过滤窗口，固定未来时间会被判为窗口外）。
function fixtureLines(base = NOW) {
  const recent = base - 2 * HOUR
  const older = base - 3 * DAY
  const outsideWindow = base - 20 * DAY
  return [
    appealEvent(recent, { userId: 1, outcome: 'received' }),
    appealEvent(recent + 60e3, { userId: 2, outcome: 'received' }),
    appealEvent(recent + 120e3, { userId: 1, outcome: 'received' }), // 同一用户再次 /start：会话去重
    appealEvent(recent + 180e3, { userId: 3, outcome: 'not_restricted', action: 'none', detail: 'no_restriction' }),
    appealEvent(recent + 240e3, { userId: 4, outcome: 'groups_listed', action: 'none', detail: 'list' }),
    appealEvent(recent + 300e3, { userId: 5, outcome: 'action_auto', detail: 'auto' }),
    appealEvent(recent + 360e3, { userId: 1, outcome: 'granted', detail: 'ok', correlationId: 'corr-1' }),
    appealEvent(recent + 420e3, { userId: 6, outcome: 'rejected', detail: 'cooldown' }),
    appealEvent(recent + 480e3, { userId: 7, outcome: 'limit_reached', detail: 'max_success_count' }),
    appealEvent(recent + 540e3, { userId: 8, outcome: 'throttled', detail: 'burst' }),
    decisionEvent(recent + 360e3, 'restrict', 'profile.account-signature;score=85;disposition=restrict;账号签名', { userId: 1, correlationId: 'corr-1' }),
    decisionEvent(recent + 400e3, 'ban', 'content.probe;score=92;disposition=ban;特殊词试探', { userId: 3 }),
    decisionEvent(recent + 460e3, 'ban', 'content.probe;score=88;disposition=ban;特殊词试探', { userId: 4 }),
    decisionEvent(recent + 500e3, 'restrict', 'captcha_pending', { userId: 5 }), // 非结构化 detail
    actionEvent(recent + 400e3, 'ban', 'cross_group_sync', { userId: 3 }), // 同一用户的跨群扇出
    actionEvent(recent + 401e3, 'ban', 'cross_group_sync', { userId: 3 }),
    actionEvent(older, 'restrict_until', 'vote', { userId: 9 }),
    decisionEvent(outsideWindow, 'ban', 'content.probe;score=99;disposition=ban;特殊词试探', { userId: 99 }),
    '{"type":"scoring","at":"2026-10-20T09:00:00Z","action":"final"}', // 未知类型：忽略
    '{not valid json', // 坏行：跳过
    '',
  ]
}

function loadFixtureFile(extraLines = []) {
  const dir = tmp('tg-appeals-fixture-')
  fs.writeFileSync(path.join(dir, 'events.jsonl'), `${toLines([...fixtureLines(), ...extraLines])}\n`)
  return dir
}

test('summarize：funnel / kpis / banReasons / recent 与夹具一致（7d）', () => {
  const dir = loadFixtureFile()
  const loaded = loadAppealEvents({ dataDir: dir })
  assert.equal(loaded.badLines, 1, '坏行应被跳过并计数')
  assert.equal(loaded.events.length, 18, '只保留 appeal/decision(restrict|ban)/action(restrict|ban) 且时间可解析的事件（含窗口外 1 条，窗口在 summarize 里切）')

  const out = summarize({ events: loaded.events, range: '7d', now: NOW, appealData: { u1: 3, u2: 2, u3: 0 }, appealState: { 1: { state: 'confirm' }, 2: { state: '' }, 3: { state: 'group' } }, truncated: false })

  assert.equal(out.schemaVersion, 1)
  assert.deepEqual(Object.keys(out).sort(), ['banReasons', 'funnel', 'generatedAt', 'kpis', 'range', 'recentAppeals', 'recentPunished', 'schemaVersion', 'series'])
  assert.equal(out.range.key, '7d')
  assert.equal(out.range.since, iso(NOW - 7 * DAY))
  assert.equal(out.range.until, iso(NOW))
  assert.equal(out.range.truncated, false)
  assert.equal(typeof out.range.dataFrom, 'string')
  // 覆盖提示：夹具事件覆盖 7d 窗口内 → 不触发"日志覆盖不足"；字段类型必须存在
  assert.equal(typeof out.range.coverageLimited, 'boolean')

  // funnel：received 按会话去重（u1 两次 /start 只算 1）；其余按 outcome 计数
  assert.deepEqual(out.funnel, { received: 2, notRestricted: 1, groupsListed: 1, actionAuto: 1, granted: 1, rejected: 1, limitReached: 1, throttled: 1, pending: 2 })
  // kpis：punishedUsers 按 userId 去重（u3 的两条跨群 ban 扇出 + decision 只算 1 人）
  assert.deepEqual(out.kpis, { appealUsers: 2, punishedUsers: 5, appealRate: 0.4, successRate: 0.5, cumulativeUsers: 3, cumulativeCountSum: 5, inProgressSessions: 2 })

  // banReasons：decision 事件数聚合（4 条），按 count 降序，label 取第 4 段；含 R151 解封归因与误杀率
  assert.deepEqual(out.banReasons, [
    { rule: 'content.probe', label: '特殊词试探', count: 2, ratio: 0.5, grantedCount: 0, unbanRate: 0, highFalsePositive: false },
    { rule: 'profile.account-signature', label: '账号签名', count: 1, ratio: 0.25, grantedCount: 1, unbanRate: 1, highFalsePositive: true },
    { rule: 'unknown', label: '', count: 1, ratio: 0.25, grantedCount: 0, unbanRate: 0, highFalsePositive: false },
  ])
  // recentAppeals：窗口内 10 条 appeal 事件，按时间倒序；correlationId 关联到 decision 的 reason
  assert.equal(out.recentAppeals.length, 10)
  assert.equal(out.recentAppeals[0].userId, 8)
  const granted = out.recentAppeals.find(item => item.outcome === 'granted')
  assert.deepEqual(granted.reason, { rule: 'profile.account-signature', label: '账号签名', score: 85 })
  assert.equal(granted.detail, 'ok')
  assert.equal(out.recentAppeals[0].reason, null)
  // recentPunished：窗口内 4 条 decision，最新在前
  assert.equal(out.recentPunished.length, 4)
  assert.deepEqual(out.recentPunished[0], { at: iso(NOW - 2 * HOUR + 500e3), userId: 5, rule: 'unknown', label: '', score: null, action: 'restrict' })
  assert.deepEqual(out.recentPunished.at(-1), { at: iso(NOW - 2 * HOUR + 360e3), userId: 1, rule: 'profile.account-signature', label: '账号签名', score: 85, action: 'restrict' })
})

test('summarize：range=24h 只统计窗口内；range=all 拉全量并回退到最早事件', () => {
  const dir = loadFixtureFile()
  const loaded = loadAppealEvents({ dataDir: dir })
  const day = summarize({ events: loaded.events, range: '24h', now: NOW, appealData: {}, appealState: {} })
  assert.equal(day.range.key, '24h')
  assert.equal(day.range.since, iso(NOW - DAY))
  assert.equal(day.funnel.received, 2)
  // u9 的 restrict_until 在 3 天前 → 24h 窗口内不存在
  assert.equal(day.kpis.punishedUsers, 4)

  const all = summarize({ events: loaded.events, range: 'all', now: NOW, appealData: {}, appealState: {} })
  assert.equal(all.range.key, 'all')
  // all：since = 最早事件（20 天前的那条 ban）
  assert.equal(all.range.since, iso(NOW - 20 * DAY))
  assert.equal(all.kpis.punishedUsers, 6) // 加上 u99
  assert.deepEqual(all.banReasons[0], { rule: 'content.probe', label: '特殊词试探', count: 3, ratio: 0.6, grantedCount: 0, unbanRate: 0, highFalsePositive: false })

  // 非法 range → 归一化为 7d（前端传错不至于 500）
  const fallback = summarize({ events: loaded.events, range: 'bogus', now: NOW })
  assert.equal(fallback.range.key, '7d')
})

test('summarize：series 桶粒度与桶键（24h→小时 / 7d→6h / 30d→天）', () => {
  const dir = loadFixtureFile()
  const loaded = loadAppealEvents({ dataDir: dir })
  const day = summarize({ events: loaded.events, range: '24h', now: NOW })
  assert.equal(day.series.length, 25, '24h 窗口含 25 个整点边界')
  assert.match(day.series[0].bucket, /^\d{4}-\d{2}-\d{2}T\d{2}:00$/)
  assert.deepEqual(Object.keys(day.series[0]).sort(), ['banned', 'bucket', 'granted', 'received', 'restricted'])

  const week = summarize({ events: loaded.events, range: '7d', now: NOW })
  assert.equal(week.series.length, 29, '7d = 28×6h + 边界')
  const totals = field => week.series.reduce((sum, item) => sum + item[field], 0)
  // 桶计数是**事件级**（funnel.received 才是会话去重）：u1 两次 /start + u2 一次 = 3
  assert.equal(totals('received'), 3, 'received 事件数为 3')
  assert.equal(totals('granted'), 1)
  assert.equal(totals('restricted'), 2, 'restricted 用 decision 事件数（不含跨群扇出）')
  assert.equal(totals('banned'), 2, 'banned 用 decision 事件数（不含跨群扇出）')
  const hot = week.series.find(item => item.received > 0)
  assert.ok(hot, '应存在含申诉的桶')
  assert.equal(hot.received, 3, '夹具事件集中在同一 6h 桶')

  const month = summarize({ events: loaded.events, range: '30d', now: NOW })
  assert.equal(month.series.length, 31)
  assert.match(month.series[0].bucket, /^\d{4}-\d{2}-\d{2}$/)

  // 桶键固定按 UTC+8：UTC 2026-10-20T09:00 → 桶标签 17:00（小时粒度）
  assert.equal(bucketKey(Date.parse('2026-10-20T09:00:00Z'), HOUR), '2026-10-20T17:00')
  assert.equal(bucketKey(Date.parse('2026-10-20T09:30:00Z'), DAY), '2026-10-20')
  assert.equal(bucketKey(Date.parse('2026-10-19T20:00:00Z'), DAY), '2026-10-20', 'UTC 20:00 = 北京次日 04:00')
})

test('compactEvent / parseDecisionDetail / truncateDetail：稳健解析与隐私截断', () => {
  assert.equal(compactEvent(null), null)
  assert.equal(compactEvent({ type: 'scoring', at: iso(NOW) }), null, '未知类型忽略')
  assert.equal(compactEvent({ type: 'decision', at: iso(NOW), action: 'warn' }), null, 'decision 只收 restrict/ban')
  assert.equal(compactEvent({ type: 'action', at: iso(NOW), action: 'delete' }), null, 'action 只收处罚类')
  assert.equal(compactEvent({ type: 'appeal', at: 'not-a-date', outcome: 'received' }), null, '坏时间戳忽略')
  const compact = compactEvent({ type: 'appeal', at: iso(NOW), userId: 7, outcome: 'granted', detail: 'ok', correlationId: 'c1' })
  assert.deepEqual(compact, { at: iso(NOW), atMs: NOW, type: 'appeal', userId: 7, chatId: 0, action: '', outcome: 'granted', detail: 'ok', correlationId: 'c1' })

  assert.deepEqual(parseDecisionDetail('profile.account-signature;score=85;disposition=restrict;账号签名'), { rule: 'profile.account-signature', label: '账号签名', score: 85, disposition: 'restrict' })
  assert.deepEqual(parseDecisionDetail('content.probe;score=100;disposition=ban'), { rule: 'content.probe', label: '', score: 100, disposition: 'ban' })
  assert.deepEqual(parseDecisionDetail('captcha_pending'), { rule: 'unknown', label: '', score: null, disposition: '' })
  assert.deepEqual(parseDecisionDetail(''), { rule: 'unknown', label: '', score: null, disposition: '' })

  const long = 'x'.repeat(200)
  assert.equal(truncateDetail(long).length, 80)
  assert.equal(truncateDetail('ok'), 'ok')

  const out = summarize({ events: [compactEvent({ type: 'appeal', at: iso(NOW), userId: 1, outcome: 'received', detail: long })], range: '7d', now: NOW })
  assert.equal(out.recentAppeals[0].detail.length, 80, '响应里的 detail 必须截断到 80 字符')
})

test('summarize：R151 payload 规则归因与高误杀标红阈值', () => {
  const events = [
    compactEvent(decisionEvent(NOW - 3 * HOUR, 'restrict', 'keyword.ac;score=90;disposition=restrict;关键词命中', { userId: 101, correlationId: 'attributed' })),
    compactEvent(decisionEvent(NOW - 2 * HOUR, 'restrict', 'keyword.ac;score=92;disposition=restrict;关键词命中', { userId: 102 })),
    compactEvent(appealEvent(NOW - HOUR, {
      userId: 101,
      correlationId: 'attributed',
      outcome: 'granted',
      detail: 'ok',
      payload: { ruleId: 'keyword.ac', label: '关键词命中', score: 90, evidenceRefs: ['keyword.ac', 'context.new-account'] },
    })),
  ]
  const out = summarize({ events, range: '24h', now: NOW })
  assert.deepEqual(out.banReasons, [
    { rule: 'keyword.ac', label: '关键词命中', count: 2, ratio: 1, grantedCount: 1, unbanRate: 0.5, highFalsePositive: true },
  ])
  assert.deepEqual(out.recentAppeals[0].reason, {
    rule: 'keyword.ac',
    label: '关键词命中',
    score: 90,
    evidenceRefs: ['keyword.ac', 'context.new-account'],
  })
})

test('loadAppealEvents：mtime+size 缓存、APPEALS_MAX_BYTES 尾读与 truncated、缺文件兜底', () => {
  const dir = tmp('tg-appeals-load-')
  const file = path.join(dir, 'events.jsonl')
  fs.writeFileSync(file, `${Array.from({ length: 50 }, (_, i) => JSON.stringify(appealEvent(NOW - i * 60e3, { userId: i + 1 }))).join('\n')}\n`)
  resetAppealsCache()

  const first = loadAppealEvents({ dataDir: dir })
  assert.equal(first.events.length, 50)
  assert.equal(first.truncated, false)
  // TTL 内、文件未变 → 返回同一缓存对象（不再读盘/解析）
  assert.equal(loadAppealEvents({ dataDir: dir }), first, 'TTL 内应返回同一缓存对象')

  // 文件追加（mtime+size 变化）→ 立即失效并重读，不依赖 TTL
  fs.appendFileSync(file, `${JSON.stringify(appealEvent(NOW + 60e3, { userId: 99 }))}\n`)
  const appended = loadAppealEvents({ dataDir: dir })
  assert.equal(appended.events.length, 51, 'size 变化应立即重读')
  assert.notEqual(appended, first)

  // TTL 过期（now 往后推）→ 即使文件没变也重新读
  const refreshed = loadAppealEvents({ dataDir: dir, now: Date.now() + 60_000 })
  assert.equal(refreshed.events.length, 51)
  assert.notEqual(refreshed, appended)

  // 尾读截断：maxBytes 很小 → truncated=true，且不会因为首行半截而崩
  resetAppealsCache()
  const tiny = loadAppealEvents({ dataDir: dir, maxBytes: 300 })
  assert.equal(tiny.truncated, true)
  assert.ok(tiny.bytesRead <= 300)
  assert.ok(tiny.events.length > 0 && tiny.events.length < 51, '只解析末尾若干条')
  assert.ok(tiny.events.every(event => Number.isFinite(event.atMs)))

  // 缺文件 → 空结果、不抛
  resetAppealsCache()
  const missing = loadAppealEvents({ dataDir: path.join(dir, 'nope') })
  assert.deepEqual(missing.events, [])
  assert.equal(missing.missing, true)
  assert.equal(missing.truncated, false)
})

// ── BFF 集成：真实 spawn server + temp BOT_DATA_DIR ──

async function startAppealsBff(t, dataDir, env = {}) {
  const port = await freePort()
  const child = spawn(process.execPath, ['server/index.js'], {
    cwd: dashboardRoot,
    env: {
      ...process.env, PORT: String(port), NODE_ENV: 'production', DASHBOARD_AUTH_TOKEN: 'appeals-token',
      BOT_DATA_DIR: dataDir, BOT_SERVICE_FILE: path.join(dataDir, 'missing.service'), ...env,
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  })
  t.after(() => child.kill('SIGTERM'))
  await new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error('dashboard timeout')), 5000)
    child.stdout.on('data', chunk => { if (String(chunk).includes('监听')) { clearTimeout(timer); resolve() } })
    child.once('exit', code => reject(new Error(`dashboard exited ${code}`)))
  })
  return { base: `http://127.0.0.1:${port}`, headers: { Authorization: 'Bearer appeals-token' } }
}

function writeDataDir(files) {
  const dir = tmp('tg-appeals-data-')
  for (const [name, content] of Object.entries(files)) fs.writeFileSync(path.join(dir, name), content)
  return dir
}

test('/api/appeals/overview：契约字段、口径、range、坏行跳过（真实 BFF）', async t => {
  const dir = writeDataDir({
    'events.jsonl': `${toLines(fixtureLines(Date.now()))}\n`,
    'appeal_data.json': JSON.stringify({ 1: 3, 2: 2, 3: 0 }),
    'appeal_state.json': JSON.stringify({ 1: { state: 'confirm' }, 2: { state: '' }, 3: { state: 'group' } }),
  })
  const { base, headers } = await startAppealsBff(t, dir)

  const response = await fetch(`${base}/api/appeals/overview?range=7d`, { headers })
  assert.equal(response.status, 200)
  const body = await response.json()
  // 契约字段（前端已按此实现）
  assert.deepEqual(Object.keys(body).sort(), ['banReasons', 'funnel', 'generatedAt', 'kpis', 'range', 'recentAppeals', 'recentPunished', 'schemaVersion', 'series'])
  assert.deepEqual(Object.keys(body.funnel).sort(), ['actionAuto', 'granted', 'groupsListed', 'limitReached', 'notRestricted', 'pending', 'received', 'rejected', 'throttled'])
  assert.deepEqual(Object.keys(body.kpis).sort(), ['appealRate', 'appealUsers', 'cumulativeCountSum', 'cumulativeUsers', 'inProgressSessions', 'punishedUsers', 'successRate'])
  assert.deepEqual(Object.keys(body.range).sort(), ['coverageLimited', 'dataFrom', 'dataTo', 'key', 'since', 'truncated', 'until'])
  assert.equal(body.schemaVersion, 1)
  assert.match(body.generatedAt, /^\d{4}-\d{2}-\d{2}T/)

  assert.equal(body.funnel.received, 2)
  assert.equal(body.funnel.granted, 1)
  assert.equal(body.funnel.pending, 2)
  assert.equal(body.kpis.punishedUsers, 5, '跨群扇出按 userId 去重')
  assert.equal(body.kpis.cumulativeUsers, 3)
  assert.equal(body.kpis.cumulativeCountSum, 5)
  assert.equal(body.banReasons[0].rule, 'content.probe')
  assert.equal(body.banReasons[0].count, 2)
  assert.ok(body.recentAppeals.length > 0 && body.recentPunished.length > 0)
  // 隐私：不返回部署路径/令牌/消息原文
  const text = JSON.stringify(body)
  assert.doesNotMatch(text, new RegExp(dir.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')))
  assert.doesNotMatch(text, /appeals-token|\/opt\//)
  for (const item of body.recentAppeals) assert.ok(item.detail.length <= 80)

  // range=24h：只统计窗口内（u9 的 3 天前 restrict_until 不计）
  const day = await (await fetch(`${base}/api/appeals/overview?range=24h`, { headers })).json()
  assert.equal(day.range.key, '24h')
  assert.equal(day.kpis.punishedUsers, 4)
  // 非法 range → 归一化 7d
  const bogus = await (await fetch(`${base}/api/appeals/overview?range=14d`, { headers })).json()
  assert.equal(bogus.range.key, '7d')
  // 未鉴权 → 401（新路由同样受 /api 鉴权中间件保护）
  assert.equal((await fetch(`${base}/api/appeals/overview`)).status, 401)
})

test('/api/appeals/overview：空数据/文件缺失返回全 0 结构而非 500', async t => {
  const dir = tmp('tg-appeals-empty-')
  const { base, headers } = await startAppealsBff(t, dir)
  const response = await fetch(`${base}/api/appeals/overview?range=30d`, { headers })
  assert.equal(response.status, 200)
  const body = await response.json()
  assert.deepEqual(body.funnel, { received: 0, notRestricted: 0, groupsListed: 0, actionAuto: 0, granted: 0, rejected: 0, limitReached: 0, throttled: 0, pending: 0 })
  assert.deepEqual(body.kpis, { appealUsers: 0, punishedUsers: 0, appealRate: 0, successRate: 0, cumulativeUsers: 0, cumulativeCountSum: 0, inProgressSessions: 0 })
  assert.deepEqual(body.banReasons, [])
  assert.deepEqual(body.recentAppeals, [])
  assert.deepEqual(body.recentPunished, [])
  assert.equal(body.range.truncated, false)
  assert.ok(Array.isArray(body.series) && body.series.length > 0, 'series 仍需给出完整空桶')

  // 只有坏行 / 非法 JSON 文件也不能 500
  const broken = writeDataDir({ 'events.jsonl': 'not json\n{"type":"appeal"}\n', 'appeal_data.json': 'not json', 'appeal_state.json': '[]' })
  const second = await startAppealsBff(t, broken)
  const brokenResponse = await fetch(`${second.base}/api/appeals/overview`, { headers: second.headers })
  assert.equal(brokenResponse.status, 200)
  const brokenBody = await brokenResponse.json()
  assert.equal(brokenBody.funnel.received, 0)
  assert.deepEqual(brokenBody.kpis, { appealUsers: 0, punishedUsers: 0, appealRate: 0, successRate: 0, cumulativeUsers: 0, cumulativeCountSum: 0, inProgressSessions: 0 })
})

test('/api/appeals/overview：APPEALS_MAX_BYTES 截断 → range.truncated=true 且不崩', async t => {
  const dir = tmp('tg-appeals-big-')
  const nowMs = Date.now()
  const lines = Array.from({ length: 400 }, (_, i) => JSON.stringify(appealEvent(nowMs - i * 60e3, { userId: i + 1, outcome: i % 2 ? 'granted' : 'received' })))
  fs.writeFileSync(path.join(dir, 'events.jsonl'), `${lines.join('\n')}\n`)
  const { base, headers } = await startAppealsBff(t, dir, { APPEALS_MAX_BYTES: '2000' })
  const response = await fetch(`${base}/api/appeals/overview?range=all`, { headers })
  assert.equal(response.status, 200)
  const body = await response.json()
  assert.equal(body.range.truncated, true)
  assert.ok(body.funnel.received + body.funnel.granted > 0, '截断后仍能统计末尾若干条')
  assert.ok(body.funnel.received + body.funnel.granted < 400, '不是全量')
})

// R140：流式聚合（summarizeFile）必须与纯函数 summarize 结果一致，
// 且大文件只读尾部 maxBytes、不整体载入内存（行为等价 + truncated 生效）。
test('summarizeFile：与 summarize 等价，且支持尾部截断', async () => {
  const { summarize, summarizeFile, loadAppealEvents } = await import('../server/appeals-store.js')
  const lines = fixtureLines(NOW)
  const dir = writeDataDir({
    'events.jsonl': `${toLines(lines)}\n`,
    'appeal_data.json': JSON.stringify({ 1: 3, 2: 2, 3: 0 }),
    'appeal_state.json': JSON.stringify({ 1: { state: 'confirm' }, 2: { state: '' }, 3: { state: 'group' } }),
  })
  for (const range of ['24h', '7d', '30d', 'all']) {
    const loaded = loadAppealEvents({ dataDir: dir, now: NOW })
    const expected = summarize({
      events: loaded.events,
      range,
      now: NOW,
      truncated: loaded.truncated,
      appealData: { 1: 3, 2: 2, 3: 0 },
      appealState: { 1: { state: 'confirm' }, 2: { state: '' }, 3: { state: 'group' } },
    })
    const streamed = summarizeFile({ dataDir: dir, range, now: NOW })
    assert.deepEqual(streamed.funnel, expected.funnel, `range=${range} funnel 一致`)
    assert.deepEqual(streamed.kpis, expected.kpis, `range=${range} kpis 一致`)
    assert.deepEqual(streamed.banReasons, expected.banReasons, `range=${range} banReasons 一致`)
    assert.deepEqual(streamed.recentAppeals.map(item => item.at), expected.recentAppeals.map(item => item.at), `range=${range} 最近申诉一致`)
  }
  // 截断：只读尾部时 truncated=true，且仍能解析出完整记录
  const small = summarizeFile({ dataDir: dir, range: '7d', now: NOW, maxBytes: 512 })
  assert.equal(small.range.truncated, true)
})

test('规则解封统计只计入窗口内同用户同群且可关联的处罚，每条处罚最多一次', () => {
  const events = [
    decisionEvent(NOW - 2 * HOUR, 'ban', 'keyword.ac;score=90;disposition=ban', { correlationId: 'within' }),
    decisionEvent(NOW - 2 * DAY, 'ban', 'keyword.ac;score=90;disposition=ban', { correlationId: 'outside' }),
    appealEvent(NOW - HOUR, { userId: 2, outcome: 'granted', correlationId: 'within' }),
    appealEvent(NOW - HOUR, { chatId: -1002, outcome: 'granted', correlationId: 'within' }),
    ...['within', 'within', 'outside', 'missing'].map(correlationId =>
      appealEvent(NOW - HOUR, { outcome: 'granted', correlationId, payload: { ruleId: 'keyword.ac' } })),
  ].map(compactEvent)
  const result = summarize({ events, range: '24h', now: NOW })
  assert.equal(result.funnel.granted, 6)
  assert.equal(result.banReasons[0].grantedCount, 1)
  assert.equal(result.banReasons[0].unbanRate, 1)
})

test('同一关联号下用处置事件 ID 区分处罚，旧格式重复解封不重复计数', () => {
  const events = [
    decisionEvent(NOW - 3 * HOUR, 'ban', 'keyword.ac;score=90;disposition=ban', { eventId: 'd1', correlationId: 'shared' }),
    decisionEvent(NOW - 2 * HOUR, 'restrict', 'content.probe;score=80;disposition=restrict', { eventId: 'd2', correlationId: 'shared' }),
    appealEvent(NOW - HOUR, { outcome: 'granted', correlationId: 'shared', payload: { ruleId: 'keyword.ac', decisionEventId: 'd1' } }),
    appealEvent(NOW - HOUR, { outcome: 'granted', userId: 2, payload: { ruleId: 'content.probe', decisionEventId: 'd2' } }),
    decisionEvent(NOW - 3 * HOUR, 'ban', 'profile.bio;score=90;disposition=ban', { eventId: 'd3', correlationId: 'legacy' }),
    appealEvent(NOW - HOUR, { outcome: 'granted', correlationId: 'legacy' }),
    appealEvent(NOW - HOUR, { outcome: 'granted', correlationId: 'legacy', payload: { ruleId: 'profile.bio', decisionEventId: 'd3' } }),
  ].map(compactEvent)
  const byRule = Object.fromEntries(summarize({ events, range: '24h', now: NOW }).banReasons.map(row => [row.rule, row.grantedCount]))
  assert.deepEqual(byRule, { 'content.probe': 0, 'keyword.ac': 1, 'profile.bio': 1 })
})

test('跨群解封仅在携带成功执行回执时归入源处置', () => {
  const events = [
    decisionEvent(NOW - 2 * HOUR, 'restrict', 'keyword.ac;score=90;disposition=restrict', { eventId: 'origin' }),
    appealEvent(NOW - HOUR, { outcome: 'granted', chatId: -1002, payload: { ruleId: 'keyword.ac', decisionEventId: 'origin', sourceChatId: -1001 } }),
  ]
  const summarizeRows = () => summarize({ events: events.map(compactEvent), range: '24h', now: NOW }).banReasons
  assert.equal(summarizeRows()[0].grantedCount, 0)
  events[1].payload.executionEventId = 'target-ban'
  assert.equal(summarizeRows()[0].grantedCount, 1)
})

test('执行来源未核实的解封不猜测归因', () => {
  const events = [
    decisionEvent(NOW - 2 * HOUR, 'restrict', 'keyword.ac;score=90;disposition=restrict'),
    appealEvent(NOW - HOUR, { outcome: 'granted', payload: { executionAttribution: 'unverified' } }),
  ].map(compactEvent)
  const summary = summarize({ events, range: '24h', now: NOW })
  assert.equal(summary.recentAppeals[0].reason, null)
  assert.equal(summary.recentAppeals[0].executionAttribution, 'unverified')
  assert.equal(summary.banReasons[0].grantedCount, 0)
})

test('投票裁决和成功解封回执计入同一规则', () => {
  const events = [
    decisionEvent(NOW - 2 * HOUR, 'vote_spam', 'voteVerdict=spam', { eventId: 'vote-decision' }),
    appealEvent(NOW - HOUR, { outcome: 'granted', payload: { ruleId: 'vote.spam', decisionEventId: 'vote-decision', executionEventId: 'vote-execution', sourceChatId: -1001 } }),
  ].map(compactEvent)
  const result = summarize({ events, range: '24h', now: NOW })
  assert.equal(result.banReasons[0].rule, 'vote.spam')
  assert.equal(result.banReasons[0].grantedCount, 1)
})
