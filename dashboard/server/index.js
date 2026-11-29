// tg-go-bot 后台 API 服务
// 用法:
//   dev:  node server/index.js                (数据读 ./data 快照)
//   生产: BOT_DATA_DIR=/opt/tg-unban-bot BOT_HOST=61 node server/index.js
//         (数据直读 bot 运行目录; BOT_HOST 提供 ssh 别名用于 tail 日志)
import express from 'express'
import compression from 'compression'
import { execFile } from 'node:child_process'
import crypto from 'node:crypto'
import fs from 'node:fs'
import http from 'node:http'
import https from 'node:https'
import net from 'node:net'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { controlConfig, controlProfile, controlRequest, controlResources, controlSystemProfile, publishControlChange as publishControlChangeRaw, sendControlError } from './control-client.js'
import { resolveBotVersion } from './bot-version.js'
import { buildOverview, RANGE_KEYS as APPEALS_RANGES } from './appeals-store.js'
import { buildRuleHealth, parseForwardPassSamples } from './rule-health-store.js'
import { redactLogLines } from './redact.js'
import { parseServiceEnvironment } from './service-env.js'
import { parseLogLines } from './log-lines.js'
import { validateExtraSettings } from './extensions.js'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const PORT = Number(process.env.PORT) || 8099
// 监听地址可配置：默认 0.0.0.0 保持既有外部访问方式；
// 需要收敛暴露面时设 BIND_ADDR=127.0.0.1（可配合 SSH 隧道使用）。
const BIND_ADDR = process.env.BIND_ADDR || '0.0.0.0'
// 传输加密（R99）：设置 TLS_CERT + TLS_KEY 后改用 HTTPS 监听。
// 背景：登录会把长期有效的 DASHBOARD_AUTH_TOKEN 放在请求体里发送，明文 HTTP
// 在局域网内可被旁路嗅探；Cookie 的 Secure 标志原本只依赖 X-Forwarded-Proto
// （即假定前面有 TLS 反代），而主机上并没有部署反代，故这里直接支持原生 TLS。
// 两者都未设置时保持原 HTTP 行为（本地开发 / SSH 隧道场景）。
const TLS_CERT = process.env.TLS_CERT || ''
const TLS_KEY = process.env.TLS_KEY || ''
const USE_TLS = Boolean(TLS_CERT && TLS_KEY)
const DATA_DIR = process.env.BOT_DATA_DIR || path.join(__dirname, '..', 'data')
const BOT_HOST = process.env.BOT_HOST || '' // ssh 别名/主机，如 61
const SERVICE = process.env.BOT_SERVICE || 'tg-bot-go'
const SSH_MAX_BUFFER = 16 * 1024 * 1024
// 控制台版本号（SPEC-PRODUCT-SEMANTICS-R114 §4）：`../VERSION` 是**控制台自有序列**
// `C<数字>`（部署时由 deploy-61.sh 把 dashboard/VERSION 放到 stage 根），第一顺位读取；
// 其次回退仓库根 VERSION（`R<版本>`，旧布局/旧发布兼容）；都缺失才回 'unknown'。
function readReleaseVersion() {
  for (const file of [path.join(__dirname, '..', 'VERSION'), path.join(__dirname, '..', '..', 'VERSION')]) {
    try {
      const version = fs.readFileSync(file, 'utf8').trim()
      if (version) return version
    } catch {}
  }
  return 'unknown'
}
const DASHBOARD_VERSION = readReleaseVersion()
// C2：机器人版本改为**实时解析**（server/bot-version.js：Control API 预留 → 二进制自述 →
// BOT_VERSION drop-in → manifest，TTL 60s 缓存）。这个常量只是 drop-in 声明的回退值，
// 不再作为对外权威版本；`/api/release` 与 `/api/overview` 都走 resolveBotVersion()，
// 因此单独发布机器人后 ≤TTL 秒即自动反映，无需重启控制台。
const BOT_VERSION = process.env.BOT_VERSION || 'unknown'
const DIST = path.join(__dirname, '..', 'dist')
const RUNTIME_TTL_MS = 10000
let runtimeCache = { at: 0, data: null }
// B-6：/api/performance 与 /api/runtime 共用同一份上游 /runtime 读取。
// 历史实现里两者各打一次 Control /runtime（前者完全无缓存），30 s 轮询周期内
// 对机器人是重复负载。这里做 TTL 缓存 + 并发合并（in-flight 去重），
// 并在写入成功后整体失效。
let runtimeUpstreamCache = { at: 0, data: null }
let runtimeUpstreamInflight = null
const runtimeHistoryCache = new Map()

function fetchRuntimeUpstream() {
  if (runtimeUpstreamCache.data && Date.now() - runtimeUpstreamCache.at < RUNTIME_TTL_MS) return Promise.resolve(runtimeUpstreamCache.data)
  if (runtimeUpstreamInflight) return runtimeUpstreamInflight
  const request = controlRequest('/runtime')
    .then(payload => { runtimeUpstreamCache = { at: Date.now(), data: payload }; return payload })
    .finally(() => { if (runtimeUpstreamInflight === request) runtimeUpstreamInflight = null })
  runtimeUpstreamInflight = request
  return request
}
function invalidateRuntimeCaches() {
  runtimeUpstreamCache = { at: 0, data: null }
  runtimeCache = { at: 0, data: null }
}
// 写入成功后失效运行时缓存（与前端 api.js 的 invalidateGetCache 语义对齐），
// 避免发布后 10 s 内仍读到旧版本数据。
async function publishControlChange(options) {
  const out = await publishControlChangeRaw(options)
  invalidateRuntimeCaches()
  return out
}
// A-2：写入路由可选接受 change_set_id —— 客户端收到 change_create_pending 后
// 带同一 ID 重试时，直接 publish 既有草稿，不再静默新建 ChangeSet。
const draftIdOf = body => {
  const value = body?.change_set_id ?? body?.changeSetId
  return value === undefined || value === null || value === '' ? undefined : String(value)
}

const app = express()
app.disable('x-powered-by')
app.use(compression())
app.use(express.json({ limit: '5mb' }))
const ADMIN_TOKEN = process.env.DASHBOARD_AUTH_TOKEN || ''
const INSECURE_LOCAL_MODE = process.env.DASHBOARD_ALLOW_INSECURE_LOCAL === '1'
const AUTH_REQUIRED = !!ADMIN_TOKEN || !INSECURE_LOCAL_MODE
const PRODUCTION_MODE = process.env.NODE_ENV === 'production' || process.env.DASHBOARD_REQUIRE_AUTH === '1'
if (PRODUCTION_MODE && !ADMIN_TOKEN) {
  throw new Error('DASHBOARD_AUTH_TOKEN is required in production; use DASHBOARD_ALLOW_INSECURE_LOCAL=1 only for explicit local development')
}
if (PRODUCTION_MODE && INSECURE_LOCAL_MODE) {
  throw new Error('DASHBOARD_ALLOW_INSECURE_LOCAL=1 cannot be used in production')
}
const SESSION_IDLE_MS = Number(process.env.DASHBOARD_SESSION_IDLE_MS || 30 * 60 * 1000)
const SESSION_ABSOLUTE_MS = Number(process.env.DASHBOARD_SESSION_ABSOLUTE_MS || 12 * 60 * 60 * 1000)
const LOGIN_WINDOW_MS = 15 * 60 * 1000
const LOGIN_MAX_FAILURES = 5
const sessions = new Map()
const loginFailures = new Map()
function cookieFrom(req, name) {
  const cookies = String(req.headers.cookie || '').split(';').map(x => x.trim())
  const value = cookies.find(x => x.startsWith(`${name}=`))?.slice(name.length + 1)
  if (!value) return ''
  try { return decodeURIComponent(value) } catch { return value }
}
function apiTokenFrom(req) {
  const auth = req.headers.authorization || ''
  if (auth.startsWith('Bearer ')) return auth.slice(7)
  return req.headers['x-admin-token'] || ''
}
function tokenMatches(value) { if(!ADMIN_TOKEN||!value) return false; const a=Buffer.from(String(value)),b=Buffer.from(ADMIN_TOKEN); return a.length===b.length&&crypto.timingSafeEqual(a,b) }
function hasBearerToken(req) { return String(req.headers.authorization || '').startsWith('Bearer ') }
function requestUsesHttps(req) {
  if (req.secure) return true
  const forwardedProto = String(req.headers['x-forwarded-proto'] || '').split(',')[0].trim().toLowerCase()
  return forwardedProto === 'https'
}
function sameOrigin(req) {
  const origin = String(req.headers.origin || '')
  if (!origin) return false
  try {
    const parsed = new URL(origin)
    const protocol = requestUsesHttps(req) ? 'https:' : `${req.protocol}:`
    return parsed.protocol === protocol && parsed.host === req.get('host')
  } catch { return false }
}
const hashSession = value => crypto.createHash('sha256').update(String(value)).digest('hex')
function authenticated(req, touch = true) {
  if (!AUTH_REQUIRED) return true
  if (tokenMatches(apiTokenFrom(req))) return true
  const raw = cookieFrom(req, 'tg_admin_session')
  if (!raw) return false
  const key = hashSession(raw), session = sessions.get(key), now = Date.now()
  if (!session || now - session.lastSeenAt > SESSION_IDLE_MS || now - session.createdAt > SESSION_ABSOLUTE_MS) {
    sessions.delete(key)
    return false
  }
  if (touch) session.lastSeenAt = now
  return true
}
function sessionCookie(req, value, maxAgeSeconds) {
  const secure = requestUsesHttps(req) ? '; Secure' : ''
  return `tg_admin_session=${encodeURIComponent(value)}; HttpOnly; SameSite=Strict; Path=/; Max-Age=${maxAgeSeconds}${secure}`
}
function loginKey(req) { return req.socket?.remoteAddress || 'unknown' }
function loginBlocked(req) {
  const key = loginKey(req), now = Date.now(), entry = loginFailures.get(key)
  if (!entry || now - entry.startedAt > LOGIN_WINDOW_MS) { loginFailures.delete(key); return false }
  return entry.count >= LOGIN_MAX_FAILURES
}
function recordLoginFailure(req) {
  const key = loginKey(req), now = Date.now(), current = loginFailures.get(key)
  loginFailures.set(key, !current || now - current.startedAt > LOGIN_WINDOW_MS ? { count: 1, startedAt: now } : { ...current, count: current.count + 1 })
}
setInterval(() => {
  const now = Date.now()
  for (const [key, value] of sessions) if (now - value.lastSeenAt > SESSION_IDLE_MS || now - value.createdAt > SESSION_ABSOLUTE_MS) sessions.delete(key)
  for (const [key, value] of loginFailures) if (now - value.startedAt > LOGIN_WINDOW_MS) loginFailures.delete(key)
}, 5 * 60 * 1000).unref()
app.use((req, res, next) => {
  res.setHeader('X-Content-Type-Options', 'nosniff')
  res.setHeader('X-Frame-Options', 'DENY')
  res.setHeader('Referrer-Policy', 'same-origin')
  res.setHeader('Permissions-Policy', 'camera=(), microphone=(), geolocation=()')
  res.setHeader('Content-Security-Policy', "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; font-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'")
  next()
})
app.get('/api/auth/status',(req,res)=>res.json({required:AUTH_REQUIRED,authenticated:authenticated(req)}))
app.post('/api/auth/login',(req,res)=>{
  if(!ADMIN_TOKEN)return res.status(503).json({error:'管理令牌未配置'})
  if(loginBlocked(req))return res.status(429).json({error:'登录失败次数过多，请稍后重试'})
  if(!tokenMatches(req.body?.token)){recordLoginFailure(req);return res.status(401).json({error:'管理令牌无效'})}
  loginFailures.delete(loginKey(req))
  const raw = crypto.randomBytes(32).toString('base64url'), now = Date.now()
  sessions.set(hashSession(raw), { createdAt: now, lastSeenAt: now })
  res.setHeader('Set-Cookie',sessionCookie(req,raw,Math.floor(SESSION_ABSOLUTE_MS/1000)))
  res.json({ok:true,required:true})
})
app.use('/api',(req,res,next)=>{
  if(req.path==='/health'||req.path==='/auth/status'||req.path==='/auth/login') return next()
  if(authenticated(req)) {
    if (!INSECURE_LOCAL_MODE && !hasBearerToken(req) && ['POST', 'PUT', 'PATCH', 'DELETE'].includes(req.method) && !sameOrigin(req)) return res.status(403).json({error:'需要同源请求'})
    return next()
  }
  res.status(401).json({error:'需要登录管理控制台'})
})
app.post('/api/auth/logout',(req,res)=>{
  const raw = cookieFrom(req, 'tg_admin_session')
  if (raw) sessions.delete(hashSession(raw))
  res.setHeader('Set-Cookie',sessionCookie(req,'',0))
  res.json({ok:true})
})

