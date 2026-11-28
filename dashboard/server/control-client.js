const BASE = (process.env.BOT_CONTROL_URL || 'http://127.0.0.1:18081/control/v1').replace(/\/+$/, '')
const TOKEN = process.env.CONTROL_API_TOKEN || ''

export class ControlApiError extends Error {
  constructor(status, body) { super(body?.error || `Control API ${status}`); this.status = status; this.body = body }
}

// 上游 2xx 但不是 JSON（反代 HTML 错误页 / captive portal / 半截响应 / 空体）时
// 统一按上游故障处理。历史实现在 2xx 分支把 `{error:'…无效 JSON'}` 当正常返回值，
// 导致 /api/health 返回 HTTP 200 且 `ok` 缺失，前端 `ok!==false` 判定为「在线」（A-1）。
const NON_JSON_CODE = 'control_response_not_json'
const UPSTREAM_ERROR_CODE = 'control_upstream_error'
// publish 失败且无法撤销草稿时的对外 code：调用方必须复用同一 change_set_id 重试（A-2）。
export const CHANGE_CREATE_PENDING_CODE = 'change_create_pending'

function isPlainObject(value) { return !!value && typeof value === 'object' && !Array.isArray(value) }

function responseBody(payload, status) {
  if (isPlainObject(payload)) return payload
  if (typeof payload === 'string' && payload.trim()) return { error: payload.trim().slice(0, 200) }
  return { error: `Control API HTTP ${status}` }
}

// 历史遗留的 legacy 只读回退链（config/models + agent/*）已于 R99 移除：
//   - 触发条件 `payload.error === 'not found'` 永不成立——机器人对未知路径返回纯文本
//     `404 page not found`（非 JSON），故该分支在线上从未执行过；
//   - 即便放宽条件也无意义：/config、/models、/agent/{policy,scenarios} 均已由
//     Control API 原生提供（实测 HTTP 200），回退不会再被触发；
//   - 唯一只存在于回退中的 legacyModelCatalog「已配置但未发现」诊断，未在任何
//     活跃代码路径中出现（/api/models 是 controlRequest('/models') 的纯透传）。
// 因此整条链路是不可达死代码，删除不改变任何线上行为。
export async function controlRequest(path, { method = 'GET', body, timeoutMs = 10000 } = {}) {
  const headers = { Accept: 'application/json' }
  if (TOKEN) headers.Authorization = `Bearer ${TOKEN}`
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  let response
  try { response = await fetch(`${BASE}${path}`, { method, headers, body: body === undefined ? undefined : JSON.stringify(body), signal: AbortSignal.timeout(timeoutMs) }) }
  catch (error) {
    const timedOut = error?.name === 'TimeoutError' || error?.name === 'AbortError'
    throw new ControlApiError(503, { error: timedOut ? '机器人 Control API 响应超时' : '机器人 Control API 不可用', code: timedOut ? 'control_timeout' : 'control_unavailable' })
  }
  const raw = await response.text().catch(() => '')
  // 非 2xx 且响应体不是 JSON（例如纯文本 `404 page not found`）：保留上游状态码，
  // 但不回显原文，避免把上游页面/路径带进控制台错误体。
  if (!response.ok) {
    let parsed
    try { parsed = raw.trim() ? JSON.parse(raw) : null } catch { parsed = null }
    const body = isPlainObject(parsed) ? parsed : { error: `Control API HTTP ${response.status}` }
    if (!body.code) body.code = UPSTREAM_ERROR_CODE
    throw new ControlApiError(response.status, body)
  }
  let payload
  try { payload = raw.trim() ? JSON.parse(raw) : null } catch { payload = undefined }
  if (payload === undefined) throw new ControlApiError(502, { error: `Control API 返回非 JSON 响应 (HTTP ${response.status})`, code: NON_JSON_CODE })
  if (payload === null) throw new ControlApiError(502, { error: `Control API 返回空响应 (HTTP ${response.status})`, code: NON_JSON_CODE })
  return payload
}

export const controlProfile = chatId => controlRequest(`/groups/${chatId}/profile`)
export const controlSystemProfile = () => controlRequest('/system/profile')
export const controlConfig = () => controlRequest('/config')
export const controlResources = () => controlRequest('/resources')

const CHANGE_SET_ID_MAX = 160
function assertChangeSetId(value) {
  const id = String(value ?? '').trim()
  if (!id || id.length > CHANGE_SET_ID_MAX || /[\u0000-\u001f\u007f/\\]/.test(id)) {
    throw new ControlApiError(400, { error: '无效的 ChangeSet ID', code: 'invalid_change_set_id' })
  }
  return id
}

