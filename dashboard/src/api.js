import axios from 'axios'
import { createExtraApi } from './extensions'

const http = axios.create({ baseURL: '/api', timeout: 20000 })
http.interceptors.response.use(response => response, error => {
  if (error.response?.status === 401) {
    invalidateGetCache()
    if (typeof window !== 'undefined') window.dispatchEvent(new Event('dashboard-auth-expired'))
  }
  return Promise.reject(error)
})
const getCache = new Map()
const getInflight = new Map()
const cacheGenerations = new Map()
function invalidateGetCache(paths = []) {
  const patterns = Array.isArray(paths) ? paths : [paths]
  const keys = new Set([...getCache.keys(), ...getInflight.keys()])
  for (const key of keys) {
    if (patterns.length && !patterns.some(path => key.startsWith(`${path}:`))) continue
    getCache.delete(key)
    cacheGenerations.set(key, (cacheGenerations.get(key) || 0) + 1)
    getInflight.delete(key)
  }
}
function cachedGet(path, config = {}, ttlMs = 1000) {
  const key = `${path}:${JSON.stringify(config.params || {})}`
  const cached = getCache.get(key)
  if (cached && Date.now() - cached.at < ttlMs) return Promise.resolve(cached.data)
  if (getInflight.has(key)) return getInflight.get(key)
  const generation = cacheGenerations.get(key) || 0
  let request
  request = http.get(path, config).then(response => {
    if ((cacheGenerations.get(key) || 0) === generation) getCache.set(key, { at: Date.now(), data: response.data })
    return response.data
  }).finally(() => { if (getInflight.get(key) === request) getInflight.delete(key) })
  getInflight.set(key, request)
  return request
}

