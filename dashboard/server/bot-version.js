// 机器人版本的实时解析器（task-15/C2 引入，task-18/C3 清零残余风险）。
//
// 背景：控制台发布时 BFF 只从 systemd drop-in 读一次 BOT_VERSION，进程启动后固定；
// 单独发机器人后必须重启控制台（或等下次重启）侧栏版本才会变。这里改为**实时解析 + TTL 缓存**：
//   ① Control API —— R116 起 `GET /control/v1/health` 的 `data.build` 已带
//      `{version, revision, sha256, goVersion, modified, module}`，是**首要来源**（且不依赖执行权限）
//   ② 二进制自述 —— `<候选二进制> --version`（实测 ~6–12ms，不会启动第二个实例）
//   ③ BOT_VERSION 环境变量（drop-in，兼容旧行为）
//   ④ release-manifest.json 的 botVersion
// 落到 ③/④/unknown 即视为**降级**：结果带 degraded 标记（响应暴露 botVersionDegraded），并打一行限频 WARN。
//
// 安全约束（硬性）：只有「存在 + 普通文件 + 非空 + 可执行」才探测；子进程 env 走白名单
// （仅 PATH/HOME/CONFIG_PATH），绝不继承 BOT_TOKEN/API_KEY 等机密；5s 超时 + ≤64KB 输出上限；
// 任何失败都不抛异常、不把 stderr 原文/环境变量值写进响应或日志。
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const SERVER_DIR = path.dirname(fileURLToPath(import.meta.url))

const DEFAULT_TTL_MS = 60000
// TTL 夹紧区间：0 是**显式**的「每次探测」；其余取值夹紧到 [5s, 1h]，避免过小 TTL 放大 spawn。
const TTL_MIN_MS = 5000
const TTL_MAX_MS = 3600000
const PROBE_TIMEOUT_MS = 5000
const MAX_OUTPUT_BYTES = 64 * 1024
// 探测用的假配置路径：即使二进制忽略 --version 也不会读到真实配置/启动业务。
const PROBE_CONFIG_PATH = '/nonexistent/tg-bot-admin-probe.json'
const NOTE_INTERVAL_MS = 60000
// 目录扫描与 spawn 尝试上限：数据目录文件很多时不至于扫太多；连续失败也不会叠加多个 5s 超时。
const CANDIDATE_SCAN_LIMIT = 20
const MAX_SPAWN_ATTEMPTS = 3
// 历史默认路径兜底（BOT_DATA_DIR 未配置时也能找到现网二进制）。
const LEGACY_BOT_PATH = '/opt/tg-unban-bot/tg-bot'
const DEGRADED_SOURCES = new Set(['env', 'manifest', 'unknown'])

// 缓存保存**成功与失败**两种结果：上游/二进制异常时也应该在 TTL 内复用结论，
// 否则每次请求都会 spawn 一次进程或打一次上游。
let cache = { at: 0, value: null }
let inflight = null
let lastHitLogAt = 0

function settings() {
  const raw = process.env.BOT_VERSION_TTL_MS
  const probeEnabled = process.env.BOT_VERSION_PROBE !== '0'
  if (raw === undefined || String(raw).trim() === '') return { ttlMs: DEFAULT_TTL_MS, probeEnabled, timeoutMs: PROBE_TIMEOUT_MS }
  const parsed = Number(String(raw).trim())
  // 0 = 显式「每次探测」（不夹紧），供排障使用；负值/超界都夹紧到允许区间。
  if (parsed === 0) return { ttlMs: 0, probeEnabled, explicitZero: true, timeoutMs: PROBE_TIMEOUT_MS }
  if (!Number.isFinite(parsed)) {
    note('ttl', `BOT_VERSION_TTL_MS 非法，使用默认 ${DEFAULT_TTL_MS}ms`)
    return { ttlMs: DEFAULT_TTL_MS, probeEnabled, timeoutMs: PROBE_TIMEOUT_MS }
  }
  const ttlMs = Math.min(Math.max(parsed, TTL_MIN_MS), TTL_MAX_MS)
  if (ttlMs !== parsed) note('ttl', `BOT_VERSION_TTL_MS 越界，已夹紧到 ${ttlMs}ms（允许 ${TTL_MIN_MS}..${TTL_MAX_MS}，0=每次探测）`)
  return { ttlMs, probeEnabled, timeoutMs: PROBE_TIMEOUT_MS }
}

