import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'

const freePort = () => new Promise(resolve => { const server = net.createServer(); server.listen(0, '127.0.0.1', () => { const port = server.address().port; server.close(() => resolve(port)) }) })

test('8099 is an authenticated BFF and legacy writes become bot ChangeSets', async t => {
  const calls = []
  const controlPort = await freePort()
  const control = http.createServer((req, res) => {
    let raw = ''; req.on('data', chunk => { raw += chunk }); req.on('end', () => {
      const body = raw ? JSON.parse(raw) : null
      calls.push({ method: req.method, url: req.url, body })
      res.setHeader('Content-Type', 'application/json')
      if (req.url === '/control/v1/health' && req.method === 'GET') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 7, data: { ok: true }, warnings: [] }))
      if (req.url === '/control/v1/capabilities') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 7, data: { modules: [{ id: 'captcha', name: '验证码' }], rules: [] }, warnings: [] }))
      if (req.url === '/control/v1/resources') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 7, data: { schemaVersion: 1, resourceVersion: 7, resources: [{ id: 'group-state', owner: 'common.groupstate', version: 3, writable: true }] }, warnings: [] }))
      if (req.url === '/control/v1/metrics' && req.method === 'GET') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 7, data: { business: { decisionCount: 0, groupRiskRank: [] }, modelFallbackRate: 0, operations: {} }, warnings: [] }))
      if (req.url === '/control/v1/config' && req.method === 'GET') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 4, data: { version: 4, managed_groups: [{ id: -1001, name: '测试群' }], owner_id: 0 }, warnings: [] }))
      if (req.url === '/control/v1/models' && req.method === 'GET') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 3, data: { version: 3, channels: [{ id: 'gateway', name: '测试网关', provider: 'openai-compatible', baseUrl: 'http://127.0.0.1:3000/v1', apiKeyConfigured: true, enabled: true, default: true, defaultModel: 'test', modelCount: 1 }], models: [{ channelId: 'gateway', id: 'test', name: 'test', available: true }], routes: [] }, warnings: [] }))
      if (req.url === '/control/v1/agent/services' && req.method === 'GET') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 1, data: { version: 1, policy: { enabled: true, privateEnabled: true, groupEnabled: true }, services: [{ id: 'gateway', name: '测试网关', provider: 'openai-compatible', baseUrl: 'http://127.0.0.1:3000/v1', model: 'test', apiKeyConfigured: true, enabled: true, default: true }] }, warnings: [] }))
      if (req.url === '/control/v1/agent/complete' && req.method === 'POST') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 1, data: { serviceId: 'gateway', model: 'test', content: JSON.stringify({ message: '统一服务返回', intent: 'recommend', suggested_questions: ['查看风险'] }), fallback: false }, warnings: [] }))
      if (req.url === '/control/v1/agent/capabilities' && req.method === 'GET') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 7, data: { mode: 'controlled-config-agent', confirmationRequired: true }, warnings: [] }))
      if (req.url === '/control/v1/agent/chat' && req.method === 'POST') {
        if (body?.message === '添加关键词 新的广告词') return res.end(JSON.stringify({ ok: true, message: '已生成词表变更预览', intent: 'propose', plan: { id: 'agent-plan-1', risk: 'high', actions: [{ tool: 'wordlist_patch', changes: { add: { keyword_patterns: ['新的广告词'] } } }] }, aiUsed: false, model: '', serviceId: '', scenarioId: 'console', context: { settingsVersion: 7 } }))
        return res.end(JSON.stringify({ ok: true, message: '统一服务返回', intent: 'recommend', plan: null, aiUsed: true, model: 'test', serviceId: 'gateway', scenarioId: 'console', context: { settingsVersion: 7 } }))
      }
      if (req.url === '/control/v1/agent/plans/agent-plan-1/approve' && req.method === 'POST') return res.end(JSON.stringify({ ok: true, results: [{ changeSet: true }] }))
      if (req.url === '/control/v1/agent/policy' && req.method === 'GET') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 1, data: { policy: { enabled: true, privateEnabled: true, groupEnabled: true, groupRequireMention: true, groupAllowCommands: true, maxTurns: 8, maxMessageRunes: 2000, maxReplyRunes: 3800 } }, warnings: [] }))
      if (req.url === '/control/v1/agent/profiles' && req.method === 'GET') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 2, data: { version: 2, profiles: [{ id: 'console', name: '控制台', scenario: 'console', mode: 'confirm', enabled: true, model: { channelId: 'gateway', modelId: 'test' }, harness: { contextScope: 'selected-group', maxTurns: 8, maxTokens: 700, temperature: 0.1, requireConfirmation: true } }] }, warnings: [] }))
      if (req.url === '/control/v1/agent/services' && req.method === 'POST') { res.statusCode = 201; return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 2, data: { version: 2, policy: {}, services: [] }, warnings: [] })) }
      if (/^\/control\/v1\/agent\/services\/[^/]+$/.test(req.url || '') && req.method === 'PATCH') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 2, data: { version: 2, policy: {}, services: [] }, warnings: [] }))
      if (req.url === '/control/v1/agent/policy' && req.method === 'PATCH') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 2, data: { version: 2, policy: req.body?.policy || {}, services: [] }, warnings: [] }))
      if (req.url === '/control/v1/groups/-1001/profile') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 7, data: { identity: { id: -1001, name: '测试群' }, noBan: false, systemMessageCleanup: { enabled: true, ready: true, botStatus: 'administrator', canDeleteMessages: true, message: 'ok' }, protection: { welcome: { enabled: true, text: 'hi' }, goodbye: { enabled: false, text: 'bye' }, captcha: { enabled: true }, antiflood: { enabled: true, messages: 5, seconds: 5 } }, contentManagement: { rules: { text: '' }, filters: [], locks: {} }, policyBinding: { template: 'standard', overrides: {} }, policy: { moderation: { ai: true }, behavior: {}, ai: {}, punishment: { cross_group_ban: false }, appeal: {}, templates: { standard: {} } } }, warnings: [] }))
      if (req.url === '/control/v1/system/profile') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 7, data: { settings: { version: 7, templates: { standard: {} } }, wordlists: { keyword_patterns: [{ pattern: '已有词', category: 'ad', confidence: 0.8 }], short_sensitive: [], fwd_probe_words: [], known_probe_words: [] }, groupStates: { '-1001': true }, noBanGroups: [], resourceVersions: { 'group-state': 3, wordlists: 5, whitelist: 4 } }, warnings: [] }))
      if (req.url === '/control/v1/change-sets' && req.method === 'POST') { res.statusCode = 201; const id = body?.resource === 'managed-groups' ? 'config-plan' : 'plan-1'; return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: body?.resource === 'managed-groups' ? 4 : 7, data: { id } })) }
      if (req.url === '/control/v1/change-sets/config-plan/publish') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 5, data: { config: { version: 5, managed_groups: body?.managedGroups || [{ id: -1001, name: '测试群' }, { id: -1002, name: '新增群' }], owner_id: 0 } } }))
      if (req.url === '/control/v1/change-sets/plan-1/publish') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 8, data: { profile: {} } }))
      res.statusCode = 404; res.end(JSON.stringify({ error: 'not found' }))
    })
  })
  await new Promise(resolve => control.listen(controlPort, '127.0.0.1', resolve)); t.after(() => control.close())

  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'tg-bff-'))
  fs.writeFileSync(path.join(dataDir, 'config.json'), JSON.stringify({ managed_groups: [{ id: -1001, name: '测试群' }] }))
  const port = await freePort()
  const dashboardRoot = fs.existsSync(path.resolve('server/index.js')) ? path.resolve('.') : path.resolve('dashboard')
  const adminToken = 'admin+token/='
  const child = spawn(process.execPath, ['server/index.js'], { cwd: dashboardRoot, env: { ...process.env, PORT: String(port), NODE_ENV: 'production', BOT_DATA_DIR: dataDir, BOT_CONTROL_URL: `http://127.0.0.1:${controlPort}/control/v1`, DASHBOARD_AUTH_TOKEN: adminToken, BOT_SERVICE_FILE: path.join(dataDir, 'missing.service') }, stdio: ['ignore', 'pipe', 'pipe'] })
  t.after(() => child.kill('SIGTERM'))
  await new Promise((resolve, reject) => { const timer = setTimeout(() => reject(new Error('dashboard timeout')), 5000); child.stdout.on('data', chunk => { if (String(chunk).includes('监听')) { clearTimeout(timer); resolve() } }); child.once('exit', code => reject(new Error(`dashboard exited ${code}`))) })
  const base = `http://127.0.0.1:${port}`
  assert.equal((await fetch(`${base}/api/v1/capabilities`)).status, 401)
  const login = await fetch(`${base}/api/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ token: adminToken }) })
  assert.equal(login.status, 200)
  assert.match(login.headers.get('set-cookie') || '', /HttpOnly/)
  assert.match(login.headers.get('set-cookie') || '', /SameSite=Strict/)
  assert.doesNotMatch(login.headers.get('set-cookie') || '', /; Secure(?:;|$)/)
  const httpsLogin = await fetch(`${base}/api/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Forwarded-Proto': 'https' }, body: JSON.stringify({ token: adminToken }) })
  assert.equal(httpsLogin.status, 200)
  assert.match(httpsLogin.headers.get('set-cookie') || '', /; Secure(?:;|$)/)
  const cookie = login.headers.get('set-cookie')
  const health = await (await fetch(`${base}/api/health`)).json()
  assert.equal(health.ok, true)
  const csrfBlocked = await fetch(`${base}/api/config`, { method: 'PUT', headers: { Cookie: cookie, 'Content-Type': 'application/json' }, body: JSON.stringify({ version: 4, managed_groups: [{ id: -1001, name: '测试群' }] }) })
  assert.equal(csrfBlocked.status, 403)
  const sameOriginWrite = await fetch(`${base}/api/config`, { method: 'PUT', headers: { Cookie: cookie, Origin: base, 'Content-Type': 'application/json' }, body: JSON.stringify({ version: 4, managed_groups: [{ id: -1001, name: '测试群' }] }) })
  assert.equal(sameOriginWrite.status, 200)
  const headers = { Authorization: `Bearer ${adminToken}`, 'Content-Type': 'application/json' }
  const capabilities = await (await fetch(`${base}/api/v1/capabilities`, { headers })).json()
  assert.equal(capabilities.data.modules[0].id, 'captcha')
  const resources = await (await fetch(`${base}/api/v1/resources`, { headers })).json()
  assert.equal(resources.data.resources[0].id, 'group-state')
  const metrics = await (await fetch(`${base}/api/metrics`, { headers })).json()
  assert.ok(metrics.business)
  const models = await (await fetch(`${base}/api/models`, { headers })).json()
  assert.equal(models.data.channels[0].id, 'gateway')
  assert.ok(!JSON.stringify(models).includes('secret'))
  const profiles = await (await fetch(`${base}/api/agent/profiles`, { headers })).json()
  assert.equal(profiles.data.profiles[0].id, 'console')
  const services = await (await fetch(`${base}/api/agent/services`, { headers })).json()
  assert.equal(services.data.services[0].id, 'gateway')
  assert.equal(services.data.services[0].apiKeyConfigured, true)
  assert.ok(!JSON.stringify(services).includes('secret'))
  const serviceWrite = await fetch(`${base}/api/agent/services`, {
    method: 'POST', headers,
    body: JSON.stringify({ expectedVersion: 1, service: { id: 'local', name: '本地', baseUrl: 'http://127.0.0.1:3000/v1', model: 'test', apiKey: 'secret' } }),
  })
  assert.equal(serviceWrite.status, 410)
  const policyWrite = await fetch(`${base}/api/agent/policy`, {
    method: 'PATCH', headers,
    body: JSON.stringify({ expectedVersion: 1, policy: { enabled: true, privateEnabled: true, groupEnabled: true, groupRequireMention: true, groupAllowCommands: true, maxTurns: 8, maxMessageRunes: 2000, maxReplyRunes: 3800 } }),
  })
  assert.equal(policyWrite.status, 200)
  const settings = await (await fetch(`${base}/api/settings/group/-1001`, { headers })).json()
  assert.equal(settings.version, 7)
  assert.equal(settings.settingsVersion, 7)
  assert.equal(settings.binding.template, 'standard')
  const config = await (await fetch(`${base}/api/config`, { headers })).json()
  assert.equal(config.version, 4)
  assert.equal(config.managed_groups[0].id, -1001)
  const configWrite = await fetch(`${base}/api/config`, { method: 'PUT', headers, body: JSON.stringify({ version: 4, managed_groups: [{ id: -1001, name: '测试群' }, { id: -1002, name: '新增群' }] }) })
  assert.equal(configWrite.status, 200)
  const configCreate = calls.find(call => call.url === '/control/v1/change-sets' && call.body?.resource === 'managed-groups' && call.body?.patch?.managedGroups?.some(group => group.id === -1002))
  assert.equal(configCreate.body.expectedVersion, 4)
  assert.deepEqual(configCreate.body.patch.managedGroups[1], { id: -1002, name: '新增群' })
  const read = await fetch(`${base}/api/agent/chat`, { method: 'POST', headers, body: JSON.stringify({ chatId: -1001, message: '分析近期审核风险', serviceId: 'gateway' }) })
  assert.equal(read.status, 200)
  const readBody = await read.json()
  assert.equal(readBody.context.settingsVersion, 7)
  assert.equal(readBody.model, 'test')
  assert.equal(readBody.serviceId, 'gateway')
  const completion = calls.find(call => call.url === '/control/v1/agent/chat')
  assert.equal(completion.body.chatId, -1001)
  assert.equal(completion.body.message, '分析近期审核风险')
  const wordPlan = await fetch(`${base}/api/agent/chat`, { method: 'POST', headers, body: JSON.stringify({ chatId: -1001, message: '添加关键词 新的广告词' }) })
  assert.equal(wordPlan.status, 200)
  const wordPlanBody = await wordPlan.json()
  assert.equal(wordPlanBody.plan.actions[0].tool, 'wordlist_patch')
  const approved = await fetch(`${base}/api/agent/plan/${wordPlanBody.plan.id}/approve`, { method: 'POST', headers, body: JSON.stringify({ confirm: true }) })
  assert.equal(approved.status, 200)
  assert.equal((await approved.json()).results[0].changeSet, true)
  const legacy = await fetch(`${base}/api/group/-1001/messages`, { method: 'PUT', headers, body: JSON.stringify({ welcome: { enabled: true, text: 'new' }, goodbye: { enabled: false, text: 'bye' } }) })
  assert.equal(legacy.status, 200)
  assert.equal((await legacy.json()).changeSet, true)
  const create = calls.find(call => call.url === '/control/v1/change-sets' && call.body?.patch?.protection?.welcome)
  assert.equal(create.body.expectedVersion, 7)
  assert.equal(create.body.patch.protection.welcome.text, 'new')
  assert.ok(calls.some(call => call.url === '/control/v1/change-sets/plan-1/publish'))

  const states = await (await fetch(`${base}/api/group-state`, { headers })).json()
  assert.equal(states.groups['-1001'], true)
  const stateWrite = await fetch(`${base}/api/group-state`, { method: 'PUT', headers, body: JSON.stringify({ groups: { '-1001': false } }) })
  assert.equal(stateWrite.status, 200)
  const stateCreate = calls.find(call => call.url === '/control/v1/change-sets' && call.body?.patch?.groupStates)
  assert.equal(stateCreate.body.resource, 'group-state')
  assert.equal(stateCreate.body.expectedVersion, 3)
  assert.equal(stateCreate.body.scope, 'system')
  assert.equal(stateCreate.body.patch.groupStates['-1001'], false)

  const whitelist = await (await fetch(`${base}/api/whitelist`, { headers })).json()
  assert.deepEqual(whitelist.entries, [])
  const whitelistWrite = await fetch(`${base}/api/whitelist`, { method: 'PUT', headers, body: JSON.stringify({ add: [{ userId: 12345, name: 'Example Admin' }], note: '测试白名单' }) })
  assert.equal(whitelistWrite.status, 200)
  const whitelistCreate = calls.find(call => call.url === '/control/v1/change-sets' && call.body?.patch?.whitelist)
  assert.equal(whitelistCreate.body.scope, 'system')
  assert.equal(whitelistCreate.body.resource, 'whitelist')
  assert.equal(whitelistCreate.body.expectedVersion, 4)
  assert.equal(whitelistCreate.body.patch.whitelist.add[0].userId, 12345)

  const controls = await (await fetch(`${base}/api/groups/controls-summary`, { headers })).json()
  assert.equal(controls.groups['-1001'].captcha, true)
  assert.equal(controls.groups['-1001'].systemMessageCleanup.ready, true)
  assert.deepEqual(controls.noBanGroups, [])
  assert.equal(controls.version, 7)
})