const validatePathId = (value, label = 'id') => {
  const text = String(value ?? '')
  if (!text || text.length > 160 || /[\u0000-\u001f\u007f/\\]/.test(text) || text === '.' || text === '..' || /^(chatId|userId)$/.test(label) && !/^-?\d{1,20}$/.test(text)) {
    const error = new Error(`invalid ${label}`)
    error.status = 400
    error.body = { error: `无效的 ${label}` }
    throw error
  }
  return text
}
app.param('chatId', (req, res, next, value) => { try { validatePathId(value, 'chatId'); next() } catch (error) { sendControlError(res, error) } })
app.param('userId', (req, res, next, value) => { try { validatePathId(value, 'userId'); next() } catch (error) { sendControlError(res, error) } })
app.param('id', (req, res, next, value) => { try { validatePathId(value); next() } catch (error) { sendControlError(res, error) } })
const forwardId = (value, label = 'id') => encodeURIComponent(validatePathId(value, label))

// v1 是机器人本地 Control API 的认证 BFF；8099 不再复制领域规则。
app.get('/api/v1/capabilities', async (req, res) => { try { res.json(await controlRequest('/capabilities')) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/config', async (req, res) => { try { res.json(await controlConfig()) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/resources', async (req, res) => { try { res.json(await controlResources()) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/groups/:chatId/profile', async (req, res) => { try { res.json(await controlProfile(forwardId(req.params.chatId, 'chatId'))) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/system/profile', async (req, res) => { try { res.json(await controlSystemProfile()) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/runtime', async (req, res) => { try { res.json(await controlRequest('/runtime')) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/metrics', async (req, res) => { try { res.json(await controlRequest('/metrics')) } catch (error) { sendControlError(res, error) } })
// B-3：实时版本值必须优先于 release-manifest.json 的历史快照（`...deployed` 放最后
// 会让陈旧 manifest 覆盖现网真实版本）。仅在实时值缺失/为 unknown 时回退到 manifest。
// 无格式白名单：控制台 `C<数字>` 与机器人 `R<版本>` 均按原样接受（两者独立演进）。
const knownVersion = value => (typeof value === 'string' && value && value !== 'unknown' ? value : '')
app.get('/api/release', async (req, res) => {
  let deployed = {}
  try { deployed = JSON.parse(fs.readFileSync(path.join(__dirname, '..', 'release-manifest.json'), 'utf8')) } catch {}
  // C2：机器人版本实时解析（TTL 60s）；botRevision / botVersionSource 为**附加字段**，
  // 前端无需改动；失败时解析器自身回退 env/manifest，绝不抛错。
  // C3：来源落到 env/manifest/unknown 时追加 botVersionDegraded: true（可观测性；同时有
  // 一行限频 WARN）。命中路径等内部信息**不进响应**。
  const bot = await resolveBotVersion()
  res.json({
    ...deployed,
    dashboardVersion: knownVersion(DASHBOARD_VERSION) || deployed.dashboardVersion || DASHBOARD_VERSION,
    botVersion: knownVersion(bot.version) || deployed.botVersion || BOT_VERSION,
    botRevision: knownVersion(bot.revision) || knownVersion(deployed.botCommit) || '',
    botVersionSource: bot.source,
    ...(bot.degraded ? { botVersionDegraded: true } : {}),
  })
})
app.post('/api/v1/change-sets', async (req, res) => { try { const out = await controlRequest('/change-sets', { method: 'POST', body: req.body }); res.status(201).json(out) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/change-sets/:id', async (req, res) => { try { res.json(await controlRequest(`/change-sets/${forwardId(req.params.id)}`)) } catch (error) { sendControlError(res, error) } })
app.post('/api/v1/change-sets/:id/publish', async (req, res) => { try { res.json(await controlRequest(`/change-sets/${forwardId(req.params.id)}/publish`, { method: 'POST', body: req.body })) } catch (error) { sendControlError(res, error) } })
app.post('/api/v1/change-sets/:id/reject', async (req, res) => { try { res.json(await controlRequest(`/change-sets/${forwardId(req.params.id)}/reject`, { method: 'POST', body: req.body })) } catch (error) { sendControlError(res, error) } })

// Global model center. The BFF forwards only authenticated requests; the
// browser receives channel metadata and discovered model IDs, never secrets.
app.get('/api/models', async (req, res) => { try { res.json(await controlRequest('/models')) } catch (error) { sendControlError(res, error) } })
app.post('/api/models/channels', async (req, res) => { try { const out = await controlRequest('/models/channels', { method: 'POST', body: req.body }); res.status(201).json(out) } catch (error) { sendControlError(res, error) } })
app.patch('/api/models/channels/:id', async (req, res) => { try { res.json(await controlRequest(`/models/channels/${forwardId(req.params.id)}`, { method: 'PATCH', body: req.body })) } catch (error) { sendControlError(res, error) } })
app.delete('/api/models/channels/:id', async (req, res) => { try { res.json(await controlRequest(`/models/channels/${forwardId(req.params.id)}`, { method: 'DELETE', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })
app.put('/api/models/channels/:id/secret', async (req, res) => { try { res.json(await controlRequest(`/models/channels/${forwardId(req.params.id)}/secret`, { method: 'PUT', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })
app.post('/api/models/channels/:id/discover', async (req, res) => { try { res.json(await controlRequest(`/models/channels/${forwardId(req.params.id)}/discover`, { method: 'POST', timeoutMs: 30000 })) } catch (error) { sendControlError(res, error) } })
app.post('/api/models/channels/:id/test', async (req, res) => { try { res.json(await controlRequest(`/models/channels/${forwardId(req.params.id)}/test`, { method: 'POST', body: req.body || {}, timeoutMs: 30000 })) } catch (error) { sendControlError(res, error) } })
app.patch('/api/models/routes/:id', async (req, res) => { try { res.json(await controlRequest(`/models/routes/${forwardId(req.params.id)}`, { method: 'PATCH', body: req.body })) } catch (error) { sendControlError(res, error) } })
app.post('/api/models/harnesses', async (req, res) => { try { const out = await controlRequest('/models/harnesses', { method: 'POST', body: req.body }); res.status(201).json(out) } catch (error) { sendControlError(res, error) } })
app.patch('/api/models/harnesses/:id', async (req, res) => { try { res.json(await controlRequest(`/models/harnesses/${forwardId(req.params.id)}`, { method: 'PATCH', body: req.body })) } catch (error) { sendControlError(res, error) } })
app.patch('/api/models/harnesses/:id/model', async (req, res) => { try { res.json(await controlRequest(`/models/harnesses/${forwardId(req.params.id)}/model`, { method: 'PATCH', body: req.body })) } catch (error) { sendControlError(res, error) } })
app.post('/api/models/harnesses/:id/test', async (req, res) => { try { res.json(await controlRequest(`/models/harnesses/${forwardId(req.params.id)}/test`, { method: 'POST', body: req.body || {}, timeoutMs: 65000 })) } catch (error) { sendControlError(res, error) } })
app.delete('/api/models/harnesses/:id', async (req, res) => { try { res.json(await controlRequest(`/models/harnesses/${forwardId(req.params.id)}`, { method: 'DELETE', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })

// Agent service reads remain a compatibility projection. Full service CRUD
// and direct provider writes stay retired; the narrow model switch below only
// references a Harness/model already owned by the model center.
app.get('/api/agent/services', async (req, res) => { try { res.json(await controlRequest('/agent/services')) } catch (error) { sendControlError(res, error) } })
app.patch('/api/agent/services/:id/model', async (req, res) => { try { res.json(await controlRequest(`/agent/services/${forwardId(req.params.id)}/model`, { method: 'PATCH', body: req.body })) } catch (error) { sendControlError(res, error) } })

// Targeted appeal reconciliation is a bot-owned read-after-write contract.
// Keep the BFF authenticated and forward only its bounded query/body; the
// dashboard never reads Telegram credentials or reimplements member state.
function reconciliationQuery(req) {
  const query = new URLSearchParams()
  for (const key of ['chatId', 'action', 'fromUnix', 'toUnix', 'from', 'to']) {
    const value = req.query?.[key]
    if (typeof value === 'string' && value.trim()) query.set(key, value.trim())
  }
  const suffix = query.toString()
  return suffix ? `?${suffix}` : ''
}
const reconciliationPath = req => `/reconciliation/appeals/${encodeURIComponent(req.params.userId)}`
const forwardReconciliationRead = async (req, res) => {
  try { res.json(await controlRequest(`${reconciliationPath(req)}${reconciliationQuery(req)}`, { timeoutMs: 60000 })) } catch (error) { sendControlError(res, error) }
}
const forwardReconciliationApply = async (req, res) => {
  try { res.json(await controlRequest(reconciliationPath(req), { method: 'POST', body: req.body || {}, timeoutMs: 60000 })) } catch (error) { sendControlError(res, error) }
}
app.get('/api/reconciliation/appeals/:userId', forwardReconciliationRead)
app.post('/api/reconciliation/appeals/:userId', forwardReconciliationApply)
app.get('/api/v1/reconciliation/appeals/:userId', forwardReconciliationRead)
app.post('/api/v1/reconciliation/appeals/:userId', forwardReconciliationApply)

const legacyAgentServiceGone = (_req, res) => res.status(410).json({ error: 'Agent 服务的渠道和凭据必须在“模型配置”中维护；可在 Agent 服务卡片中切换已配置的模型' })
app.post('/api/agent/services', legacyAgentServiceGone)
app.patch('/api/agent/services/:id', legacyAgentServiceGone)
app.delete('/api/agent/services/:id', legacyAgentServiceGone)
app.post('/api/agent/services/:id/test', legacyAgentServiceGone)
app.get('/api/agent/policy', async (req, res) => { try { res.json(await controlRequest('/agent/policy')) } catch (error) { sendControlError(res, error) } })
app.patch('/api/agent/policy', async (req, res) => { try { res.json(await controlRequest('/agent/policy', { method: 'PATCH', body: req.body })) } catch (error) { sendControlError(res, error) } })
app.get('/api/agent/profiles', async (req, res) => { try { res.json(await controlRequest('/agent/profiles')) } catch (error) { sendControlError(res, error) } })
app.post('/api/agent/profiles', async (req, res) => { try { const out = await controlRequest('/agent/profiles', { method: 'POST', body: req.body }); res.status(201).json(out) } catch (error) { sendControlError(res, error) } })
app.patch('/api/agent/profiles/:id', async (req, res) => { try { res.json(await controlRequest(`/agent/profiles/${forwardId(req.params.id)}`, { method: 'PATCH', body: req.body })) } catch (error) { sendControlError(res, error) } })
app.delete('/api/agent/profiles/:id', async (req, res) => { try { res.json(await controlRequest(`/agent/profiles/${forwardId(req.params.id)}`, { method: 'DELETE', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })
app.get('/api/agent/scenarios', async (req, res) => { try { res.json(await controlRequest('/agent/scenarios')) } catch (error) { sendControlError(res, error) } })
app.patch('/api/agent/scenarios/:id', async (req, res) => { try { res.json(await controlRequest(`/agent/scenarios/${forwardId(req.params.id)}`, { method: 'PATCH', body: req.body })) } catch (error) { sendControlError(res, error) } })

// ── 文件读写工具（原子写 + 备份） ──
function readFile(name) {
  try {
    return fs.readFileSync(path.join(DATA_DIR, name), 'utf8')
  } catch { return null }
}
function readJson(name) {
  const raw = readFile(name)
  if (raw == null) return null
  try { return JSON.parse(raw) } catch { return null }
}
const defaultSettings = () => ({
  version: 1, updated_at: '', change_note: '',
  moderation: { keywords: true, bayes: true, bio: true, garbage: true, ai: true, bayes_ban_score: 1, bayes_warn_score: .3, bayes_min_evidence: 3 },
  behavior: { newcomer_days: 7, probe_ban_count: 2, cross_user_ban_count: 3 },
  ai: { auto_ban_confidence: .7, vote_confidence: .55, failure_threshold: 10 },
  punishment: { cross_group_ban: true, vote_limit: 3, vote_timeout_minutes: 10, warn_ban_threshold: 3 },
  appeal: { auto_unban: true, auto_unmute: true, max_success_count: 3 },
  templates: {}, groups: {},
})
function validateSettings(s) {
  const errors = [], m = s?.moderation || {}, b = s?.behavior || {}, ai = s?.ai || {}, p = s?.punishment || {}, ap = s?.appeal || {}
  const range = (v, min, max, field) => { if (typeof v !== 'number' || v < min || v > max) errors.push(`${field} 应在 ${min}-${max}`) }
  range(m.bayes_ban_score, .3, 10, '贝叶斯封禁阈值')
  range(m.bayes_warn_score, 0, 9.99, '贝叶斯警告阈值')
  if (m.bayes_warn_score >= m.bayes_ban_score) errors.push('贝叶斯警告阈值必须低于封禁阈值')
  range(m.bayes_min_evidence, 1, 20, '贝叶斯最小证据')
  range(b.newcomer_days, 1, 30, '新人窗口')
  range(b.probe_ban_count, 2, 10, '试探封禁次数')
  range(b.cross_user_ban_count, 1, 20, '跨用户封禁次数')
  range(ai.vote_confidence, .3, .95, 'AI 投票置信度')
  range(ai.auto_ban_confidence, .5, 1, 'AI 封禁置信度')
  range(ai.failure_threshold, 1, 100, 'AI 失败降级阈值')
  if (ai.vote_confidence >= ai.auto_ban_confidence) errors.push('AI 投票置信度必须低于封禁置信度')
  range(p.vote_limit, 2, 10, '投票票数')
  range(p.vote_timeout_minutes, 1, 60, '投票超时')
  range(p.warn_ban_threshold, 1, 20, '警告升级次数')
  validateExtraSettings(s, range)
  range(ap.max_success_count, 1, 20, '自动解封次数')
  return errors
}
app.get('/api/settings/schema', (req, res) => res.json({ schemaVersion: 1, sections: ['moderation', 'behavior', 'ai', 'punishment'], reload: 'hot', intervalSeconds: 5 }))
app.get('/api/modules', async (req, res) => { try { const payload = await controlRequest('/capabilities'); res.json({ schemaVersion: payload.schemaVersion, ...payload.data }) } catch (error) { sendControlError(res, error) } })
app.get('/api/settings/effective', async (req, res) => { try { const payload = await controlSystemProfile(), settings = payload.data.settings; res.json({ settings, validation: validateSettings(settings) }) } catch (error) { sendControlError(res, error) } })
app.get('/api/settings/group/:chatId', async (req, res) => { try { const [payload, config] = await Promise.all([controlProfile(forwardId(req.params.chatId, 'chatId')), controlConfig()]), p = payload.data, cfg = config.data || {}; res.json({ version: payload.resourceVersion, settingsVersion: payload.resourceVersion, groups: cfg.managed_groups || [], templates: p.policy.templates || {}, binding: p.policyBinding, effective: p.policy }) } catch (error) { sendControlError(res, error) } })
app.post('/api/settings/group/:chatId/publish', async (req, res) => { try { const body = req.body || {}, out = await publishControlChange({ chatId: forwardId(req.params.chatId, 'chatId'), expectedVersion: body.expected_version, patch: { policyBinding: { template: body.template, overrides: body.overrides || {} } }, note: body.change_note || `更新群 ${req.params.chatId} 策略`, confirm: true, changeSetId: draftIdOf(body) }); res.json({ ok: true, version: out.resourceVersion, effective: out.data.profile.policy, changeSet: true }) } catch (error) { sendControlError(res, error) } })
app.put('/api/settings/draft', (_req, res) => res.status(410).json({ error: '服务端草稿已停用；未发布编辑仅保留在当前浏览器页面' }))
app.post('/api/settings/validate', (req, res) => {
  const settings = req.body?.settings || req.body
  const errors = validateSettings(settings)
  res.status(errors.length ? 422 : 200).json({ ok: !errors.length, errors })
})
app.post('/api/settings/publish', async (req, res) => {
  const body = req.body || {}, settings = body.settings
  if (!settings) return res.status(400).json({ error: 'settings 缺失' })
  const errors = validateSettings(settings)
  if (errors.length) return res.status(422).json({ error: '配置校验失败', errors })
  try { const current = await controlSystemProfile(), expected = body.expected_version ?? current.resourceVersion, out = await publishControlChange({ chatId: 0, expectedVersion: expected, patch: { settings }, note: body.change_note || settings.change_note || '', confirm: true, scope: 'system', changeSetId: draftIdOf(body) }); res.json({ ok: true, version: out.resourceVersion, changeSet: true, hotReload: '立即生效' }) } catch (error) { sendControlError(res, error) }
})
app.get('/api/settings/versions', (_req, res) => res.status(410).json({ error: '本地版本历史已停用；版本和回滚必须由 Control API ChangeSet 统一提供' }))
app.post('/api/settings/rollback', (_req, res) => res.status(410).json({ error: '本地回滚已停用；请通过 Control API ChangeSet 发布显式恢复变更' }))
app.get('/api/settings/audit', (_req, res) => res.status(410).json({ error: '本地设置审计已停用；请使用 Control API 审计' }))
app.get('/api/admin/audit', (req, res) => {
  let rows = []
  try { rows = fs.readFileSync(path.join(DATA_DIR, 'admin-audit.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse).slice(-200).reverse() } catch {}
  res.json({ rows })
})

// 开源交付初始化状态：只读检查，供首次接入向导和健康检查复用。
app.get('/api/setup/status', async (req, res) => {
  let config, system
  try { [config, system] = await Promise.all([controlConfig(), controlSystemProfile()]) } catch (error) { return sendControlError(res, error) }
  const cfg = config.data || {}
  const settings = system.data?.settings || defaultSettings()
  const groups = Array.isArray(cfg.managed_groups) ? cfg.managed_groups : []
  let botTokenOk = !!readModelEnv().env.BOT_TOKEN
  // 最小权限沙箱下（例如 BFF 以非 root 运行、无法直接读机器人 env 中的 BOT_TOKEN），
  // 若 Control API /health 返回 ok===true，说明机器人凭据已加载并在线运行。
  if (!botTokenOk) {
    try {
      const h = await controlRequest('/health')
      const hd = h?.data && typeof h.data === 'object' ? h.data : h
      botTokenOk = hd?.ok === true
    } catch { botTokenOk = false }
  }
  const checks = [
    { key: 'bot_token', label: '机器人凭据', ok: botTokenOk, blocking: true },
    { key: 'managed_group', label: '至少接入一个群组', ok: groups.length > 0, blocking: true },
    { key: 'settings', label: '策略配置有效', ok: validateSettings(settings).length === 0, blocking: true },
    { key: 'templates', label: '默认策略模板', ok: Object.keys(settings.templates || {}).length > 0, blocking: false },
    { key: 'data_dir', label: '数据目录可写', ok: (() => { try { fs.accessSync(DATA_DIR, fs.constants.W_OK); return true } catch { return false } })(), blocking: true },
  ]
  res.json({ ready: checks.filter(x => x.blocking).every(x => x.ok), checks, next: checks.find(x => x.blocking && !x.ok)?.key || 'done', groups, version: settings.version, configVersion: config.resourceVersion })
})

app.get('/api/setup/backup', async (req, res) => {
  try {
    const [config, system] = await Promise.all([controlConfig(), controlSystemProfile()])
    const data = system.data || {}
    res.json({ exported_at: new Date().toISOString(), version: data.settings?.version || system.resourceVersion, configVersion: config.resourceVersion, files: { 'config.json': config.data || null, 'settings.json': data.settings || null, 'wordlists.json': data.wordlists || null, 'group_state.json': data.groupStates || null } })
  } catch (error) { sendControlError(res, error) }
})

// P0 (R180): 4-step Setup Wizard — BotFather Token 测活与安全落盘
app.post('/api/setup/bot/test', async (req, res) => {
  const token = String(req.body?.token || '').trim()
  if (!token || !/^\d+:[A-Za-z0-9_-]{20,}$/.test(token)) {
    return res.status(400).json({ ok: false, error: '无效的 BotFather Token 格式（应为 数字:密钥）' })
  }
  try {
    const resp = await fetch(`https://api.telegram.org/bot${token}/getMe`, { signal: AbortSignal.timeout(8000) })
    const data = await resp.json()
    if (!data?.ok) return res.status(400).json({ ok: false, error: data?.description || 'Telegram 校验失败' })
    res.json({ ok: true, bot: { id: data.result.id, username: data.result.username, firstName: data.result.first_name, canReadAllGroupMessages: !!data.result.can_read_all_group_messages } })
  } catch (error) {
    res.status(502).json({ ok: false, error: '无法连接 Telegram API: ' + (error?.message || String(error)) })
  }
})

app.post('/api/setup/bot/save', async (req, res) => {
  const token = String(req.body?.token || '').trim()
  const alertChatId = String(req.body?.alertChatId || '').trim()
  if (!token || !/^\d+:[A-Za-z0-9_-]{20,}$/.test(token)) {
    return res.status(400).json({ ok: false, error: '无效的 BotFather Token 格式' })
  }
  try {
    const outPath = path.join(DATA_DIR, 'bot-setup-credentials.env')
    const lines = [`BOT_TOKEN=${token}`]
    if (alertChatId) lines.push(`ALERT_CHAT_ID=${alertChatId}`)
    fs.writeFileSync(outPath, lines.join('\n') + '\n', { mode: 0o600 })
    res.json({ ok: true, savedPath: outPath, message: '凭据已以 0600 权限安全保存，重启机器人服务后生效。' })
  } catch (error) {
    res.status(500).json({ ok: false, error: '保存凭据失败: ' + (error?.message || String(error)) })
  }
})

app.get('/api/groups/discover', async (req, res) => {
  try { res.json((await controlRequest('/groups/discover'))?.data || { groups: [], total: 0 }) } catch (error) { sendControlError(res, error) }
})

// M1 (C48): 导出脱敏可迁移配置包（不含 BOT_TOKEN / API_KEY / 群组 ID）
app.get('/api/setup/export-sanitized', async (req, res) => {
  try {
    const system = await controlSystemProfile()
    const data = system.data || {}
    const settings = data.settings ? { ...data.settings, groups: {} } : null
    res.json({
      schema: 'tg-go-bot-portable-config/v1',
      exportedAt: new Date().toISOString(),
      sanitized: true,
      settings,
      wordlists: data.wordlists || null,
    })
  } catch (error) { sendControlError(res, error) }
})

// P1-P2 (R180): MECE 观察标注调优台代理接口
app.get('/api/moderation/eval-summary', async (req, res) => {
  const qs = new URLSearchParams()
  if (req.query.hours) qs.set('hours', String(req.query.hours))
  if (req.query.chatId) qs.set('chatId', String(req.query.chatId))
  try { res.json((await controlRequest(`/moderation/eval-summary?${qs.toString()}`))?.data || {}) } catch (error) { sendControlError(res, error) }
})
app.get('/api/calibration/cycles', async (req, res) => {
  try { res.json((await controlRequest('/calibration/cycles'))?.data || { cycles: [] }) } catch (error) { sendControlError(res, error) }
})
app.post('/api/calibration/cycles', async (req, res) => {
  try { res.status(201).json((await controlRequest('/calibration/cycles', { method: 'POST', body: req.body }))?.data || {}) } catch (error) { sendControlError(res, error) }
})
app.get('/api/calibration/samples', async (req, res) => {
  const qs = new URLSearchParams()
  for (const k of ['chatId', 'stratum', 'unlabeledOnly', 'limit']) if (req.query[k] !== undefined) qs.set(k, String(req.query[k]))
  try { res.json((await controlRequest(`/calibration/samples?${qs.toString()}`))?.data || { samples: [], total: 0 }) } catch (error) { sendControlError(res, error) }
})
app.post('/api/calibration/samples/:sampleId/label', async (req, res) => {
  try { res.json((await controlRequest(`/calibration/samples/${encodeURIComponent(req.params.sampleId)}/label`, { method: 'POST', body: req.body }))?.data || {}) } catch (error) { sendControlError(res, error) }
})
app.get('/api/calibration/report', async (req, res) => {
  const qs = req.query.chatId ? `?chatId=${encodeURIComponent(String(req.query.chatId))}` : ''
  try { res.json((await controlRequest(`/calibration/report${qs}`))?.data || {}) } catch (error) { sendControlError(res, error) }
})
app.post('/api/calibration/replay', async (req, res) => {
  try { res.json((await controlRequest('/calibration/replay', { method: 'POST', body: req.body }))?.data || {}) } catch (error) { sendControlError(res, error) }
})
// M2 (R182/C49): 策略模板中心、单群灰度与一键回滚代理
app.get('/api/policy/presets', async (req, res) => {
  try { res.json((await controlRequest('/policy/presets'))?.data || { presets: [] }) } catch (error) { sendControlError(res, error) }
})
app.get('/api/policy/snapshots', async (req, res) => {
  try { res.json((await controlRequest('/policy/snapshots'))?.data || { snapshots: [] }) } catch (error) { sendControlError(res, error) }
})
app.post('/api/policy/canary/apply', async (req, res) => {
  try { res.json((await controlRequest('/policy/canary/apply', { method: 'POST', body: req.body }))?.data || {}) } catch (error) { sendControlError(res, error) }
})
app.post('/api/policy/snapshots/:id/rollback', async (req, res) => {
  try { res.json((await controlRequest(`/policy/snapshots/${encodeURIComponent(req.params.id)}/rollback`, { method: 'POST' }))?.data || {}) } catch (error) { sendControlError(res, error) }
})
// M3 (R183/C50): 多通道主动告警代理
app.get('/api/alerts/channels', async (req, res) => {
  try { res.json((await controlRequest('/alerts/channels'))?.data || {}) } catch (error) { sendControlError(res, error) }
})
app.put('/api/alerts/channels', async (req, res) => {
  try { res.json((await controlRequest('/alerts/channels', { method: 'PUT', body: req.body }))?.data || {}) } catch (error) { sendControlError(res, error) }
})
app.post('/api/alerts/test', async (req, res) => {
  try { res.json((await controlRequest('/alerts/test', { method: 'POST', body: req.body }))?.data || {}) } catch (error) { sendControlError(res, error) }
})
// M4 (R184/C51): 跨归档多日趋势与控制台操作审计日志
app.get('/api/moderation/history-trend', async (req, res) => {
  const qs = new URLSearchParams()
  if (req.query.days) qs.set('days', String(req.query.days))
  if (req.query.chatId) qs.set('chatId', String(req.query.chatId))
  try { res.json((await controlRequest(`/moderation/history-trend?${qs.toString()}`))?.data || { series: [] }) } catch (error) { sendControlError(res, error) }
})
app.get('/api/audit/console', (req, res) => {
  const p = path.join(DATA_DIR, 'console-audit.jsonl')
  try {
    if (!fs.existsSync(p)) return res.json({ items: [] })
    const lines = fs.readFileSync(p, 'utf8').trim().split('\n').filter(Boolean).slice(-100).reverse()
    const items = lines.map(l => { try { return JSON.parse(l) } catch { return null } }).filter(Boolean)
    res.json({ items })
  } catch (error) { res.status(500).json({ error: error?.message || String(error) }) }
})

// ── 模型配置兼容读取 ──
// 新模型中心是唯一写入入口；这些兼容字段只服务旧版总览和旧客户端。
const BOT_SERVICE_FILE = process.env.BOT_SERVICE_FILE || `/etc/systemd/system/${SERVICE}.service`
const MODEL_KEYS = ['BOT_TOKEN', 'API_BASE', 'API_KEY', 'AI_MODEL', 'AI_MODEL_FALLBACK', 'ALERT_CHAT_ID']

function readModelEnv() {
  try {
    const raw = fs.readFileSync(BOT_SERVICE_FILE, 'utf8')
    const env = parseServiceEnvironment(raw, file => fs.readFileSync(file, 'utf8'))
    return { ok: true, env, file: BOT_SERVICE_FILE }
  } catch {
    return { ok: false, env: readJson('model-config.json') || {}, file: 'data/model-config.json' }
  }
}

function modelCompatibilitySnapshot(payload) {
  const profile = payload?.data || {}, channels = Array.isArray(profile.channels) ? profile.channels : [], primary = channels.find(x => x.default) || channels.find(x => x.enabled) || {}, route = (profile.routes || []).find(x => x.id === 'moderation')
  return { file: 'bot model-registry.json', editable: false, environment: 'model-center', API_BASE: primary.baseUrl || '', API_KEY: '', AI_MODEL: route?.primary?.modelId || primary.defaultModel || '', AI_MODEL_FALLBACK: (route?.fallback || []).map(x => x.modelId).filter(Boolean).join(','), ALERT_CHAT_ID: '', channels, models: profile.models || [], routes: profile.routes || [], resourceVersion: payload?.resourceVersion || profile.version || 1 }
}
app.get('/api/model', async (req, res) => { try { res.json(modelCompatibilitySnapshot(await controlRequest('/models'))) } catch (error) { sendControlError(res, error) } })
app.put('/api/model', (req, res) => res.status(410).json({ error: '模型配置已迁移到左侧“模型配置”菜单，请使用模型渠道接口' }))
app.get('/api/model/list', async (req, res) => { try { const payload = await controlRequest('/models'); const catalog = Array.isArray(payload.data?.models) ? payload.data.models : []; res.json({ models: catalog.filter(x => x.available !== false).map(x => x.id), catalog }) } catch (error) { sendControlError(res, error) } })
app.post('/api/model/test', (req, res) => res.status(410).json({ error: '模型测试已迁移到模型渠道卡片，请选择渠道后测试' }))

// ── SSH 执行（tail 日志） ──
// BOT_HOST 设置时通过 ssh 取远端日志；为空时直接本机 journalctl（部署在 bot 同机时用）
function sshRun(args, cb) {
  const run = (cmd, cmdArgs) => {
    execFile(cmd, cmdArgs, { timeout: 15000, maxBuffer: SSH_MAX_BUFFER }, (err, stdout) => cb(err, stdout || ''))
  }
  if (BOT_HOST) {
    execFile('ssh', ['-o', 'StrictHostKeyChecking=accept-new', BOT_HOST, ...args], { timeout: 15000, maxBuffer: SSH_MAX_BUFFER }, (err, stdout) => cb(err, stdout || ''))
  } else {
    // 本地模式：args 形如 ['journalctl','-u',...]，去掉命令名
    run('journalctl', args.slice(1))
  }
}

// ── API ──
app.get('/api/health', async (req, res) => {
  try {
    const payload = await controlRequest('/health')
    const data = payload?.data && typeof payload.data === 'object' ? payload.data : payload
    // A-1：与 deploy-61.sh 的门禁 `grep -F '"ok":true'` 对齐——只有上游明确给出
    // ok:true 才算健康。历史实现只要 ok!==false（含 ok 缺失）就回 200，会把
    // 上游非 JSON / 半截响应呈现成「机器人在线」。
    if (data?.ok !== true) return res.status(503).json({ ok: false, error: '机器人健康检查未通过', code: 'bot_unhealthy' })
    res.json(data)
  } catch (error) {
    const status = Number.isInteger(error?.status) && error.status >= 400 && error.status <= 599 ? error.status : 503
    res.status(status).json({ ok: false, error: '无法读取机器人健康状态', code: error?.body?.code || 'control_unavailable' })
  }
})

// 主机与机器人性能统一由 Bot Control API 提供，8099 只做认证适配。
// B-6：与 /api/runtime 共用 fetchRuntimeUpstream()（TTL 10 s + 并发合并）。
app.get('/api/performance', async (req, res) => {
  try { const payload = await fetchRuntimeUpstream(); res.json(payload.data || payload) }
  catch (error) { sendControlError(res, error) }
})
app.get('/api/metrics', async (req, res) => {
  try { const payload = await controlRequest('/metrics'); res.json(payload.data || payload) }
  catch (error) { sendControlError(res, error) }
})

// Runtime metrics come from the bot-owned Control API. The journal is used
// only for the human-readable tail, so 8099 cannot silently disagree with the
// engine about queue, action or learning state.
app.get('/api/runtime', async (req, res) => {
  if (runtimeCache.data && Date.now() - runtimeCache.at < RUNTIME_TTL_MS) return res.json(runtimeCache.data)
  try {
    const payload = await fetchRuntimeUpstream()
    const profile = payload.data || payload
    const lines = await new Promise(resolve => sshRun(['journalctl', '-u', SERVICE, '--no-pager', '-n', '80'], (err, stdout) => resolve(err ? [] : redactLogLines((stdout || '').split('\n').filter(Boolean)))))
    const window = profile.engine?.window || {}
    const metrics = {
      messages: Number(window.messages || 0), warns: Number(window.warns || 0), bans: Number(window.bans || 0),
      votes: Number(window.votes || 0), aiCalls: Number(window.aiCalls || 0), aiFailures: Number(window.aiFailures || 0),
      aiFailRate: window.aiFailRate || '0.0%', queueDepth: Number(window.queueDepth || profile.engine?.aiQueueDepth || 0),
      queueFull: Number(window.queueFull || 0), overloadDrop: Number(window.overloadDrop || 0),
      degraded: !!window.degraded || !!profile.engine?.aiDegraded, cacheHits: Number(window.cacheHits || 0),
      adminUnknown: Number(window.adminUnknown || 0), handlerAvgMs: Number(window.handlerAvgMs || 0), handlerMaxMs: Number(window.handlerMaxMs || 0),
      actionPending: Number(profile.engine?.actionPending || 0), actionFailures: Number(profile.engine?.actionFailures || 0),
    }
    const out = { ok: true, service: SERVICE, lastStats: [...lines].reverse().find(line => line.includes('[运行统计]') || line.includes('[统计]')) || '', metrics, operations: profile.operations || {}, recent: lines.slice(-8) }
    runtimeCache = { at: Date.now(), data: out }
    res.json(out)
  } catch (error) {
    sendControlError(res, error)
  }
})

// Five-hour history for the operations overview. Global data comes from the
// bot's 5-minute counters; a selected group is derived from decision logs,
// because the bot's periodic counter is intentionally global-only.
function journalTime(line) {
  const stamp = line.match(/^(\d{4}-\d{2}-\d{2}T[^\s]+)/)?.[1]
  const at = stamp ? Date.parse(stamp) : NaN
  return Number.isFinite(at) ? at : 0
}

function runtimeStats(line) {
  const structured = line.match(/\[运行统计\]\s+(\{.*\})\s*$/)
  if (structured) {
    try {
      const value = JSON.parse(structured[1])
      return {
        messages: Number(value.messages || 0),
        warns: Number(value.warns || 0),
        bans: Number(value.bans || 0),
        votes: Number(value.votes || 0),
        aiCalls: Number(value.aiCalls || 0),
        aiFailures: Number(value.aiFailures || 0),
        aiFailRate: value.aiFailRate || '0.0%',
        queueDepth: Number(value.queueDepth || 0),
        queueFull: Number(value.queueFull || 0),
        degraded: !!value.degraded,
        cacheHits: Number(value.cacheHits || 0),
        handlerAvgMs: Number(value.handlerAvgMs || 0),
        handlerMaxMs: Number(value.handlerMaxMs || 0),
        structured: true,
      }
    } catch {}
  }
  const match = line.match(/\[统计\].*?消息(\d+).*?警告(\d+).*?封禁(\d+).*?投票(\d+).*?AI调用(\d+).*?全挂(\d+)\(([^)]*)\).*?队列深度(\d+).*?满(\d+).*?降级(\S+).*?缓存命中(\d+)/)
  if (!match) return null
  return {
    messages: Number(match[1]), warns: Number(match[2]), bans: Number(match[3]),
    votes: Number(match[4]), aiCalls: Number(match[5]), aiFailures: Number(match[6]),
    aiFailRate: match[7], queueDepth: Number(match[8]), queueFull: Number(match[9]),
    degraded: match[10] === 'true', cacheHits: Number(match[11]),
    handlerAvgMs: 0, handlerMaxMs: 0, structured: false,
  }
}

function runtimeEvent(line) {
  const match = line.match(/\[运行事件\]\s+(\{.*\})\s*$/)
  if (!match) return null
  try { return JSON.parse(match[1]) } catch { return null }
}

function runtimeGroup(line) {
  return line.match(/\bin\s+(.+?)(?:\s+->|\s+已|\s+自动|$)/)?.[1]?.trim() || ''
}

function emptyRuntimeBucket(at) {
  return { at, label: new Date(at).toLocaleTimeString('zh-CN', { timeZone: 'Asia/Shanghai', hour: '2-digit', minute: '2-digit' }), messages: 0, warns: 0, bans: 0, votes: 0, aiCalls: 0, total: 0 }
}

function buildRuntimeHistory(lines, selectedGroup, configuredGroups = []) {
  const hour = 60 * 60 * 1000
  const end = Date.now()
  const start = end - 5 * hour
  const buckets = Array.from({ length: 5 }, (_, i) => emptyRuntimeBucket(start + i * hour))
  const group = selectedGroup ? configuredGroups.find(g => String(g.id) === String(selectedGroup)) : null
  const groupName = group?.name ? String(group.name).trim() : ''
  const totals = { messages: 0, warns: 0, bans: 0, votes: 0, aiCalls: 0, total: 0 }
  const points = []
  let latest = null

  for (const line of lines) {
    const at = journalTime(line)
    if (!at || at < start || at > end) continue
    const index = Math.min(4, Math.max(0, Math.floor((at - start) / hour)))
    const bucket = buckets[index]

    if (!groupName) {
      const stats = runtimeStats(line)
      if (!stats) continue
      // 机器人每 5 分钟会相邻打印 [运行统计] JSON 与 [统计] 文本两行，避免同一窗口重复计入。
      if (stats.structured) {
        points.push({
          at,
          label: new Date(at).toLocaleTimeString('zh-CN', { timeZone: 'Asia/Shanghai', hour: '2-digit', minute: '2-digit' }),
          messages: stats.messages,
          bans: stats.bans,
          warns: stats.warns,
          votes: stats.votes,
          dispositions: stats.bans + stats.warns + stats.votes,
          aiCalls: stats.aiCalls,
          handlerAvgMs: Number(stats.handlerAvgMs.toFixed(1)),
          handlerMaxMs: Number(stats.handlerMaxMs.toFixed(1)),
          queueDepth: stats.queueDepth,
        })
      }
      bucket.messages += stats.messages; bucket.warns += stats.warns; bucket.bans += stats.bans
      bucket.votes += stats.votes; bucket.aiCalls += stats.aiCalls
      latest = stats
    } else {
      const event = runtimeEvent(line)
      if (event && event.type === 'decision') {
        if (String(event.chatId) !== String(selectedGroup)) continue
        bucket.messages++
        if (event.action === 'warn') bucket.warns++
        if (event.action === 'vote') bucket.votes++
        if (event.action === 'ban' || event.action === 'vote_spam') bucket.bans++
        continue
      }
      const lineGroup = runtimeGroup(line)
      if (lineGroup !== groupName) continue
      if (line.includes('[审核]')) bucket.messages++
      if (line.includes('[警告]') || line.includes('[警告升级]')) bucket.warns++
      if (line.includes('[投票]')) bucket.votes++
      if (line.includes('升级封禁')) bucket.bans++
    }
  }

  for (const bucket of buckets) {
    bucket.total = bucket.warns + bucket.bans + bucket.votes
    totals.messages += bucket.messages; totals.warns += bucket.warns; totals.bans += bucket.bans
    totals.votes += bucket.votes; totals.aiCalls += bucket.aiCalls; totals.total += bucket.total
  }
  return {
    ok: true,
    rangeHours: 5,
    chatId: group ? Number(group.id) : null,
    group: group ? { id: Number(group.id), name: group.name } : { id: null, name: '全部群组' },
    source: group ? 'decision_logs' : 'stats_logs',
    buckets,
    points: points.slice(-60),
    totals,
    latest,
    generatedAt: new Date().toISOString(),
  }
}

app.get('/api/runtime/history', async (req, res) => {
  const selectedGroup = String(req.query.chatId || '').trim()
  let configuredGroups = []
  try { configuredGroups = (await controlConfig()).data?.managed_groups || [] } catch (error) { return sendControlError(res, error) }
  if (selectedGroup && !configuredGroups.some(g => String(g.id) === selectedGroup)) {
    return res.status(404).json({ ok: false, error: '群组不存在或未托管' })
  }
  const cached = runtimeHistoryCache.get(selectedGroup)
  if (cached && Date.now() - cached.at < 10000) return res.json(cached.data)
  sshRun(['journalctl', '-u', SERVICE, '--since', '5 hours ago', '--no-pager', '-o', 'short-iso-precise'], (err, stdout) => {
    if (err) return res.json({ ok: false, rangeHours: 5, buckets: [], totals: {}, error: '无法读取机器人日志' })
    const data = buildRuntimeHistory((stdout || '').split('\n').filter(Boolean), selectedGroup, configuredGroups)
    runtimeHistoryCache.set(selectedGroup, { at: Date.now(), data })
    res.json(data)
  })
})

app.get('/api/overview', async (req, res) => {
  let control
  let config
  try { [control, config] = await Promise.all([controlSystemProfile(), controlConfig()]) } catch (error) { return sendControlError(res, error) }
  const cfg = config.data || { managed_groups: [] }
  const system = control.data || {}
  const wl = system.wordlists || { keyword_patterns: [], short_sensitive: [], fwd_probe_words: [], known_probe_words: [] }
  const gs = { groups: system.groupStates || {} }
  // C2：侧栏版本读的是本接口 → botVersion 必须实时解析（并把已取到的 Control 响应传入，
  // 避免为预留的 Control API 探测点重复打一次上游）。响应其余字段保持不变，前端零改动。
  const bot = await resolveBotVersion({ controlPayload: control })
  res.json({
    version: DASHBOARD_VERSION,
    botVersion: bot.version,
    groupCount: (cfg.managed_groups || []).length,
    groups: cfg.managed_groups || [],
    ownerId: cfg.owner_id || 0,
    kwTotal: (wl.keyword_patterns || []).length,
    shortSensitive: (wl.short_sensitive || []).length,
    probeWords: (wl.fwd_probe_words || []).length + (wl.known_probe_words || []).length,
    keywords: wl.keyword_patterns || [],
    modState: gs.groups || {},
    noBan: control.data?.noBanGroups || [],
    controlResourceVersion: control.resourceVersion,
    configResourceVersion: config.resourceVersion,
  })
})

app.get('/api/config', async (req, res) => {
  try {
    const payload = await controlConfig()
    res.json({ ...(payload.data || {}), version: payload.resourceVersion })
  } catch (error) { sendControlError(res, error) }
})
app.put('/api/config', async (req, res) => {
  const cfg = req.body
  if (!cfg || !Array.isArray(cfg.managed_groups)) return res.status(400).json({ error: 'managed_groups 缺失' })
  if (cfg.managed_groups.length > 1000) return res.status(422).json({ error: '托管群组数量超过上限' })
  const managedGroups = cfg.managed_groups.map(group => ({ id: Number(group?.id), name: String(group?.name || '').trim() }))
  if (managedGroups.some(group => !Number.isSafeInteger(group.id) || group.id === 0 || !group.name || Array.from(group.name).length > 200)) return res.status(422).json({ error: '群组必须包含有效的非零 Chat ID 和不超过 200 字的名称' })
  if (new Set(managedGroups.map(group => group.id)).size !== managedGroups.length) return res.status(422).json({ error: '托管群组存在重复 Chat ID' })
  try {
    const current = await controlConfig()
    const expectedVersion = cfg.expected_version ?? cfg.expectedVersion ?? cfg.version ?? current.resourceVersion
    const ownerId = cfg.owner_id ?? cfg.ownerId ?? current.data?.owner_id ?? 0
    const out = await publishControlChange({ scope: 'system', resource: 'managed-groups', expectedVersion, patch: { managedGroups, ownerId }, note: String(cfg.change_note || '更新托管群组配置').slice(0, 200), confirm: true, changeSetId: draftIdOf(cfg) })
    const published = out.data?.config || {}
    res.json({ ok: true, ...published, version: out.resourceVersion, changeSet: true })
  } catch (error) { sendControlError(res, error) }
})

app.get('/api/wordlists', async (req, res) => { try { const payload = await controlSystemProfile(); res.json({ ...(payload.data.wordlists || {}), version: payload.data?.resourceVersions?.wordlists || payload.resourceVersion }) } catch (error) { sendControlError(res, error) } })
app.put('/api/wordlists', async (req, res) => {
  const wl = req.body
  // B-1：缺 body / 非对象时历史实现会在 `wl[k]` 抛 TypeError → Express 默认 500
  // （非 production 还会回显栈与绝对路径）。这里显式回 400 JSON。
  if (!wl || typeof wl !== 'object' || Array.isArray(wl)) return res.status(400).json({ error: '词表载荷缺失或格式错误' })
  for (const k of ['keyword_patterns', 'short_sensitive', 'fwd_probe_words', 'known_probe_words']) {
    if (!Array.isArray(wl[k])) return res.status(400).json({ error: k + ' 必须是数组' })
  }
  const duplicate = Object.values(wl).flat().filter(x => typeof x === 'string').length !== new Set(Object.values(wl).flat().filter(x => typeof x === 'string')).size
  if (duplicate) return res.status(422).json({ error: '词表存在重复项，请先清理' })
  try {
    const current = await controlSystemProfile()
    const expectedVersion = wl.expected_version ?? current.data?.resourceVersions?.wordlists ?? current.resourceVersion
    const wordlists = {
      keyword_patterns: wl.keyword_patterns,
      short_sensitive: wl.short_sensitive,
      fwd_probe_words: wl.fwd_probe_words,
      known_probe_words: wl.known_probe_words,
    }
    const out = await publishControlChange({ chatId: 0, resource: 'wordlists', expectedVersion, patch: { wordlists }, note: '更新审核词表', confirm: true, scope: 'system', changeSetId: draftIdOf(wl) })
    res.json({ ok: true, version: out.resourceVersion, changeSet: true, hotReload: '≤30s 生效' })
  } catch (error) { sendControlError(res, error) }
})

// 白名单是机器人 Control API 的系统级 ChangeSet 资源；8099 只负责表单
// 校验和展示，管理员自动同步条目不会被控制台覆盖。
app.get('/api/whitelist', async (req, res) => {
  try {
    const payload = await controlSystemProfile()
    res.json({ entries: payload.data?.whitelist || [], version: payload.data?.resourceVersions?.whitelist || payload.resourceVersion })
  } catch (error) { sendControlError(res, error) }
})
app.put('/api/whitelist', async (req, res) => {
  const body = req.body || {}
  const rawAdd = Array.isArray(body.add) ? body.add : []
  const remove = Array.isArray(body.remove) ? body.remove.map(Number) : []
  const add = rawAdd.map(item => ({
    userId: Number(item?.userId ?? item?.user_id ?? item?.id),
    name: String(item?.name || '').trim().slice(0, 160),
    username: String(item?.username || '').trim().replace(/^@/, '').slice(0, 160),
  }))
  if (!add.length && !remove.length) return res.status(400).json({ error: '白名单变更为空' })
  if (add.some(item => !Number.isInteger(item.userId) || item.userId <= 0) || remove.some(id => !Number.isInteger(id) || id <= 0)) {
    return res.status(422).json({ error: '用户 ID 必须是正整数' })
  }
  if (new Set([...add.map(item => item.userId), ...remove]).size !== add.length + remove.length) return res.status(422).json({ error: '同一用户不能同时重复变更' })
  try {
    const current = await controlSystemProfile()
    const expectedVersion = current.data?.resourceVersions?.whitelist || current.resourceVersion
    const out = await publishControlChange({ chatId: 0, resource: 'whitelist', expectedVersion, patch: { whitelist: { add, remove } }, note: body.note || '更新全局白名单', confirm: true, scope: 'system', changeSetId: draftIdOf(body) })
    res.json({ ok: true, version: out.resourceVersion, changeSet: true, entries: out.data?.profile?.whitelist || [] })
  } catch (error) { sendControlError(res, error) }
})

app.get('/api/group-state', async (req, res) => {
  try { const payload = await controlSystemProfile(); res.json({ groups: payload.data.groupStates || {}, version: payload.data?.resourceVersions?.['group-state'] || payload.resourceVersion }) }
  catch (error) { sendControlError(res, error) }
})
app.put('/api/group-state', async (req, res) => {
  if (!req.body || typeof req.body.groups !== 'object' || Array.isArray(req.body.groups)) return res.status(400).json({ error: 'groups 必须是对象' })
  if (Object.entries(req.body.groups).some(([id, enabled]) => !/^-?\d+$/.test(String(id)) || typeof enabled !== 'boolean')) return res.status(422).json({ error: 'groups 必须是 Chat ID 到布尔值的映射' })
  try {
    const current = await controlSystemProfile()
    const expectedVersion = req.body.expected_version ?? current.data?.resourceVersions?.['group-state'] ?? current.resourceVersion
    const out = await publishControlChange({ chatId: 0, resource: 'group-state', expectedVersion, patch: { groupStates: req.body.groups }, note: '更新群审核开关', confirm: true, scope: 'system', changeSetId: draftIdOf(req.body) })
    res.json({ ok: true, version: out.resourceVersion, changeSet: true })
  } catch (error) { sendControlError(res, error) }
})

app.get('/api/data', (req, res) => res.json(readJson('data.json') || {}))
app.get('/api/group/:chatId/messages', async (req, res) => { try { const p = await controlProfile(forwardId(req.params.chatId, 'chatId')); res.json({ welcome: p.data.protection.welcome, goodbye: p.data.protection.goodbye, version: p.resourceVersion }) } catch (error) { sendControlError(res, error) } })
app.put('/api/group/:chatId/messages', async (req, res) => { try { const current = await controlProfile(forwardId(req.params.chatId, 'chatId')), body = req.body || {}, out = await publishControlChange({ chatId: forwardId(req.params.chatId, 'chatId'), expectedVersion: body.expected_version ?? current.resourceVersion, patch: { protection: { welcome: body.welcome, goodbye: body.goodbye } }, note: `更新群 ${req.params.chatId} 欢迎与欢送`, changeSetId: draftIdOf(body) }); res.json({ ok: true, version: out.resourceVersion, changeSet: true, hotReload: '立即生效' }) } catch (error) { sendControlError(res, error) } })
app.get('/api/group/:chatId/controls', async (req, res) => { try { const p = await controlProfile(forwardId(req.params.chatId, 'chatId')); res.json({ captcha: p.data.protection.captcha, antiflood: p.data.protection.antiflood, ...p.data.contentManagement, version: p.resourceVersion }) } catch (error) { sendControlError(res, error) } })
app.get('/api/groups/controls-summary', async (req, res) => {
  try {
    const [system, config] = await Promise.all([controlSystemProfile(), controlConfig()])
    // groupStates is an independent resource and can legitimately retain a
    // dormant entry after a group is removed from managed_groups. Do not ask
    // the bot for profiles of those no-longer-managed IDs.
    const ids = (config.data?.managed_groups || []).map(group => String(group.id))
    const profiles = await Promise.all(ids.map(async id => [id, (await controlProfile(forwardId(id, 'chatId'))).data]))
    const groups = Object.fromEntries(profiles.map(([id, profile]) => [id, {
      captcha: !!profile.protection?.captcha?.enabled,
      systemMessageCleanup: profile.systemMessageCleanup || { enabled: true, ready: false, botStatus: 'unknown', message: '正在检测机器人删除权限' },
    }]))
    res.json({ groups, noBanGroups: system.data?.noBanGroups || [], version: system.resourceVersion })
  } catch (error) { sendControlError(res, error) }
})
app.put('/api/group/:chatId/controls', async (req, res) => { try { const current = await controlProfile(forwardId(req.params.chatId, 'chatId')), b = req.body || {}, out = await publishControlChange({ chatId: forwardId(req.params.chatId, 'chatId'), expectedVersion: b.expected_version ?? current.resourceVersion, patch: { protection: { captcha: b.captcha, antiflood: b.antiflood }, contentManagement: { rules: b.rules, filters: b.filters || [], locks: b.locks || {} } }, note: `更新群 ${req.params.chatId} 管理控制`, changeSetId: draftIdOf(b) }); res.json({ ok: true, version: out.resourceVersion, changeSet: true, hotReload: '立即生效' }) } catch (error) { sendControlError(res, error) } })
// Agent orchestration is owned by the bot Control API.  8099 only adapts
// authentication, browser payloads and response status; it does not keep
// plans, parse model protocols or write Agent audit files.
app.get('/api/agent/capabilities', async (req, res) => { try { res.json(await controlRequest('/agent/capabilities')) } catch (error) { sendControlError(res, error) } })
app.post('/api/agent/chat', async (req, res) => { try { res.json(await controlRequest('/agent/chat', { method: 'POST', body: req.body, timeoutMs: 135000 })) } catch (error) { sendControlError(res, error) } })
app.post('/api/agent/plan/:id/approve', async (req, res) => { try { res.json(await controlRequest(`/agent/plans/${forwardId(req.params.id)}/approve`, { method: 'POST', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })
app.post('/api/agent/plan/:id/reject', async (req, res) => { try { res.json(await controlRequest(`/agent/plans/${forwardId(req.params.id)}/reject`, { method: 'POST', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })
app.get('/api/agent/history', async (req, res) => { try { res.json(await controlRequest('/agent/history')) } catch (error) { sendControlError(res, error) } })
app.post('/api/agent/recommend', async (req, res) => { try { res.json(await controlRequest('/agent/recommend', { method: 'POST', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })
app.get('/api/probe-state', (req, res) => res.json(readJson('probe_state.json') || {}))
app.get('/api/spam-model', (req, res) => res.json(readJson('spam_model.json') || {}))
app.get('/api/appeal-state', (req, res) => res.json(readJson('appeal_state.json') || {}))
// C4：申诉与解封可视化数据（只读聚合 events.jsonl / appeal_data.json / appeal_state.json）。
// 与既有 /api/appeal-state（原始会话快照）和 /api/reconciliation/appeals/:userId（Control API 转发）
// 互不影响：本路由不写任何文件、不返回消息原文/部署路径；数据异常时给全 0 结构而非 500。
// 事件解析与响应体都由 appeals-store 缓存（mtime+size / TTL 30s），15MB 文件不会每请求解析。
app.get('/api/appeals/overview', (req, res) => {
  try {
    const requested = String(req.query.range || '').trim()
    const range = APPEALS_RANGES.includes(requested) ? requested : '7d'
    res.json(buildOverview({ dataDir: DATA_DIR, range }))
  } catch (error) {
    // 缺文件/坏 JSON 都已在 store 内兜底；走到这里属代码或 IO 意外，只回摘要不回栈。
    console.error(`[admin] /api/appeals/overview 失败: ${error?.message || error}`)
    res.status(500).json({ error: '申诉数据读取失败' })
  }
})
app.get('/api/rules/health', (req, res) => {
  try {
    const requested = String(req.query.range || '').trim()
    const range = APPEALS_RANGES.includes(requested) ? requested : '30d'
    res.json(buildRuleHealth({ dataDir: DATA_DIR, range }))
  } catch (error) {
    console.error(`[admin] /api/rules/health 失败: ${error?.message || error}`)
    res.status(500).json({ error: '规则健康度读取失败' })
  }
})
let forwardSamplesCache = { at: 0, payload: null }
app.get('/api/rules/forward-samples', (req, res) => {
  if (forwardSamplesCache.payload && Date.now() - forwardSamplesCache.at < 30000) {
    return res.json(forwardSamplesCache.payload)
  }
  sshRun(['journalctl', '-u', SERVICE, '--since', '24 hours ago', '-n', '3000', '--no-pager'], (err, stdout) => {
    if (err) return res.json({ samples: [], warning: '无法读取近 24h 转发抽检日志' })
    const safeLines = redactLogLines(String(stdout || '').split('\n')).join('\n')
    const payload = { samples: parseForwardPassSamples(safeLines, 25) }
    forwardSamplesCache = { at: Date.now(), payload }
    res.json(payload)
  })
})
app.get('/api/msglog', (req, res) => {
  const raw = readFile('msglog.jsonl') || ''
  res.json({ lines: redactLogLines(raw.split('\n').filter(Boolean).slice(-200)) })
})

app.get('/api/logs', (req, res) => {
  const requested = parseLogLines(req.query.lines)
  // B-2/A-3：非整数类型回 400（历史实现静默退化为默认值），合法越界值夹紧到 1..2000
  // （`-n -5` 会被 journalctl 判为 invalid option）。
  if (requested === null) return res.status(400).json({ error: 'lines 必须是 1-2000 之间的整数' })
  sshRun(['journalctl', '-u', SERVICE, '--no-pager', '-n', String(requested)], (err, stdout) => {
    // A-3：读取失败用 502 表达，且只回脱敏后的摘要，不回显命令行/路径/服务名细节。
    if (err) return res.status(502).json({ lines: [], error: '无法读取机器人日志', code: 'journal_read_failed' })
    res.json({ lines: redactLogLines(String(stdout || '').split('\n').filter(Boolean)) })
  })
})

// 规则文档页只保留 4 份当前有效文档（C8 规范化：删除历史流水与重复的架构/规则更新文档）
const DOCS = {
  MODERATION_RULES: 'MODERATION_RULES.md',
  MECE_TAXONOMY: 'MECE_TAXONOMY.md',
  ARCHITECTURE: 'ARCHITECTURE.md',
  OPEN_SOURCE_OPERATIONS: 'OPEN_SOURCE_OPERATIONS.md',
}
app.get('/api/doc/:name', (req, res) => {
  const file = Object.hasOwn(DOCS, req.params.name) ? DOCS[req.params.name] : null
  if (!file) return res.status(404).json({ error: '文档不存在' })
  // 优先 repo 根目录（开发机），其次部署目录 docs/，最后数据目录
  for (const dir of [path.join(__dirname, '..', '..'), path.join(__dirname, '..', 'docs'), DATA_DIR]) {
    const p = path.join(dir, file)
    if (fs.existsSync(p)) return res.send({ text: fs.readFileSync(p, 'utf8') })
  }
  res.status(404).json({ error: '文档文件缺失' })
})

// ── 静态托管（生产模式 dist/） ──
if (fs.existsSync(DIST)) {
  app.use(express.static(DIST, { setHeaders: (res, file) => {
    if (file.includes(`${path.sep}assets${path.sep}`)) res.setHeader('Cache-Control', 'public, max-age=31536000, immutable')
    else res.setHeader('Cache-Control', 'no-cache')
  } }))
  app.use((req, res, next) => {
    if (req.path.startsWith('/api/')) return next()
    res.sendFile(path.join(DIST, 'index.html'))
  })
}

// B-1：兜底错误中间件。任何未捕获异常（含 express.json 的解析失败）都返回 JSON，
// 且不回显栈、绝对路径或请求体原文——生产/预发环境都不再依赖 Express 默认处理器。
app.use((err, req, res, next) => {
  if (res.headersSent) return next(err)
  const status = Number.isInteger(err?.status) && err.status >= 400 && err.status <= 599 ? err.status : 500
  console.error(`[admin] ${req.method} ${req.originalUrl || req.url} -> ${status}: ${err?.message || err}`)
  if (!req.path.startsWith('/api/')) return res.status(status).type('text/plain').send('服务器内部错误')
  const message = status >= 500 ? '内部错误' : (err?.type === 'entity.parse.failed' ? '请求体不是合法 JSON' : String(err?.message || '请求失败').slice(0, 240))
  res.status(status).json({ error: message, ...(err?.code ? { code: String(err.code) } : {}) })
})

// R99：明文 HTTP 自动跳转 HTTPS。
// 浏览器/书签里常见的仍是 http://host:8099，而 8099 已改为 TLS——若不处理，
// 用户看到的会是「无法建立安全连接」而不是跳转。同一个端口无法同时用两种协议，
// 因此这里做**端口复用**：先嗅探首字节，0x16 是 TLS ClientHello → 交给 https
// 服务器；否则按明文 HTTP 处理 → 308 永久跳转到 https（308 保留方法与请求体，
// 优于 301/302）。这样无需额外占用 80 端口，也无需改防火墙。
let server = app
if (USE_TLS) {
  let credentials
  try {
    credentials = { cert: fs.readFileSync(TLS_CERT), key: fs.readFileSync(TLS_KEY) }
  } catch (error) {
    console.error(`[admin] TLS 证书加载失败（TLS_CERT=${TLS_CERT} TLS_KEY=${TLS_KEY}）: ${error.message}`)
    process.exit(1)
  }
  const tlsServer = https.createServer(credentials, app)
  const redirectServer = http.createServer((req, res) => {
    const host = String(req.headers.host || '').replace(/:\d+$/, '') || BIND_ADDR
    res.writeHead(308, {
      Location: `https://${host}:${PORT}${req.url || '/'}`,
      'Cache-Control': 'no-store',
      Connection: 'close',
    })
    res.end('Redirecting to HTTPS')
  })
  server = net.createServer((socket) => {
    socket.on('error', () => {})
    socket.once('data', (buf) => {
      socket.pause()
      if (buf[0] === 0x16) tlsServer.emit('connection', socket)
      else redirectServer.emit('connection', socket)
      socket.unshift(buf)
      socket.resume()
    })
  })
}

server.listen(PORT, BIND_ADDR, () => {
  console.log(`[admin] tg-go-bot 后台 API 监听 ${USE_TLS ? 'https' : 'http'}://${BIND_ADDR}:${PORT}`)
  if (USE_TLS) console.log('[admin] 明文 HTTP 请求将以 308 跳转到 HTTPS（同端口协议嗅探）')
  if (BIND_ADDR !== '127.0.0.1' && BIND_ADDR !== '::1') {
    console.log('[admin] 提示: 管理页对非回环地址开放，请确保 DASHBOARD_AUTH_TOKEN 已设置')
    if (!USE_TLS) console.log('[admin] 警告: 当前为明文 HTTP 且对非回环地址开放，登录令牌可被嗅探；建议配置 TLS_CERT/TLS_KEY')
  }
  console.log(`[admin] 数据目录: ${DATA_DIR}`)
  console.log(`[admin] 日志源: ${BOT_HOST ? BOT_HOST + ':' + SERVICE : `本机 journalctl (${SERVICE})`}`)
  console.log(`[admin] 管理端版本: ${DASHBOARD_VERSION}; Bot drop-in 声明版本: ${BOT_VERSION}`)
  // C2：启动后异步解析一次实时机器人版本（二进制自述 ~12ms，非阻塞）；失败不影响启动。
  void resolveBotVersion()
    .then(bot => console.log(`[admin] Bot 实时版本: ${bot.version}${bot.revision ? ` @${bot.revision.slice(0, 12)}` : ''}（来源: ${bot.source}）`))
    .catch(() => {})
})