// 失败/降级每个「话题」各留一行限频摘要，且**不含**任何路径、stderr 原文或环境变量值。
// 按话题分桶限频（ttl / degraded / probe）：TTL 夹紧的告警不会把降级告警挤掉。
const noteTimers = new Map()
function note(topic, message) {
  const now = Date.now()
  if (now - (noteTimers.get(topic) || 0) < NOTE_INTERVAL_MS) return
  noteTimers.set(topic, now)
  console.warn(`[bot-version] ${message}`)
}

// 命中的二进制路径**只进服务端日志**（不进任何响应，避免未鉴权面泄露部署路径）。
function logHitPath(bin) {
  const now = Date.now()
  if (now - lastHitLogAt < NOTE_INTERVAL_MS) return
  lastHitLogAt = now
  console.log(`[bot-version] 二进制自述命中: ${bin}`)
}

export function resetBotVersionNotes() { noteTimers.clear(); lastHitLogAt = 0 }

const result = (version, revision, source, extra = {}) => ({
  version: cleanToken(version) || 'unknown',
  revision: cleanToken(revision),
  source,
  degraded: DEGRADED_SOURCES.has(source),
  checkedAt: new Date().toISOString(),
  ...extra,
})

// 只接受安全的短 token：拒绝控制字符/空白/超长，避免把任意输出透传到响应。
function cleanToken(value) {
  const text = String(value ?? '').trim()
  if (!text || text.length > 64 || /[\s\u0000-\u001f\u007f]/.test(text)) return ''
  return text
}

// ── ① Control API（R116 起为首要来源） ──
// 事实（R116 起）：机器人 `GET /control/v1/health` 的 `data.build` 已返回构建自述
//   data.build = { version, revision, sha256, goVersion, modified, module }
// 因此这一路是**首选且可实测**的来源，并且不依赖对二进制的执行权限（进程降权也能拿到版本）。
// 兼容的其它形状（机器人侧后续演进 / 旧版本兜底）：
//   data.buildInfo = { version, revision } | data.botVersion + data.botRevision（或 data.tgBotVersion）
// 注意：刻意**不**接受裸 `data.version`/`data.revision`——那两个字段在业务响应里另有含义
// （如配置版本号），误认会把设置版本当成机器人版本。
export function controlBuildInfo(payload) {
  const data = payload?.data && typeof payload.data === 'object' ? payload.data : payload
  if (!data || typeof data !== 'object' || Array.isArray(data)) return null
  const nested = data.build && typeof data.build === 'object' ? data.build : (data.buildInfo && typeof data.buildInfo === 'object' ? data.buildInfo : null)
  const version = nested?.version || data.botVersion || data.tgBotVersion || ''
  const revision = nested?.revision || data.botRevision || ''
  if (!cleanToken(version) && !cleanToken(revision)) return null
  return { version: cleanToken(version), revision: cleanToken(revision) }
}

async function probeControlApi({ controlPayload, timeoutMs }) {
  // 调用方（/api/overview）已取到的 Control 响应先免费检一遍；没有 build 字段时**仍**要
  // 打一次 /health 预留探测点——否则「build 只出现在 /health」时两个接口会得出不同结果。
  if (controlPayload !== undefined) {
    const inline = controlBuildInfo(controlPayload)
    if (inline) return result(inline.version, inline.revision, 'control-api')
  }
  // 探测点自包含（不经过 control-client 的模块级 BASE，便于测试与按调用读 env）：
  // 只打最便宜的 /health，3s 上限，失败静默；不带任何错误原文。
  const base = String(process.env.BOT_CONTROL_URL || 'http://127.0.0.1:18081/control/v1').replace(/\/+$/, '')
  const headers = { Accept: 'application/json' }
  const token = process.env.CONTROL_API_TOKEN || ''
  if (token) headers.Authorization = `Bearer ${token}`
  let payload
  try {
    const response = await fetch(`${base}/health`, { headers, signal: AbortSignal.timeout(Math.min(timeoutMs, 3000)) })
    if (!response.ok) return null
    payload = await response.json()
  } catch { return null }
  const build = controlBuildInfo(payload)
  return build ? result(build.version, build.revision, 'control-api') : null
}

