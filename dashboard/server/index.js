// tg-go-bot 后台 API 服务
// 用法:
//   dev:  node server/index.js                (数据读 ./data 快照)
//   生产: BOT_DATA_DIR=/var/lib/tg-go-bot BOT_HOST=localhost node server/index.js
//         (数据直读 bot 运行目录; BOT_HOST 提供 ssh 别名用于 tail 日志)
import express from 'express'
import { execFile } from 'node:child_process'
import crypto from 'node:crypto'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { controlConfig, controlProfile, controlRequest, controlResources, controlSystemProfile, publishControlChange, sendControlError } from './control-client.js'
import { redactLogLines } from './redact.js'
import { parseServiceEnvironment } from './service-env.js'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const PORT = process.env.PORT || 8099
const DATA_DIR = process.env.BOT_DATA_DIR || path.join(__dirname, '..', 'data')
const BOT_HOST = process.env.BOT_HOST || '' // ssh 别名/主机，如 61
const SERVICE = process.env.BOT_SERVICE || 'tg-bot-go'
const SSH_MAX_BUFFER = 16 * 1024 * 1024
function readReleaseVersion() {
  for (const file of [path.join(__dirname, '..', 'VERSION'), path.join(__dirname, '..', '..', 'VERSION')]) {
    try {
      const version = fs.readFileSync(file, 'utf8').trim()
      if (version) return version
    } catch {}
  }
  return 'unknown'
}
const VERSION = process.env.BOT_VERSION || readReleaseVersion()
const DIST = path.join(__dirname, '..', 'dist')
let runtimeCache = { at: 0, data: null }
const runtimeHistoryCache = new Map()

const app = express()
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
function tokenFrom(req) {
  const auth = req.headers.authorization || ''
  if (auth.startsWith('Bearer ')) return auth.slice(7)
  const cookies = String(req.headers.cookie || '').split(';').map(x => x.trim())
  const value = cookies.find(x => x.startsWith('tg_admin_token='))?.slice(15)
  if (value) {
    try { return decodeURIComponent(value) } catch { return value }
  }
  return req.headers['x-admin-token'] || ''
}
function tokenMatches(value) { if(!ADMIN_TOKEN||!value) return false; const a=Buffer.from(String(value)),b=Buffer.from(ADMIN_TOKEN); return a.length===b.length&&crypto.timingSafeEqual(a,b) }
function hasBearerToken(req) { return String(req.headers.authorization || '').startsWith('Bearer ') }
function requestUsesHttps(req) {
  if (req.secure) return true
  const forwardedProto = String(req.headers['x-forwarded-proto'] || '').split(',')[0].trim().toLowerCase()
  return forwardedProto === 'https'
}
function sameOrigin(req) { const origin = String(req.headers.origin || ''); if (!origin) return false; return origin === `${req.protocol}://${req.get('host')}` }
app.use((req, res, next) => { res.setHeader('X-Content-Type-Options', 'nosniff'); res.setHeader('X-Frame-Options', 'DENY'); res.setHeader('Referrer-Policy', 'same-origin'); res.setHeader('Permissions-Policy', 'camera=(), microphone=(), geolocation=()'); next() })
app.get('/api/auth/status',(req,res)=>res.json({required:AUTH_REQUIRED,authenticated:!AUTH_REQUIRED||tokenMatches(tokenFrom(req))}))
app.post('/api/auth/login',(req,res)=>{ if(!ADMIN_TOKEN)return res.status(503).json({error:'管理令牌未配置'}); if(!tokenMatches(req.body?.token))return res.status(401).json({error:'管理令牌无效'}); const secure = requestUsesHttps(req) ? '; Secure' : ''; res.setHeader('Set-Cookie','tg_admin_token='+encodeURIComponent(ADMIN_TOKEN)+'; HttpOnly; SameSite=Strict; Path=/; Max-Age=86400'+secure); res.json({ok:true,required:true}) })
app.use('/api',(req,res,next)=>{
  if(req.path==='/health'||req.path==='/auth/status'||req.path==='/auth/login') return next()
  if(!AUTH_REQUIRED || tokenMatches(tokenFrom(req))) {
    if (!INSECURE_LOCAL_MODE && !hasBearerToken(req) && ['POST', 'PUT', 'PATCH', 'DELETE'].includes(req.method) && !sameOrigin(req)) return res.status(403).json({error:'需要同源请求'})
    return next()
  }
  res.status(401).json({error:'需要登录管理控制台'})
})