function publishFailureBody(error, changeSetId, { code, note, draftRetained, retriableWithSameDraft }) {
  const status = Number.isInteger(error?.status) && error.status >= 400 && error.status <= 599 ? error.status : 500
  const body = isPlainObject(error?.body) ? { ...error.body } : { error: String(error?.message || '变更发布失败') }
  const base = String(body.error || '变更发布失败').trim()
  return new ControlApiError(status, {
    ...body,
    error: `${base}（ChangeSet #${changeSetId}：${note}）`,
    code,
    changeSetId,
    draftRetained,
    retriableWithSameDraft,
  })
}

// A-2：create → publish 是两步写入，上游没有幂等键。这里的补偿策略：
//   1) publish 失败先尽力 reject，撤销草稿 → 不留孤儿（code=change_publish_failed_rejected）；
//   2) 传输超时/不可用 → 结果不确定，不盲目重试，回 change_publish_unknown；
//   3) 上游明确拒绝 → **复用同一 draft id** 重试一次 publish，绝不新建草稿；
//   4) 仍失败 → 回 change_create_pending + changeSetId，调用方可带
//      `change_set_id` 再次请求，届时直接 publish 既有草稿（见下方 changeSetId 入参）。
// 残余风险：HTTP 层的重试本身无幂等键，若客户端忽略 changeSetId 仍按原请求重发，
// 仍会新建草稿；完全幂等需要机器人侧提供幂等键/单步发布接口。
export async function publishControlChange({ scope = 'group', resource = 'bot-settings', chatId, expectedVersion, patch, note, actor = 'dashboard', confirm = false, changeSetId } = {}) {
  let id
  if (changeSetId !== undefined && changeSetId !== null && String(changeSetId).trim() !== '') {
    id = assertChangeSetId(changeSetId)
  } else {
    const created = await controlRequest('/change-sets', { method: 'POST', body: { scope, resource, targetId: scope === 'group' ? Number(chatId) : 0, expectedVersion: Number(expectedVersion), patch, note, actor } })
    if (created?.data?.id === undefined || created?.data?.id === null || String(created.data.id).trim() === '') {
      throw new ControlApiError(502, { error: 'Control API 未返回 ChangeSet ID', code: 'change_set_id_missing' })
    }
    id = assertChangeSetId(created.data.id)
  }

  const publish = () => controlRequest(`/change-sets/${encodeURIComponent(id)}/publish`, { method: 'POST', body: { confirm } })
  try {
    const published = await publish()
    return { ...published, changeSetId: id }
  } catch (error) {
    const rejected = await rejectChangeSetDraft(id)
    if (rejected) {
      throw publishFailureBody(error, id, { code: 'change_publish_failed_rejected', note: '草稿已撤销', draftRetained: false, retriableWithSameDraft: false })
    }
    const transportUnknown = error?.body?.code === 'control_timeout' || error?.body?.code === 'control_unavailable'
    if (transportUnknown) {
      throw publishFailureBody(error, id, { code: 'change_publish_unknown', note: '发布结果未知，请先核对机器人侧状态再复用同一 ChangeSet 重试', draftRetained: true, retriableWithSameDraft: true })
    }
    try {
      const published = await publish()
      return { ...published, changeSetId: id, changeSetRetried: true }
    } catch (retryError) {
      throw publishFailureBody(retryError, id, { code: CHANGE_CREATE_PENDING_CODE, note: '草稿未发布且未能撤销，重试请复用同一 change_set_id', draftRetained: true, retriableWithSameDraft: true })
    }
  }
}

// 上游若未提供 reject（404/405），这里静默失败，由调用方决定后续策略。
async function rejectChangeSetDraft(id) {
  try {
    await controlRequest(`/change-sets/${encodeURIComponent(id)}/reject`, { method: 'POST', body: { reason: 'dashboard publish failed' }, timeoutMs: 3000 })
    return true
  } catch { return false }
}

export function sendControlError(res, error) {
  if (res.headersSent) return
  const status = Number.isInteger(error?.status) && error.status >= 400 && error.status <= 599 ? error.status : 500
  const body = error?.body && typeof error.body === 'object' ? { ...error.body } : { error: String(error?.message || 'Control API 调用失败') }
  for (const key of Object.keys(body)) {
    if (typeof body[key] !== 'string') continue
    body[key] = body[key]
      .replace(/\bBearer\s+[^\s,;]+/ig, 'Bearer [REDACTED]')
      .replace(/\b(token|api[_-]?key|password|secret)\s*[:=]\s*[^\s,;]+/ig, '$1=[REDACTED]')
      .slice(0, 240)
  }
  res.status(status).json(body)
}