// ── ② 二进制自述（候选路径） ──
// 候选顺序：BOT_BIN（显式）→ ${BOT_DATA_DIR}/tg-bot → $BOT_DATA_DIR 下 `tg-bot*`
// （mtime 新→旧，覆盖 tg-bot-R116 这类改名）→ /opt/tg-unban-bot/tg-bot（历史默认兜底）。
export function botBinaryPath() {
  const explicit = String(process.env.BOT_BIN || '').trim()
  if (explicit) return explicit
  const dataDir = String(process.env.BOT_DATA_DIR || '').trim()
  return dataDir ? path.join(dataDir, 'tg-bot') : ''
}

// 目录里按 mtime 新→旧挑 `tg-bot*`（含符号链接，具体可用性交给 probeTargetUsable），有数量上限。
function scanRenamedBinaries(dir) {
  try {
    return fs.readdirSync(dir, { withFileTypes: true })
      .filter(entry => (entry.isFile() || entry.isSymbolicLink()) && entry.name.startsWith('tg-bot'))
      .map(entry => {
        const full = path.join(dir, entry.name)
        let mtimeMs = 0
        try { mtimeMs = fs.statSync(full).mtimeMs } catch {}
        return { full, mtimeMs }
      })
      .sort((a, b) => b.mtimeMs - a.mtimeMs)
      .slice(0, CANDIDATE_SCAN_LIMIT)
      .map(entry => entry.full)
  } catch { return [] }
}

export function binaryCandidates({ dataDir = process.env.BOT_DATA_DIR, legacyPath = LEGACY_BOT_PATH } = {}) {
  const candidates = []
  const explicit = String(process.env.BOT_BIN || '').trim()
  if (explicit) candidates.push(explicit)
  const dir = String(dataDir || '').trim()
  if (dir) {
    candidates.push(path.join(dir, 'tg-bot'))
    candidates.push(...scanRenamedBinaries(dir))
  }
  if (legacyPath) candidates.push(legacyPath)
  return [...new Set(candidates)]
}

// 仅「存在 + 普通文件 + 可执行」才探测；目录/符号链接目标不符/无执行位一律跳过。
export function probeTargetUsable(bin) {
  if (!bin) return false
  try {
    const stat = fs.statSync(bin)
    if (!stat.isFile()) return false
    if (stat.size === 0) return false
    fs.accessSync(bin, fs.constants.X_OK)
    return true
  } catch { return false }
}

// 解析 `--version` 自述块（build.sh / verify 脚本同款输出）：
//   tg-go-bot R115
//   version:    R115
//   revision:   552fd6…
export function parseSelfDescription(raw) {
  const text = String(raw || '')
  const match = name => text.match(new RegExp(`^[ \\t]*${name}:[ \\t]*(\\S+)[ \\t]*$`, 'm'))?.[1] || ''
  const version = cleanToken(match('version'))
  const revision = cleanToken(match('revision'))
  if (!version && !revision) return null
  return { version, revision }
}

export function probeBinaryVersion({ bin = botBinaryPath(), timeoutMs = PROBE_TIMEOUT_MS } = {}) {
  if (!probeTargetUsable(bin)) return Promise.resolve(null)
  return new Promise(resolve => {
    let settled = false
    let timer = null
    let child = null
    const finish = value => {
      if (settled) return
      settled = true
      if (timer) clearTimeout(timer)
      resolve(value)
    }
    try {
      child = spawn(bin, ['--version'], {
        // env 白名单：子进程只需要 PATH/HOME；绝不继承 BOT_TOKEN/API_KEY 等（也不下传
        // DASHBOARD_AUTH_TOKEN/CONTROL_API_TOKEN）。CONFIG_PATH 指向不存在的文件，
        // 确保即使该二进制忽略 --version 也不会读到真实配置或启动业务。
        env: {
          PATH: process.env.PATH || '/usr/local/bin:/usr/bin:/bin',
          HOME: process.env.HOME || '/tmp',
          CONFIG_PATH: PROBE_CONFIG_PATH,
        },
        stdio: ['ignore', 'pipe', 'ignore'], // stderr 直接丢弃，避免原文进入日志/响应
        timeout: timeoutMs,
        killSignal: 'SIGKILL',
      })
    } catch { return finish(null) }
    let out = ''
    child.stdout?.on('data', chunk => {
      if (out.length >= MAX_OUTPUT_BYTES) return
      out += String(chunk)
      if (out.length > MAX_OUTPUT_BYTES) { out = out.slice(0, MAX_OUTPUT_BYTES); try { child.kill('SIGKILL') } catch {} }
    })
    child.on('error', () => finish(null))      // ENOENT/EACCES/EMFILE 等
    child.on('close', () => {
      const parsed = parseSelfDescription(out)
      finish(parsed ? result(parsed.version, parsed.revision, 'binary') : null)
    })
    // 双保险：spawn 的 timeout 走 SIGTERM，这里再兜一次硬超时。
    timer = setTimeout(() => { try { child.kill('SIGKILL') } catch {} ; finish(null) }, timeoutMs + 250)
    timer.unref?.()
  })
}

