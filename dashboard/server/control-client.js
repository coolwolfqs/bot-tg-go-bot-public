const BASE = (process.env.BOT_CONTROL_URL || 'http://127.0.0.1:18081/control/v1').replace(/\/+$/, '')
const TOKEN = process.env.CONTROL_API_TOKEN || ''

export class ControlApiError extends Error {
  constructor(status, body) { super(body?.error || `Control API ${status}`); this.status = status; this.body = body }
}

export async function controlRequest(path, { method = 'GET', body, timeoutMs = 10000 } = {}) {
  const headers = { Accept: 'application/json' }
  if (TOKEN) headers.Authorization = `Bearer ${TOKEN}`
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  let response
  try { response = await fetch(`${BASE}${path}`, { method, headers, body: body === undefined ? undefined : JSON.stringify(body), signal: AbortSignal.timeout(timeoutMs) }) }
  catch (error) { throw new ControlApiError(503, { error: `机器人 Control API 不可用: ${error.message}` }) }
  const payload = await response.json().catch(() => ({ error: `Control API 返回无效 JSON (${response.status})` }))
  if (!response.ok) throw new ControlApiError(response.status, payload)
  return payload
}

export const controlProfile = chatId => controlRequest(`/groups/${chatId}/profile`)
export const controlSystemProfile = () => controlRequest('/system/profile')
export const controlConfig = () => controlRequest('/config')
export const controlResources = () => controlRequest('/resources')

export async function publishControlChange({ scope = 'group', resource = scope === 'group' ? 'bot-settings' : 'bot-settings', chatId, expectedVersion, patch, note, actor = 'dashboard', confirm = false }) {
  const created = await controlRequest('/change-sets', { method: 'POST', body: { scope, resource, targetId: scope === 'group' ? Number(chatId) : 0, expectedVersion: Number(expectedVersion), patch, note, actor } })
  const published = await controlRequest(`/change-sets/${created.data.id}/publish`, { method: 'POST', body: { confirm } })
  return { ...published, changeSetId: created.data.id }
}

export function sendControlError(res, error) {
  res.status(error?.status || 500).json(error?.body || { error: error?.message || 'Control API 调用失败' })
}