// v1 是机器人本地 Control API 的认证 BFF；8099 不再复制领域规则。
app.get('/api/v1/capabilities', async (req, res) => { try { res.json(await controlRequest('/capabilities')) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/config', async (req, res) => { try { res.json(await controlConfig()) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/resources', async (req, res) => { try { res.json(await controlResources()) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/groups/:chatId/profile', async (req, res) => { try { res.json(await controlProfile(req.params.chatId)) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/system/profile', async (req, res) => { try { res.json(await controlSystemProfile()) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/runtime', async (req, res) => { try { res.json(await controlRequest('/runtime')) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/metrics', async (req, res) => { try { res.json(await controlRequest('/metrics')) } catch (error) { sendControlError(res, error) } })
app.post('/api/v1/change-sets', async (req, res) => { try { const out = await controlRequest('/change-sets', { method: 'POST', body: req.body }); res.status(201).json(out) } catch (error) { sendControlError(res, error) } })
app.get('/api/v1/change-sets/:id', async (req, res) => { try { res.json(await controlRequest(`/change-sets/${req.params.id}`)) } catch (error) { sendControlError(res, error) } })
app.post('/api/v1/change-sets/:id/publish', async (req, res) => { try { res.json(await controlRequest(`/change-sets/${req.params.id}/publish`, { method: 'POST', body: req.body })) } catch (error) { sendControlError(res, error) } })
app.post('/api/v1/change-sets/:id/reject', async (req, res) => { try { res.json(await controlRequest(`/change-sets/${req.params.id}/reject`, { method: 'POST', body: req.body })) } catch (error) { sendControlError(res, error) } })

// Global model center. The BFF forwards only authenticated requests; the
// browser receives channel metadata and discovered model IDs, never secrets.
app.get('/api/models', async (req, res) => { try { res.json(await controlRequest('/models')) } catch (error) { sendControlError(res, error) } })
app.post('/api/models/channels', async (req, res) => { try { const out = await controlRequest('/models/channels', { method: 'POST', body: req.body }); res.status(201).json(out) } catch (error) { sendControlError(res, error) } })
app.patch('/api/models/channels/:id', async (req, res) => { try { res.json(await controlRequest(`/models/channels/${encodeURIComponent(req.params.id)}`, { method: 'PATCH', body: req.body })) } catch (error) { sendControlError(res, error) } })
app.delete('/api/models/channels/:id', async (req, res) => { try { res.json(await controlRequest(`/models/channels/${encodeURIComponent(req.params.id)}`, { method: 'DELETE', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })
app.put('/api/models/channels/:id/secret', async (req, res) => { try { res.json(await controlRequest(`/models/channels/${encodeURIComponent(req.params.id)}/secret`, { method: 'PUT', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })
app.post('/api/models/channels/:id/discover', async (req, res) => { try { res.json(await controlRequest(`/models/channels/${encodeURIComponent(req.params.id)}/discover`, { method: 'POST', timeoutMs: 30000 })) } catch (error) { sendControlError(res, error) } })
app.post('/api/models/channels/:id/test', async (req, res) => { try { res.json(await controlRequest(`/models/channels/${encodeURIComponent(req.params.id)}/test`, { method: 'POST', body: req.body || {}, timeoutMs: 30000 })) } catch (error) { sendControlError(res, error) } })
app.post('/api/models/harnesses', async (req, res) => { try { const out = await controlRequest('/models/harnesses', { method: 'POST', body: req.body }); res.status(201).json(out) } catch (error) { sendControlError(res, error) } })
app.patch('/api/models/harnesses/:id', async (req, res) => { try { res.json(await controlRequest(`/models/harnesses/${encodeURIComponent(req.params.id)}`, { method: 'PATCH', body: req.body })) } catch (error) { sendControlError(res, error) } })
app.delete('/api/models/harnesses/:id', async (req, res) => { try { res.json(await controlRequest(`/models/harnesses/${encodeURIComponent(req.params.id)}`, { method: 'DELETE', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })

// Legacy Agent service reads remain only for upgrade compatibility. All
// service writes/tests are rejected; the single write authority is the model
// center above, while the Agent page owns only global scenarios. Harnesses
// remain model-center resources and are referenced by scenarioId.
app.get('/api/agent/services', async (req, res) => { try { res.json(await controlRequest('/agent/services')) } catch (error) { sendControlError(res, error) } })
const legacyAgentServiceGone = (_req, res) => res.status(410).json({ error: 'Agent 模型服务已迁移到左侧“模型配置”，请配置渠道和 Harness；Agent 页面只配置全局场景' })
app.post('/api/agent/services', legacyAgentServiceGone)
app.patch('/api/agent/services/:id', legacyAgentServiceGone)
app.delete('/api/agent/services/:id', legacyAgentServiceGone)
app.post('/api/agent/services/:id/test', legacyAgentServiceGone)
app.get('/api/agent/policy', async (req, res) => { try { res.json(await controlRequest('/agent/policy')) } catch (error) { sendControlError(res, error) } })
app.patch('/api/agent/policy', async (req, res) => { try { res.json(await controlRequest('/agent/policy', { method: 'PATCH', body: req.body })) } catch (error) { sendControlError(res, error) } })
app.get('/api/agent/profiles', async (req, res) => { try { res.json(await controlRequest('/agent/profiles')) } catch (error) { sendControlError(res, error) } })
app.post('/api/agent/profiles', async (req, res) => { try { const out = await controlRequest('/agent/profiles', { method: 'POST', body: req.body }); res.status(201).json(out) } catch (error) { sendControlError(res, error) } })
app.patch('/api/agent/profiles/:id', async (req, res) => { try { res.json(await controlRequest(`/agent/profiles/${encodeURIComponent(req.params.id)}`, { method: 'PATCH', body: req.body })) } catch (error) { sendControlError(res, error) } })
app.delete('/api/agent/profiles/:id', async (req, res) => { try { res.json(await controlRequest(`/agent/profiles/${encodeURIComponent(req.params.id)}`, { method: 'DELETE', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })
app.get('/api/agent/scenarios', async (req, res) => { try { res.json(await controlRequest('/agent/scenarios')) } catch (error) { sendControlError(res, error) } })
app.patch('/api/agent/scenarios/:id', async (req, res) => { try { res.json(await controlRequest(`/agent/scenarios/${encodeURIComponent(req.params.id)}`, { method: 'PATCH', body: req.body })) } catch (error) { sendControlError(res, error) } })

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
function writeJson(name, obj) {
  const target = path.join(DATA_DIR, name)
  const tmp = target + '.tmp'
  fs.mkdirSync(DATA_DIR, { recursive: true })
  fs.writeFileSync(tmp, JSON.stringify(obj, null, 2), { mode: 0o600 })
  fs.renameSync(tmp, target)
  try { fs.chmodSync(target, 0o600) } catch {}
  return true
}
const SETTINGS_FILE = 'settings.json'
const SETTINGS_DRAFT = 'settings-draft.json'
const SETTINGS_VERSIONS = path.join(DATA_DIR, 'settings-versions')
const SETTINGS_AUDIT = path.join(DATA_DIR, 'settings-audit.jsonl')
const defaultSettings = () => ({
  version: 1, updated_at: '', change_note: '',
  moderation: { keywords: true, bayes: true, bio: true, garbage: true, ai: true, bayes_ban_score: 1, bayes_warn_score: .3, bayes_min_evidence: 3 },
  behavior: { newcomer_days: 7, probe_ban_count: 2, cross_user_ban_count: 3 },
  ai: { auto_ban_confidence: .7, vote_confidence: .55, failure_threshold: 10 },
  punishment: { cross_group_ban: true, vote_limit: 3, vote_timeout_minutes: 10, warn_ban_threshold: 3 },
  appeal: { auto_unban: true, auto_unmute: true, max_success_count: 3 },
  templates: {}, groups: {},
})
const BUSINESS_MODULES = [
  { id: 'appeal', name: '解封申诉', scope: 'group', risk: 'medium', reload: 'hot', owner: '群管理员', fields: ['auto_unban', 'auto_unmute', 'max_success_count'] },
  { id: 'moderation', name: '内容审核', scope: 'group', risk: 'medium', reload: 'hot', owner: '群管理员', fields: ['keywords', 'bayes', 'bio', 'garbage', 'ai', 'bayes_ban_score', 'bayes_warn_score', 'bayes_min_evidence'] },
  { id: 'behavior', name: '行为识别', scope: 'group', risk: 'medium', reload: 'hot', owner: '群管理员', fields: ['newcomer_days', 'probe_ban_count', 'cross_user_ban_count'] },
  { id: 'ai', name: 'AI 审核', scope: 'group', risk: 'high', reload: 'hot', owner: '部署管理员', fields: ['auto_ban_confidence', 'vote_confidence', 'failure_threshold'] },
  { id: 'punishment', name: '封禁处罚', scope: 'group', risk: 'high', reload: 'hot', owner: '群管理员', fields: ['cross_group_ban', 'vote_limit', 'vote_timeout_minutes', 'warn_ban_threshold'] },
  { id: 'protection', name: '入群防护', scope: 'group', risk: 'medium', reload: 'mixed', owner: '群管理员', fields: ['captcha', 'welcome', 'antiflood'] },
  { id: 'management', name: '群内容管理', scope: 'group', risk: 'low', reload: 'mixed', owner: '群管理员', fields: ['wordlists', 'locks', 'rules'] },
]
const policyOf = s => ({ moderation: structuredClone(s.moderation), behavior: structuredClone(s.behavior), ai: structuredClone(s.ai), punishment: structuredClone(s.punishment), appeal: structuredClone(s.appeal) })
function deepMerge(a, b) { const out = structuredClone(a); for (const [k, v] of Object.entries(b || {})) out[k] = v && typeof v === 'object' && !Array.isArray(v) ? deepMerge(out[k] || {}, v) : v; return out }
function ensurePolicies(s) {
  const standard = policyOf(s)
  if (!Object.keys(s.templates || {}).length) s.templates = {
    standard,
    strict: deepMerge(standard, { behavior: { newcomer_days: 10 }, ai: { auto_ban_confidence: .68, vote_confidence: .5, failure_threshold: 8 } }),
    relaxed: deepMerge(standard, { behavior: { newcomer_days: 3, probe_ban_count: 3, cross_user_ban_count: 4 }, ai: { auto_ban_confidence: .8, vote_confidence: .65 } }),
    delete_only: deepMerge(standard, { punishment: { cross_group_ban: false } }),
  }
  for (const [k,v] of Object.entries(s.templates || {})) s.templates[k] = deepMerge(standard, v)
  s.groups ||= {}; return s
}
function effectiveSettings() {
  const base = defaultSettings(), saved = readJson(SETTINGS_FILE) || {}
  for (const section of ['moderation', 'behavior', 'ai', 'punishment', 'appeal']) base[section] = { ...base[section], ...(saved[section] || {}) }
  return ensurePolicies({ ...base, ...saved, moderation: base.moderation, behavior: base.behavior, ai: base.ai, punishment: base.punishment, appeal: base.appeal })
}
function effectiveGroup(settings, chatId) {
  const binding = settings.groups?.[String(chatId)] || { template: 'standard', overrides: {} }
  const template = settings.templates?.[binding.template] || policyOf(settings)
  return { binding, effective: deepMerge(template, binding.overrides || {}) }
}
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
  range(ap.max_success_count, 1, 20, '自动解封次数')
  return errors
}
function appendAudit(action, version, note, req) {
  fs.mkdirSync(DATA_DIR, { recursive: true })
  fs.appendFileSync(SETTINGS_AUDIT, JSON.stringify({ at: new Date().toISOString(), action, version, note: note || '', actor: req.ip }) + '\n', { mode: 0o600 })
  try { fs.chmodSync(SETTINGS_AUDIT, 0o600) } catch {}
}

app.get('/api/settings/schema', (req, res) => res.json({ schemaVersion: 1, sections: ['moderation', 'behavior', 'ai', 'punishment'], reload: 'hot', intervalSeconds: 5 }))
app.get('/api/modules', async (req, res) => { try { const payload = await controlRequest('/capabilities'); res.json({ schemaVersion: payload.schemaVersion, ...payload.data }) } catch (error) { sendControlError(res, error) } })
app.get('/api/settings/effective', async (req, res) => { try { const payload = await controlSystemProfile(), settings = payload.data.settings; res.json({ settings, draft: readJson(SETTINGS_DRAFT), validation: validateSettings(settings) }) } catch (error) { sendControlError(res, error) } })
app.get('/api/settings/group/:chatId', async (req, res) => { try { const [payload, config] = await Promise.all([controlProfile(req.params.chatId), controlConfig()]), p = payload.data, cfg = config.data || {}; res.json({ version: payload.resourceVersion, settingsVersion: payload.resourceVersion, groups: cfg.managed_groups || [], templates: p.policy.templates || {}, binding: p.policyBinding, effective: p.policy }) } catch (error) { sendControlError(res, error) } })
app.post('/api/settings/group/:chatId/publish', async (req, res) => { try { const body = req.body || {}, out = await publishControlChange({ chatId: req.params.chatId, expectedVersion: body.expected_version, patch: { policyBinding: { template: body.template, overrides: body.overrides || {} } }, note: body.change_note || `更新群 ${req.params.chatId} 策略`, confirm: true }); res.json({ ok: true, version: out.resourceVersion, effective: out.data.profile.policy, changeSet: true }) } catch (error) { sendControlError(res, error) } })
app.put('/api/settings/draft', (req, res) => {
  const settings = req.body?.settings || req.body
  writeJson(SETTINGS_DRAFT, settings)
  res.json({ ok: true, errors: validateSettings(settings) })
})
app.post('/api/settings/validate', (req, res) => {
  const settings = req.body?.settings || req.body
  const errors = validateSettings(settings)
  res.status(errors.length ? 422 : 200).json({ ok: !errors.length, errors })
})
app.post('/api/settings/publish', async (req, res) => {
  const body = req.body || {}, settings = body.settings || readJson(SETTINGS_DRAFT)
  if (!settings) return res.status(400).json({ error: '没有可发布的草稿' })
  const errors = validateSettings(settings)
  if (errors.length) return res.status(422).json({ error: '配置校验失败', errors })
  try { const current = await controlSystemProfile(), expected = body.expected_version ?? current.resourceVersion, out = await publishControlChange({ chatId: 0, expectedVersion: expected, patch: { settings }, note: body.change_note || settings.change_note || '', confirm: true, scope: 'system' }); try { fs.unlinkSync(path.join(DATA_DIR, SETTINGS_DRAFT)) } catch {}; res.json({ ok: true, version: out.resourceVersion, changeSet: true, hotReload: '立即生效' }) } catch (error) { sendControlError(res, error) }
})
app.get('/api/settings/versions', (req, res) => {
  fs.mkdirSync(SETTINGS_VERSIONS, { recursive: true })
  const versions = fs.readdirSync(SETTINGS_VERSIONS).filter(x => /^v\d+\.json$/.test(x)).map(x => readJson(path.join('settings-versions', x))).filter(Boolean)
  res.json({ current: effectiveSettings(), versions: versions.sort((a, b) => b.version - a.version) })
})
app.post('/api/settings/rollback', async (req, res) => {
  const target = Number(req.body?.version), old = readJson(path.join('settings-versions', `v${target}.json`))
  if (!old) return res.status(404).json({ error: '目标版本不存在' })
  try { const current = await controlSystemProfile(), out = await publishControlChange({ chatId: 0, expectedVersion: current.resourceVersion, patch: { settings: old }, note: `回滚自 v${target}`, confirm: true, scope: 'system' }); res.json({ ok: true, version: out.resourceVersion, changeSet: true }) } catch (error) { sendControlError(res, error) }
})
app.get('/api/settings/audit', (req, res) => {
  let rows = []; try { rows = fs.readFileSync(SETTINGS_AUDIT, 'utf8').split('\n').filter(Boolean).map(JSON.parse).slice(-100).reverse() } catch {}
  res.json({ rows })
})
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
  const checks = [
    { key: 'bot_token', label: '机器人凭据', ok: !!readModelEnv().env.BOT_TOKEN, blocking: true },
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

// ── 模型配置兼容读取 ──
// 新模型中心是唯一写入入口；这些兼容字段只服务旧版总览和旧客户端。
const BOT_SERVICE_FILE = process.env.BOT_SERVICE_FILE || '/etc/systemd/system/tg-bot-go.service'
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
app.get('/api/model/list', async (req, res) => { try { const payload = await controlRequest('/models'); res.json({ models: (payload.data?.models || []).map(x => x.id), catalog: payload.data?.models || [] }) } catch (error) { sendControlError(res, error) } })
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
    res.status(payload?.data?.ok === false ? 503 : 200).json(payload?.data || payload)
  } catch (error) { sendControlError(res, error) }
})

// 主机与机器人性能统一由 Bot Control API 提供，8099 只做认证适配。
app.get('/api/performance', async (req, res) => {
  try { const payload = await controlRequest('/runtime'); res.json(payload.data || payload) }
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
  if (runtimeCache.data && Date.now() - runtimeCache.at < 10000) return res.json(runtimeCache.data)
  try {
    const payload = await controlRequest('/runtime')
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
      return { messages: Number(value.messages || 0), warns: Number(value.warns || 0), bans: Number(value.bans || 0), votes: Number(value.votes || 0), aiCalls: Number(value.aiCalls || 0), aiFailures: Number(value.aiFailures || 0), aiFailRate: value.aiFailRate || '0.0%', queueDepth: Number(value.queueDepth || 0), queueFull: Number(value.queueFull || 0), degraded: !!value.degraded, cacheHits: Number(value.cacheHits || 0) }
    } catch {}
  }
  const match = line.match(/\[统计\].*?消息(\d+).*?警告(\d+).*?封禁(\d+).*?投票(\d+).*?AI调用(\d+).*?全挂(\d+)\(([^)]*)\).*?队列深度(\d+).*?满(\d+).*?降级(\S+).*?缓存命中(\d+)/)
  if (!match) return null
  return {
    messages: Number(match[1]), warns: Number(match[2]), bans: Number(match[3]),
    votes: Number(match[4]), aiCalls: Number(match[5]), aiFailures: Number(match[6]),
    aiFailRate: match[7], queueDepth: Number(match[8]), queueFull: Number(match[9]),
    degraded: match[10] === 'true', cacheHits: Number(match[11]),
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
  let latest = null

  for (const line of lines) {
    const at = journalTime(line)
    if (!at || at < start || at > end) continue
    const index = Math.min(4, Math.max(0, Math.floor((at - start) / hour)))
    const bucket = buckets[index]

    if (!groupName) {
      const stats = runtimeStats(line)
      if (!stats) continue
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
  res.json({
    version: VERSION,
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
  if (cfg.managed_groups.some(g => !g || !Number.isInteger(Number(g.id)) || !String(g.name || '').trim())) return res.status(422).json({ error: '群组必须包含有效 Chat ID 和名称' })
  try {
    const current = await controlConfig()
    const expectedVersion = cfg.expected_version ?? cfg.expectedVersion ?? cfg.version ?? current.resourceVersion
    const out = await publishControlChange({ scope: 'system', resource: 'managed-groups', expectedVersion, patch: { managedGroups: cfg.managed_groups, ownerId: cfg.owner_id }, note: '更新托管群组配置', confirm: true })
    const published = out.data?.config || {}
    res.json({ ok: true, ...published, version: out.resourceVersion, changeSet: true })
  } catch (error) { sendControlError(res, error) }
})

app.get('/api/wordlists', async (req, res) => { try { res.json((await controlSystemProfile()).data.wordlists) } catch (error) { sendControlError(res, error) } })
app.put('/api/wordlists', async (req, res) => {
  const wl = req.body
  for (const k of ['keyword_patterns', 'short_sensitive', 'fwd_probe_words', 'known_probe_words']) {
    if (!Array.isArray(wl[k])) return res.status(400).json({ error: k + ' 必须是数组' })
  }
  const duplicate = Object.values(wl).flat().filter(x => typeof x === 'string').length !== new Set(Object.values(wl).flat().filter(x => typeof x === 'string')).size
  if (duplicate) return res.status(422).json({ error: '词表存在重复项，请先清理' })
  try { const current = await controlSystemProfile(), expectedVersion = current.data?.resourceVersions?.wordlists || current.resourceVersion, out = await publishControlChange({ chatId: 0, resource: 'wordlists', expectedVersion, patch: { wordlists: wl }, note: '更新审核词表', confirm: true, scope: 'system' }); res.json({ ok: true, version: out.resourceVersion, changeSet: true, hotReload: '≤30s 生效' }) } catch (error) { sendControlError(res, error) }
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
    const out = await publishControlChange({ chatId: 0, resource: 'whitelist', expectedVersion, patch: { whitelist: { add, remove } }, note: body.note || '更新全局白名单', confirm: true, scope: 'system' })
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
    const expectedVersion = current.data?.resourceVersions?.['group-state'] || current.resourceVersion
    const out = await publishControlChange({ chatId: 0, resource: 'group-state', expectedVersion, patch: { groupStates: req.body.groups }, note: '更新群审核开关', confirm: true, scope: 'system' })
    res.json({ ok: true, version: out.resourceVersion, changeSet: true })
  } catch (error) { sendControlError(res, error) }
})

app.get('/api/data', (req, res) => res.json(readJson('data.json') || {}))
app.get('/api/group/:chatId/messages', async (req, res) => { try { const p = (await controlProfile(req.params.chatId)).data; res.json({ welcome: p.protection.welcome, goodbye: p.protection.goodbye }) } catch (error) { sendControlError(res, error) } })
app.put('/api/group/:chatId/messages', async (req, res) => { try { const current = await controlProfile(req.params.chatId), body = req.body || {}, out = await publishControlChange({ chatId: req.params.chatId, expectedVersion: current.resourceVersion, patch: { protection: { welcome: body.welcome, goodbye: body.goodbye } }, note: `更新群 ${req.params.chatId} 欢迎与欢送` }); res.json({ ok: true, version: out.resourceVersion, changeSet: true, hotReload: '立即生效' }) } catch (error) { sendControlError(res, error) } })
app.get('/api/group/:chatId/controls', async (req, res) => { try { const p = (await controlProfile(req.params.chatId)).data; res.json({ captcha: p.protection.captcha, antiflood: p.protection.antiflood, ...p.contentManagement }) } catch (error) { sendControlError(res, error) } })
app.get('/api/groups/controls-summary', async (req, res) => {
  try {
    const system = await controlSystemProfile()
    const ids = Object.keys(system.data?.groupStates || {})
    const profiles = await Promise.all(ids.map(async id => [id, (await controlProfile(id)).data]))
    const groups = Object.fromEntries(profiles.map(([id, profile]) => [id, {
      captcha: !!profile.protection?.captcha?.enabled,
      systemMessageCleanup: profile.systemMessageCleanup || { enabled: true, ready: false, botStatus: 'unknown', message: '正在检测机器人删除权限' },
    }]))
    res.json({ groups, noBanGroups: system.data?.noBanGroups || [], version: system.resourceVersion })
  } catch (error) { sendControlError(res, error) }
})
app.put('/api/group/:chatId/controls', async (req, res) => { try { const current = await controlProfile(req.params.chatId), b = req.body || {}, out = await publishControlChange({ chatId: req.params.chatId, expectedVersion: current.resourceVersion, patch: { protection: { captcha: b.captcha, antiflood: b.antiflood }, contentManagement: { rules: b.rules, filters: b.filters || [], locks: b.locks || {} } }, note: `更新群 ${req.params.chatId} 管理控制` }); res.json({ ok: true, version: out.resourceVersion, changeSet: true, hotReload: '立即生效' }) } catch (error) { sendControlError(res, error) } })
// Agent orchestration is owned by the bot Control API.  8099 only adapts
// authentication, browser payloads and response status; it does not keep
// plans, parse model protocols or write Agent audit files.
app.get('/api/agent/capabilities', async (req, res) => { try { res.json(await controlRequest('/agent/capabilities')) } catch (error) { sendControlError(res, error) } })
app.post('/api/agent/chat', async (req, res) => { try { res.json(await controlRequest('/agent/chat', { method: 'POST', body: req.body, timeoutMs: 135000 })) } catch (error) { sendControlError(res, error) } })
app.post('/api/agent/plan/:id/approve', async (req, res) => { try { res.json(await controlRequest(`/agent/plans/${encodeURIComponent(req.params.id)}/approve`, { method: 'POST', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })
app.post('/api/agent/plan/:id/reject', async (req, res) => { try { res.json(await controlRequest(`/agent/plans/${encodeURIComponent(req.params.id)}/reject`, { method: 'POST', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })
app.get('/api/agent/history', async (req, res) => { try { res.json(await controlRequest('/agent/history')) } catch (error) { sendControlError(res, error) } })
app.post('/api/agent/recommend', async (req, res) => { try { res.json(await controlRequest('/agent/recommend', { method: 'POST', body: req.body || {} })) } catch (error) { sendControlError(res, error) } })
app.get('/api/probe-state', (req, res) => res.json(readJson('probe_state.json') || {}))
app.get('/api/spam-model', (req, res) => res.json(readJson('spam_model.json') || {}))
app.get('/api/appeal-state', (req, res) => res.json(readJson('appeal_state.json') || {}))
app.get('/api/msglog', (req, res) => {
  const raw = readFile('msglog.jsonl') || ''
  res.json({ lines: redactLogLines(raw.split('\n').filter(Boolean).slice(-200)) })
})

app.get('/api/logs', (req, res) => {
  const lines = Math.min(parseInt(req.query.lines) || 200, 2000)
  sshRun(['journalctl', '-u', SERVICE, '--no-pager', '-n', String(lines)], (err, stdout) => {
    if (err) return res.json({ lines: [], error: String(err.message || err) })
    res.json({ lines: redactLogLines(stdout.split('\n').filter(Boolean)) })
  })
})

const DOCS = {
  MODERATION_RULES: 'MODERATION_RULES.md',
  MECE_TAXONOMY: 'MECE_TAXONOMY.md',
  ARCHITECTURE: 'ARCHITECTURE.md',
  OPEN_SOURCE_OPERATIONS: 'OPEN_SOURCE_OPERATIONS.md',
}
app.get('/api/doc/:name', (req, res) => {
  const file = DOCS[req.params.name]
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
  app.use(express.static(DIST))
  app.use((req, res, next) => {
    if (req.path.startsWith('/api/')) return next()
    res.sendFile(path.join(DIST, 'index.html'))
  })
}

app.listen(PORT, () => {
  console.log(`[admin] tg-go-bot 后台 API 监听 :${PORT}`)
  console.log(`[admin] 数据目录: ${DATA_DIR}`)
  console.log(`[admin] 日志源: ${BOT_HOST ? BOT_HOST + ':' + SERVICE : '（未配置 BOT_HOST，日志为空）'}`)
  console.log(`[admin] 版本: ${VERSION}`)
})