// 按候选顺序探测：先过「存在+普通文件+非空+可执行」预检，最多 spawn MAX_SPAWN_ATTEMPTS 次
// （候选很多时不会叠加多个 5s 超时）。命中路径只写服务端日志，不进任何响应。
export async function probeBinaryFromCandidates({ candidates = binaryCandidates(), timeoutMs = PROBE_TIMEOUT_MS } = {}) {
  let attempts = 0
  for (const candidate of candidates) {
    if (attempts >= MAX_SPAWN_ATTEMPTS) break
    if (!probeTargetUsable(candidate)) continue
    attempts++
    const parsed = await probeBinaryVersion({ bin: candidate, timeoutMs })
    if (parsed) {
      logHitPath(candidate)
      return { ...parsed, binaryPath: candidate }
    }
  }
  return null
}

// ── ③/④ 回退 ──
function envVersion() {
  const value = cleanToken(process.env.BOT_VERSION)
  return value ? result(value, '', 'env') : null
}

export function manifestVersion(manifestFile = path.join(SERVER_DIR, '..', 'release-manifest.json')) {
  try {
    const deployed = JSON.parse(fs.readFileSync(manifestFile, 'utf8'))
    const version = cleanToken(deployed?.botVersion)
    if (!version) return null
    return result(version, cleanToken(deployed?.botCommit), 'manifest')
  } catch { return null }
}

// 降级（env/manifest/unknown）时打一行限频 WARN：只含来源名，不含路径/环境变量值。
function noteDegraded(source) {
  note('degraded', `实时版本来源降级为 ${source}（Control API 与二进制自述均不可用），已回退到 drop-in/manifest 声明值`)
}

async function collect({ controlPayload, manifestFile } = {}) {
  const { probeEnabled, timeoutMs } = settings()
  if (probeEnabled) {
    const fromControl = await probeControlApi({ controlPayload, timeoutMs })
    if (fromControl) return fromControl
    const fromBinary = await probeBinaryFromCandidates({ timeoutMs })
    if (fromBinary?.version && fromBinary.version !== 'unknown') return fromBinary
    if (fromBinary) {
      // 自述只有 revision（缺 version）时仍把它带回，避免丢掉可比对的 commit。
      const fallback = envVersion() || manifestVersion(manifestFile) || result('', '', 'unknown')
      noteDegraded(fallback.source)
      return { ...fallback, revision: fallback.revision || fromBinary.revision }
    }
  } else {
    note('probe', 'BOT_VERSION_PROBE=0：跳过 Control API 与二进制探测')
  }
  const fallback = envVersion() || manifestVersion(manifestFile) || result('', '', 'unknown')
  if (fallback.degraded) noteDegraded(fallback.source)
  return fallback
}

// 解析机器人版本：TTL 内直接复用（含失败结论），并发调用合并为一次探测。
export async function resolveBotVersion(options = {}) {
  const { ttlMs } = settings()
  if (cache.value && Date.now() - cache.at < ttlMs) return cache.value
  if (inflight) return inflight
  const request = collect(options)
    .then(value => { cache = { at: Date.now(), value }; return value })
    .catch(() => {
      // collect() 设计上不抛；兜底保证调用方永远拿到结构完整的对象。
      const fallback = result('', '', 'unknown')
      cache = { at: Date.now(), value: fallback }
      return fallback
    })
    .finally(() => { if (inflight === request) inflight = null })
  inflight = request
  return request
}

// 供未来的「重启机器人 / 手动刷新」类动作调用。
export function invalidateBotVersion() { cache = { at: 0, value: null } }

export const BOT_VERSION_SOURCES = ['control-api', 'binary', 'env', 'manifest', 'unknown']
