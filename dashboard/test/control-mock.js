import http from 'node:http'

const port = Number(process.env.CONTROL_PORT || 18110)
const profile = {
  systemMessageCleanup: { enabled: true, ready: true, botStatus: 'administrator', canDeleteMessages: true, message: '机器人具备删除消息权限，入群/退群系统提示会自动清理' },
  protection: {
    welcome: { enabled: true, text: '欢迎' },
    goodbye: { enabled: false, text: '再见' },
    captcha: { enabled: true },
    antiflood: { enabled: true, messages: 5, seconds: 5 },
  },
  contentManagement: { rules: { text: '' }, filters: [], locks: {} },
  policyBinding: { template: 'standard', overrides: {} },
  policy: { templates: { standard: {} } },
}

const envelope = data => ({ schemaVersion: 1, resourceVersion: 7, data, warnings: [] })
const capabilities = envelope({ modules: [{ id: 'moderation', name: '内容审核' }], rules: [] })
const models = envelope({ version: 1, channels: [], models: [], routes: [] })
const agentProfiles = envelope({ version: 1, profiles: [{ id: 'console', name: '8099 控制台 Agent', scenario: 'console', mode: 'confirm', enabled: true, model: { channelId: '', modelId: '' }, fallback: [], harness: { contextScope: 'selected-group', maxTurns: 8, maxTokens: 700, temperature: 0.1, requireConfirmation: true } }] })
const config = { schemaVersion: 1, resourceVersion: 3, data: { version: 3, managed_groups: [{ id: -1001, name: 'Smoke 群' }], owner_id: 0 }, warnings: [] }

const server = http.createServer((req, res) => {
  const send = (status, payload) => {
    res.statusCode = status
    res.setHeader('Content-Type', 'application/json')
    res.end(JSON.stringify(payload))
  }
  if (req.url === '/control/v1/health') return send(200, envelope({ ok: true }))
  if (req.url === '/control/v1/metrics') return send(200, envelope({ business: { decisionCount: 0, groupRiskRank: [] }, modelFallbackRate: 0, operations: {} }))
  if (req.url === '/control/v1/capabilities') return send(200, capabilities)
  if (req.url === '/control/v1/resources') return send(200, envelope({ schemaVersion: 1, resources: [{ id: 'managed-groups', owner: 'common.config', version: 3, writable: true }] }))
  if (req.url === '/control/v1/config' && req.method === 'GET') return send(200, config)
  if (req.url === '/control/v1/models' && req.method === 'GET') return send(200, models)
  if (req.url === '/control/v1/agent/services' && req.method === 'GET') return send(200, envelope({ version: 1, policy: { enabled: true, privateEnabled: true, groupEnabled: true }, services: [{ id: 'smoke', name: 'Smoke Agent', provider: 'openai-compatible', baseUrl: 'http://127.0.0.1:1/v1', model: 'smoke-model', apiKeyConfigured: false, enabled: true, default: true }] }))
  if (req.url === '/control/v1/agent/policy' && req.method === 'GET') return send(200, envelope({ policy: { enabled: true, privateEnabled: true, groupEnabled: true, groupRequireMention: true, groupAllowCommands: true, maxTurns: 8, maxMessageRunes: 2000, maxReplyRunes: 3800 } }))
  if (req.url === '/control/v1/agent/capabilities' && req.method === 'GET') return send(200, envelope({ mode: 'controlled-config-agent', confirmationRequired: true }))
  if (req.url === '/control/v1/agent/chat' && req.method === 'POST') return send(200, { ok: true, message: '已生成配置预览', intent: 'propose', plan: { id: 'smoke-agent-plan', risk: 'high', actions: [{ tool: 'group_policy_patch', changes: { moderation: { ai: false } } }] }, context: { settingsVersion: 1 } })
  if (/^\/control\/v1\/agent\/plans\/[^/]+\/approve$/.test(req.url || '') && req.method === 'POST') return send(200, { ok: true, results: [{ changeSet: true }] })
  if (req.url === '/control/v1/agent/profiles' && req.method === 'GET') return send(200, agentProfiles)
  if (req.url === '/control/v1/system/profile') return send(200, envelope({ settings: {}, wordlists: {}, groupStates: { '-1001': true } }))
  if (/^\/control\/v1\/groups\/-?\d+\/profile$/.test(req.url || '')) return send(200, envelope(profile))
  if (req.url === '/control/v1/change-sets' && req.method === 'POST') return send(201, envelope({ id: 'smoke-plan' }))
  if (req.url === '/control/v1/change-sets/smoke-plan/publish' && req.method === 'POST') return send(200, envelope({ profile }))
  return send(404, { error: 'not found' })
})

server.listen(port, '127.0.0.1', () => console.log(`control mock listening ${port}`))