export const api = {
  authStatus: () => http.get('/auth/status').then(r => r.data),
  login: (token) => http.post('/auth/login', { token }).then(r => r.data),
  logout: () => http.post('/auth/logout').then(r => { invalidateGetCache(); return r.data }),
  health: () => http.get('/health').then(r => r.data),
  capabilities: () => http.get('/v1/capabilities').then(r => r.data),
  // ChangeSet 是机器人 Control API 的公开写入契约。控制台页面当前不直接调用它们，
  // 但必须保留：外部脚本/后续 A-2（change_create_pending 复用草稿）恢复流程要用。
  createChangeSet: (data) => http.post('/v1/change-sets', data).then(r => r.data),
  publishChangeSet: (id, confirm = false) => http.post(`/v1/change-sets/${id}/publish`, { confirm }).then(r => { invalidateGetCache(['/overview', '/runtime', '/performance', '/metrics', '/model', '/models']); return r.data }),
  rejectChangeSet: (id) => http.post(`/v1/change-sets/${id}/reject`).then(r => r.data),
  // 总览
  overview: () => cachedGet('/overview'),
  runtime: () => cachedGet('/runtime'),
  performance: () => cachedGet('/performance'),
  runtimeHistory: (chatId = '') => http.get('/runtime/history', { params: chatId ? { chatId } : {} }).then(r => r.data),
  // 群组
  config: () => http.get('/config').then(r => r.data),
  saveConfig: (data) => http.put('/config', data).then(r => { invalidateGetCache(['/overview']); return r.data }),
  groupState: () => http.get('/group-state').then(r => r.data),
  saveGroupState: (data) => http.put('/group-state', data).then(r => { invalidateGetCache(['/overview']); return r.data }),
  // 词表
  wordlists: () => http.get('/wordlists').then(r => r.data),
  saveWordlists: (data) => http.put('/wordlists', data).then(r => { invalidateGetCache(['/overview', '/runtime', '/performance', '/metrics']); return r.data }),
  whitelist: () => http.get('/whitelist').then(r => r.data),
  saveWhitelist: (data) => http.put('/whitelist', data).then(r => r.data),
  // 模型配置
  model: () => cachedGet('/model'),
  models: () => cachedGet('/models'),
  createModelChannel: (data) => http.post('/models/channels', data).then(r => { invalidateGetCache(['/models', '/model', '/overview']); return r.data }),
  updateModelChannel: (id, data) => http.patch(`/models/channels/${encodeURIComponent(id)}`, data).then(r => { invalidateGetCache(['/models', '/model', '/overview']); return r.data }),
  deleteModelChannel: (id, data) => http.delete(`/models/channels/${encodeURIComponent(id)}`, { data }).then(r => { invalidateGetCache(['/models', '/model', '/overview']); return r.data }),
  updateModelSecret: (id, data) => http.put(`/models/channels/${encodeURIComponent(id)}/secret`, data).then(r => { invalidateGetCache(['/models', '/model', '/overview']); return r.data }),
  discoverModelChannel: (id) => http.post(`/models/channels/${encodeURIComponent(id)}/discover`, {}, { timeout: 35000 }).then(r => { invalidateGetCache(['/models', '/model']); return r.data }),
  testModelChannel: (id, data = {}) => http.post(`/models/channels/${encodeURIComponent(id)}/test`, data, { timeout: 35000 }).then(r => r.data),
  updateModelRoute: (id, data) => http.patch(`/models/routes/${encodeURIComponent(id)}`, data).then(r => { invalidateGetCache(['/models', '/model', '/overview']); return r.data }),
  createModelHarness: (data) => http.post('/models/harnesses', data).then(r => { invalidateGetCache(['/models', '/model', '/overview']); return r.data }),
  updateModelHarness: (id, data) => http.patch(`/models/harnesses/${encodeURIComponent(id)}`, data).then(r => { invalidateGetCache(['/models', '/model', '/overview']); return r.data }),
  selectHarnessModel: (id, data) => http.patch(`/models/harnesses/${encodeURIComponent(id)}/model`, data).then(r => { invalidateGetCache(['/models', '/model', '/overview']); return r.data }),
  testModelHarness: (id, data = {}) => http.post(`/models/harnesses/${encodeURIComponent(id)}/test`, data, { timeout: 70000 }).then(r => r.data),
  selectAgentModel: (id, data) => http.patch(`/agent/services/${encodeURIComponent(id)}/model`, data).then(r => { invalidateGetCache(['/models', '/model', '/overview']); return r.data }),
  deleteModelHarness: (id, data) => http.delete(`/models/harnesses/${encodeURIComponent(id)}`, { data }).then(r => { invalidateGetCache(['/models', '/model', '/overview']); return r.data }),
  validateSettings: (settings) => http.post('/settings/validate', { settings }).then(r => r.data),
  ...createExtraApi(http, invalidateGetCache),
  setupStatus: () => http.get('/setup/status').then(r => r.data),
  setupBackup: () => http.get('/setup/backup').then(r => r.data),
  groupSettings: (chatId) => http.get(`/settings/group/${chatId}`).then(r => r.data),
  groupMessages: (chatId) => http.get(`/group/${chatId}/messages`).then(r => r.data),
  saveGroupMessages: (chatId, data) => http.put(`/group/${chatId}/messages`, data).then(r => { invalidateGetCache(['/overview', '/runtime', '/performance', '/metrics']); return r.data }),
  groupControls: (chatId) => http.get(`/group/${chatId}/controls`).then(r => r.data),
  saveGroupControls: (chatId, data) => http.put(`/group/${chatId}/controls`, data).then(r => { invalidateGetCache(['/overview', '/runtime', '/performance', '/metrics']); return r.data }),
  controlsSummary: () => http.get('/groups/controls-summary').then(r => r.data),
  publishGroupSettings: (chatId, data) => http.post(`/settings/group/${chatId}/publish`, data).then(r => { invalidateGetCache(['/overview', '/runtime', '/performance', '/metrics']); return r.data }),
  // Agent 服务
  agentChat: (data) => http.post('/agent/chat', data, { timeout: 140000 }).then(r => r.data),
  agentApprove: (planId, confirm = false) => http.post(`/agent/plan/${planId}/approve`, { confirm }).then(r => r.data),
  agentReject: (planId) => http.post(`/agent/plan/${planId}/reject`).then(r => r.data),
  agentRecommend: (chatId) => http.post('/agent/recommend', { chatId }).then(r => r.data),
  agentPolicy: () => http.get('/agent/policy').then(r => r.data),
  agentUpdatePolicy: (data) => http.patch('/agent/policy', data).then(r => r.data),
  agentScenarios: () => http.get('/agent/scenarios').then(r => r.data),
  agentUpdateScenario: (id, data) => http.patch(`/agent/scenarios/${encodeURIComponent(id)}`, data).then(r => r.data),
  // 申诉与解封
  appealsOverview: (params) => cachedGet('/appeals/overview', { params }, 30000),
  rulesHealth: (params) => http.get('/rules/health', { params }).then(r => r.data),
  rulesForwardSamples: () => cachedGet('/rules/forward-samples', {}, 30000),
  // 日志
  logs: (lines = 200) => http.get('/logs', { params: { lines } }).then(r => r.data),
  // 文档
  doc: (name) => http.get(`/doc/${name}`).then(r => r.data),
}
