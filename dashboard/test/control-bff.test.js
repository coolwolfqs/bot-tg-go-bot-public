import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'

const freePort = () => new Promise(resolve => { const server = net.createServer(); server.listen(0, '127.0.0.1', () => { const port = server.address().port; server.close(() => resolve(port)) }) })
// mock 上游一律 listen(0) 后读回实际端口：避免 freePort() 的 TOCTOU 竞态（并行跑测试文件时撞车）
async function listenRandom(server) {
  await new Promise((resolve, reject) => { server.once('error', reject); server.listen(0, '127.0.0.1', resolve) })
  return server.address().port
}
// P2：等待子进程 BFF 端口真正可连通，消除 macOS 下 stdout 打印「监听」后瞬时 ECONNREFUSED 抖动
async function waitForHttpReady(base, timeoutMs = 4000) {
  const deadline = Date.now() + timeoutMs
  let lastErr = null
  while (Date.now() < deadline) {
    try {
      const res = await fetch(`${base}/api/auth/status`)
      await res.body?.cancel()
      return
    } catch (err) {
      lastErr = err
      await new Promise(r => setTimeout(r, 40))
    }
  }
  throw lastErr || new Error(`BFF not reachable: ${base}`)
}

test('8099 is an authenticated BFF and legacy writes become bot ChangeSets', async t => {
  const calls = []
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
      if (req.url === '/control/v1/reconciliation/appeals/42?chatId=-1001&action=unban&fromUnix=1&to=2026-09-17' && req.method === 'GET') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 7, data: { userId: 42, checks: [{ chatId: -1001, action: 'unban' }] }, warnings: [] }))
      if (req.url === '/control/v1/reconciliation/appeals/42' && req.method === 'POST') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 8, data: { userId: 42, applied: body?.confirm === true }, warnings: [] }))
      if (req.url === '/control/v1/change-sets' && req.method === 'POST') { res.statusCode = 201; const id = body?.resource === 'managed-groups' ? 'config-plan' : 'plan-1'; return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: body?.resource === 'managed-groups' ? 4 : 7, data: { id } })) }
      if (req.url === '/control/v1/change-sets/config-plan/publish') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 5, data: { config: { version: 5, managed_groups: body?.managedGroups || [{ id: -1001, name: '测试群' }, { id: -1002, name: '新增群' }], owner_id: 0 } } }))
      if (req.url === '/control/v1/change-sets/plan-1/publish') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 8, data: { profile: {} } }))
      res.statusCode = 404; res.end(JSON.stringify({ error: 'not found' }))
    })
  })
  const controlPort = await listenRandom(control); t.after(() => control.close())

  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'tg-bff-'))
  fs.writeFileSync(path.join(dataDir, 'config.json'), JSON.stringify({ managed_groups: [{ id: -1001, name: '测试群' }] }))
  const port = await freePort()
  const dashboardRoot = fs.existsSync(path.resolve('server/index.js')) ? path.resolve('.') : path.resolve('dashboard')
  const adminToken = 'admin+token/='
  const child = spawn(process.execPath, ['server/index.js'], { cwd: dashboardRoot, env: { ...process.env, PORT: String(port), NODE_ENV: 'production', BOT_DATA_DIR: dataDir, BOT_CONTROL_URL: `http://127.0.0.1:${controlPort}/control/v1`, DASHBOARD_AUTH_TOKEN: adminToken, BOT_SERVICE_FILE: path.join(dataDir, 'missing.service') }, stdio: ['ignore', 'pipe', 'pipe'] })
  t.after(() => child.kill('SIGTERM'))
  await new Promise((resolve, reject) => { const timer = setTimeout(() => reject(new Error('dashboard timeout')), 5000); child.stdout.on('data', chunk => { if (String(chunk).includes('监听')) { clearTimeout(timer); resolve() } }); child.once('exit', code => reject(new Error(`dashboard exited ${code}`))) })
  const base = `http://127.0.0.1:${port}`
  await waitForHttpReady(base)
  assert.equal((await fetch(`${base}/api/v1/capabilities`)).status, 401)
  const login = await fetch(`${base}/api/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ token: adminToken }) })
  assert.equal(login.status, 200)
  const loginCookie = login.headers.get('set-cookie') || ''
  assert.match(loginCookie, /^tg_admin_session=/)
  assert.match(loginCookie, /HttpOnly/)
  assert.match(loginCookie, /SameSite=Strict/)
  assert.doesNotMatch(loginCookie, new RegExp(adminToken.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')))
  assert.doesNotMatch(loginCookie, /; Secure(?:;|$)/)
  const httpsLogin = await fetch(`${base}/api/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Forwarded-Proto': 'https' }, body: JSON.stringify({ token: adminToken }) })
  assert.equal(httpsLogin.status, 200)
  assert.match(httpsLogin.headers.get('set-cookie') || '', /; Secure(?:;|$)/)
  const cookie = login.headers.get('set-cookie')
  const authenticatedStatus = await (await fetch(`${base}/api/auth/status`, { headers: { Cookie: cookie } })).json()
  assert.equal(authenticatedStatus.authenticated, true)
  const health = await (await fetch(`${base}/api/health`)).json()
  assert.equal(health.ok, true)
  const csrfBlocked = await fetch(`${base}/api/config`, { method: 'PUT', headers: { Cookie: cookie, 'Content-Type': 'application/json' }, body: JSON.stringify({ version: 4, managed_groups: [{ id: -1001, name: '测试群' }] }) })
  assert.equal(csrfBlocked.status, 403)
  const sameOriginWrite = await fetch(`${base}/api/config`, { method: 'PUT', headers: { Cookie: cookie, Origin: base, 'Content-Type': 'application/json' }, body: JSON.stringify({ version: 4, managed_groups: [{ id: -1001, name: '测试群' }] }) })
  assert.equal(sameOriginWrite.status, 200)
  const headers = { Authorization: `Bearer ${adminToken}`, 'Content-Type': 'application/json' }
  // C8：规则文档规范化为 4 份当前有效文档（标题即契约）
  const expectedDocs = {
    MODERATION_RULES: '审核规则（当前有效版）',
    ARCHITECTURE: '系统架构（当前有效版）',
    MECE_TAXONOMY: '词库与监测体系（当前有效版）',
    OPEN_SOURCE_OPERATIONS: '群管控制台开源交付规范',
  }
  for (const [name, heading] of Object.entries(expectedDocs)) {
    const response = await fetch(`${base}/api/doc/${name}`, { headers })
    assert.equal(response.status, 200)
    const body = await response.json()
    assert.equal(typeof body.text, 'string')
    assert.match(body.text, new RegExp(heading))
  }
  const capabilities = await (await fetch(`${base}/api/v1/capabilities`, { headers })).json()
  assert.equal(capabilities.data.modules[0].id, 'captcha')
  const resources = await (await fetch(`${base}/api/v1/resources`, { headers })).json()
  assert.equal(resources.data.resources[0].id, 'group-state')
  const metrics = await (await fetch(`${base}/api/metrics`, { headers })).json()
  assert.ok(metrics.business)
  const models = await (await fetch(`${base}/api/models`, { headers })).json()
  assert.equal(models.data.channels[0].id, 'gateway')
  assert.ok(!JSON.stringify(models).includes('secret'))
  const modelList = await (await fetch(`${base}/api/model/list`, { headers })).json()
  assert.deepEqual(modelList.models, ['test'])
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
  const whitelistWrite = await fetch(`${base}/api/whitelist`, { method: 'PUT', headers, body: JSON.stringify({ add: [{ userId: 123456789, name: '值班管理员' }], note: '测试白名单' }) })
  assert.equal(whitelistWrite.status, 200)
  const whitelistCreate = calls.find(call => call.url === '/control/v1/change-sets' && call.body?.patch?.whitelist)
  assert.equal(whitelistCreate.body.scope, 'system')
  assert.equal(whitelistCreate.body.resource, 'whitelist')
  assert.equal(whitelistCreate.body.expectedVersion, 4)
  assert.equal(whitelistCreate.body.patch.whitelist.add[0].userId, 123456789)

  const controls = await (await fetch(`${base}/api/groups/controls-summary`, { headers })).json()
  assert.equal(controls.groups['-1001'].captcha, true)
  assert.equal(controls.groups['-1001'].systemMessageCleanup.ready, true)
  assert.deepEqual(controls.noBanGroups, [])
  assert.equal(controls.version, 7)

  const reconciliation = await (await fetch(`${base}/api/reconciliation/appeals/42?chatId=-1001&action=unban&fromUnix=1&to=2026-09-17&ignored=discard`, { headers })).json()
  assert.equal(reconciliation.data.checks[0].chatId, -1001)
  const reconciliationRead = calls.find(call => call.method === 'GET' && call.url === '/control/v1/reconciliation/appeals/42?chatId=-1001&action=unban&fromUnix=1&to=2026-09-17')
  assert.ok(reconciliationRead)
  const reconciliationApply = await fetch(`${base}/api/v1/reconciliation/appeals/42`, { method: 'POST', headers, body: JSON.stringify({ chatId: -1001, action: 'unban', confirm: true }) })
  assert.equal(reconciliationApply.status, 200)
  assert.equal((await reconciliationApply.json()).data.applied, true)
  const reconciliationWrite = calls.find(call => call.method === 'POST' && call.url === '/control/v1/reconciliation/appeals/42')
  assert.deepEqual(reconciliationWrite.body, { chatId: -1001, action: 'unban', confirm: true })

  const proxiedWrite = await fetch(`${base}/api/does-not-exist`, { method: 'POST', headers: { Cookie: httpsLogin.headers.get('set-cookie'), Origin: base.replace('http:', 'https:'), 'X-Forwarded-Proto': 'https', 'Content-Type': 'application/json' }, body: '{}' })
  assert.equal(proxiedWrite.status, 404)
  const logout = await fetch(`${base}/api/auth/logout`, { method: 'POST', headers: { Cookie: cookie, Origin: base } })
  assert.equal(logout.status, 200)
  assert.match(logout.headers.get('set-cookie') || '', /Max-Age=0/)
  assert.equal((await (await fetch(`${base}/api/auth/status`, { headers: { Cookie: cookie } })).json()).authenticated, false)
  for (let i = 0; i < 5; i++) await fetch(`${base}/api/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ token: 'wrong' }) })
  assert.equal((await fetch(`${base}/api/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ token: 'wrong' }) })).status, 429)
})

test('keeps the bot online and serves overview data from the current Control API contract', async t => {
  const control = http.createServer((req, res) => {
    res.setHeader('Content-Type', 'application/json')
    if (req.url === '/control/v1/health' && req.method === 'GET') {
      return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 11, data: { ok: true, service: 'tg-bot-go' }, warnings: [] }))
    }
    if (req.url === '/control/v1/system/profile' && req.method === 'GET') {
      return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 11, data: {
        settings: { version: 11, groups: {}, templates: {} },
        wordlists: { keyword_patterns: [{ pattern: '已有词' }], short_sensitive: [], fwd_probe_words: [], known_probe_words: [] },
        groupStates: { '-1001': true }, noBanGroups: [], modules: [], rules: [], whitelist: [],
      }, warnings: [] }))
    }
    if (req.url === '/control/v1/config' && req.method === 'GET') {
      return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 12, data: {
        version: 12, owner_id: 99, managed_groups: [{ id: -1001, name: 'Control API 群' }],
      }, warnings: [] }))
    }
    if (req.url === '/control/v1/models' && req.method === 'GET') {
      return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 13, data: {
        version: 13,
        channels: [{ id: 'native', name: 'Control API 模型', defaultModel: 'api-model', enabled: true }],
        models: [{ channelId: 'native', id: 'api-model', available: true }],
        routes: [], harnesses: [],
      }, warnings: [] }))
    }
    if (req.url === '/control/v1/runtime' && req.method === 'GET') {
      return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 11, data: { engine: { window: {} }, operations: {} }, warnings: [] }))
    }
    res.statusCode = 404
    res.end('404 page not found')
  })
  const controlPort = await listenRandom(control)
  t.after(() => control.close())

  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'tg-bff-legacy-'))
  fs.writeFileSync(path.join(dataDir, 'config.json'), JSON.stringify({ version: 2, owner_id: 99, managed_groups: [{ id: -1001, name: '兼容测试群' }] }))
  fs.writeFileSync(path.join(dataDir, 'model-registry.json'), JSON.stringify({ version: 3, channels: [{ id: 'legacy', name: '兼容网关', provider: 'openai-compatible', base_url: 'http://127.0.0.1:3000/v1', default: true, enabled: true, default_model: 'test-model', timeout_seconds: 30, max_tokens: 64, temperature: 0.1 }], catalog: [{ channelId: 'legacy', id: 'test-model', available: true }], routes: [{ id: 'moderation', primary: { channelId: 'legacy', modelId: 'missing-model' }, fallback: [] }], harnesses: [] }))
  const port = await freePort()
  const dashboardRoot = fs.existsSync(path.resolve('server/index.js')) ? path.resolve('.') : path.resolve('dashboard')
  const adminToken = 'legacy-admin-token'
  const child = spawn(process.execPath, ['server/index.js'], { cwd: dashboardRoot, env: { ...process.env, PORT: String(port), NODE_ENV: 'production', BOT_DATA_DIR: dataDir, BOT_CONTROL_URL: `http://127.0.0.1:${controlPort}/control/v1`, DASHBOARD_AUTH_TOKEN: adminToken, BOT_SERVICE_FILE: path.join(dataDir, 'missing.service') }, stdio: ['ignore', 'pipe', 'pipe'] })
  t.after(() => child.kill('SIGTERM'))
  await new Promise((resolve, reject) => { const timer = setTimeout(() => reject(new Error('dashboard timeout')), 5000); child.stdout.on('data', chunk => { if (String(chunk).includes('监听')) { clearTimeout(timer); resolve() } }); child.once('exit', code => reject(new Error(`dashboard exited ${code}`))) })

  await waitForHttpReady(`http://127.0.0.1:${port}`)
  assert.equal((await fetch(`http://127.0.0.1:${port}/api/health`)).status, 200)
  const login = await fetch(`http://127.0.0.1:${port}/api/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ token: adminToken }) })
  assert.equal(login.status, 200)
  const headers = { Cookie: login.headers.get('set-cookie') }
  const overview = await fetch(`http://127.0.0.1:${port}/api/overview`, { headers })
  assert.equal(overview.status, 200)
  const overviewBody = await overview.json()
  assert.equal(overviewBody.groupCount, 1)
  assert.equal(overviewBody.groups[0].name, 'Control API 群')
  const models = await fetch(`http://127.0.0.1:${port}/api/models`, { headers })
  assert.equal(models.status, 200)
  const modelsBody = await models.json()
  assert.equal(modelsBody.data.channels[0].defaultModel, 'api-model')
  assert.equal(modelsBody.data.models[0].available, true)
  assert.equal(modelsBody.data.models.some(item => item.id === 'test-model'), false)
})

// ── 回归测试：A-1 / A-2 / A-3(B-2) / B-1 / B-6 ──
// 这些用例对应 docs/REVIEW-CONSOLE.md 的上线阻断项与存量 A/B 级问题，历史实现
// 全部无覆盖（见报告 §7.1 缺口）。

const adminTokenFor = 'regression-admin-token'

async function startBff(t, { control, env = {} } = {}) {
  const controlServer = http.createServer(control)
  const controlPort = await listenRandom(controlServer)
  t.after(() => controlServer.close())

  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'tg-bff-regress-'))
  const port = await freePort()
  const dashboardRoot = fs.existsSync(path.resolve('server/index.js')) ? path.resolve('.') : path.resolve('dashboard')
  const child = spawn(process.execPath, ['server/index.js'], {
    cwd: dashboardRoot,
    env: {
      ...process.env, PORT: String(port), NODE_ENV: 'production', BOT_DATA_DIR: dataDir,
      BOT_CONTROL_URL: `http://127.0.0.1:${controlPort}/control/v1`,
      DASHBOARD_AUTH_TOKEN: adminTokenFor, BOT_SERVICE_FILE: path.join(dataDir, 'missing.service'), ...env,
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  })
  t.after(() => child.kill('SIGTERM'))
  await new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error('dashboard timeout')), 5000)
    child.stdout.on('data', chunk => { if (String(chunk).includes('监听')) { clearTimeout(timer); resolve() } })
    child.once('exit', code => reject(new Error(`dashboard exited ${code}`)))
  })
  const base = `http://127.0.0.1:${port}`
  await waitForHttpReady(base)
  const login = await fetch(`${base}/api/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ token: adminTokenFor }) })
  return {
    base,
    cookie: login.headers.get('set-cookie'),
    headers: { Authorization: `Bearer ${adminTokenFor}`, 'Content-Type': 'application/json' },
    tokenHeader: { Authorization: `Bearer ${adminTokenFor}` },
  }
}

test('A-1: an upstream 2xx with a non-JSON body is an error, never a healthy 200', async t => {
  let healthBody = '<html><body>captive portal</body></html>'
  const { base, headers } = await startBff(t, {
    control: (req, res) => {
      if (req.url === '/control/v1/health' || req.url === '/control/v1/capabilities') {
        res.statusCode = 200
        res.setHeader('Content-Type', 'text/html')
        return res.end(healthBody)
      }
      res.statusCode = 404
      res.end('404 page not found')
    },
  })

  const unhealthy = await fetch(`${base}/api/health`)
  const unhealthyText = await unhealthy.text()
  assert.equal(unhealthy.status, 502)
  assert.doesNotMatch(unhealthyText, /"ok":true/)
  assert.match(unhealthyText, /"ok":false/)
  assert.match(unhealthyText, /control_response_not_json/)

  const capabilities = await fetch(`${base}/api/v1/capabilities`, { headers })
  assert.equal(capabilities.status, 502)
  assert.equal((await capabilities.json()).code, 'control_response_not_json')

  // 上游恢复 JSON 后必须重新判定为健康（与 deploy-61.sh 的 grep '"ok":true' 一致）
  healthBody = JSON.stringify({ schemaVersion: 1, resourceVersion: 9, data: { ok: true, service: 'tg-bot-go' }, warnings: [] })
  const healthy = await fetch(`${base}/api/health`)
  assert.equal(healthy.status, 200)
  assert.match(await healthy.text(), /"ok":true/)

  // 契约漂移（缺 ok）也必须 503，而不是「不 false 就算在线」
  healthBody = JSON.stringify({ schemaVersion: 1, resourceVersion: 9, data: { service: 'tg-bot-go' }, warnings: [] })
  const missingOk = await fetch(`${base}/api/health`)
  assert.equal(missingOk.status, 503)
  assert.equal((await missingOk.json()).ok, false)
})

function installFakeSsh(dir) {
  const argvLog = path.join(dir, 'argv.log')
  const failFlag = path.join(dir, 'fail')
  const script = [
    '#!/bin/sh',
    `printf '%s\\n' "$*" >> '${argvLog}'`,
    `if [ -f '${failFlag}' ]; then`,
    '  echo "Command failed: journalctl -u tg-bot-go --no-pager -n -5" >&2',
    '  echo "journalctl: invalid option -- \'5\'" >&2',
    '  exit 1',
    'fi',
    'printf \'2026-10-17T10:00:00+0800 host tg-bot-go[1]: [运行统计] {"messages":3}\\n\'',
    'printf \'2026-10-17T10:00:01+0800 host tg-bot-go[1]: 普通日志 BOT_TOKEN=123456789:AAabcdefghijklmnopqrstuvwxyz012345\\n\'',
    '',
  ].join('\n')
  const file = path.join(dir, 'ssh')
  fs.writeFileSync(file, script)
  fs.chmodSync(file, 0o755)
  return { file, argvLog, failFlag }
}

test('A-3/B-2: /api/logs clamps lines, validates types and reports failures as a redacted 502', async t => {
  const fakeBin = fs.mkdtempSync(path.join(os.tmpdir(), 'tg-fake-ssh-'))
  const { argvLog, failFlag } = installFakeSsh(fakeBin)
  const readArgv = () => (fs.existsSync(argvLog) ? fs.readFileSync(argvLog, 'utf8').split('\n').filter(Boolean) : [])
  const { base, headers, tokenHeader } = await startBff(t, {
    control: (req, res) => { res.statusCode = 404; res.end('404 page not found') },
    env: { BOT_HOST: 'fake-61', PATH: `${fakeBin}:${process.env.PATH}` },
  })
  const requestLogs = async query => {
    const before = readArgv().length
    const response = await fetch(`${base}/api/logs?lines=${encodeURIComponent(query)}`, { headers: tokenHeader })
    const argv = readArgv()
    return { status: response.status, text: await response.text(), argv: argv.length > before ? argv[argv.length - 1] : '' }
  }

  // 负值：夹紧到下限 1，绝不把 `-n -5` 交给 journalctl
  const negative = await requestLogs('-5')
  assert.equal(negative.status, 200)
  assert.match(negative.argv, /-n 1(\s|$)/)
  assert.doesNotMatch(negative.argv, /-n -5/)
  // 超上限：夹紧到 2000
  const huge = await requestLogs('999999')
  assert.equal(huge.status, 200)
  assert.match(huge.argv, /-n 2000(\s|$)/)
  // 非整数类型：400，且不触发任何 journal 调用
  const invalid = await requestLogs('abc')
  assert.equal(invalid.status, 400)
  assert.equal(invalid.argv, '')
  assert.match(invalid.text, /lines 必须是 1-2000 之间的整数/)
  assert.equal((await fetch(`${base}/api/logs?lines=1&lines=2`, { headers: tokenHeader })).status, 400)
  // 正常返回仍走脱敏（BOT_TOKEN 命名密钥与 Telegram token 都会被替换，原值不出现）
  assert.match(negative.text, /BOT_TOKEN=\[REDACTED/)
  assert.doesNotMatch(negative.text, /123456789:AAabcdefghijklmnopqrstuvwxyz012345/)

  // 读取失败：502 + 固定摘要，不回显命令行/服务名细节
  fs.writeFileSync(failFlag, '1')
  const failed = await requestLogs('100')
  assert.equal(failed.status, 502)
  const failedBody = JSON.parse(failed.text)
  assert.deepEqual(failedBody.lines, [])
  assert.equal(failedBody.error, '无法读取机器人日志')
  assert.equal(failedBody.code, 'journal_read_failed')
  assert.doesNotMatch(failed.text, /journalctl|invalid option|Command failed|tg-bot-go/)
})

test('A-2: a failed publish is compensated and never silently creates a second ChangeSet', async t => {
  let rejectAvailable = false
  const calls = []
  const { base, headers } = await startBff(t, {
    control: (req, res, raw) => {
      const body = raw ? JSON.parse(raw) : null
      calls.push({ method: req.method, url: req.url, body })
      const send = (status, payload) => { res.statusCode = status; res.setHeader('Content-Type', 'application/json'); res.end(JSON.stringify(payload)) }
      if (req.url === '/control/v1/config' && req.method === 'GET') return send(200, { schemaVersion: 1, resourceVersion: 4, data: { version: 4, managed_groups: [{ id: -1001, name: '测试群' }], owner_id: 0 }, warnings: [] })
      if (req.url === '/control/v1/change-sets' && req.method === 'POST') return send(201, { schemaVersion: 1, resourceVersion: 5, data: { id: 'cs-777' }, warnings: [] })
      if (req.url === '/control/v1/change-sets/cs-777/publish' && req.method === 'POST') return send(500, { error: 'publish rejected by bot' })
      if (req.url === '/control/v1/change-sets/cs-777/reject' && req.method === 'POST') {
        return rejectAvailable ? send(200, { schemaVersion: 1, resourceVersion: 4, data: { id: 'cs-777', rejected: true }, warnings: [] }) : send(404, { error: 'not found' })
      }
      return send(404, { error: 'not found' })
    },
  })
  const count = url => calls.filter(call => call.url === url).length
  const putConfig = extra => fetch(`${base}/api/config`, {
    method: 'PUT', headers,
    body: JSON.stringify({ version: 4, managed_groups: [{ id: -1001, name: '测试群' }], ...extra }),
  })

  // 上游无 reject 能力：同一 draft 重试一次后放弃，暴露 change_create_pending
  const first = await putConfig()
  assert.equal(first.status, 500)
  const firstBody = await first.json()
  assert.equal(firstBody.code, 'change_create_pending')
  assert.equal(firstBody.changeSetId, 'cs-777')
  assert.equal(firstBody.draftRetained, true)
  assert.equal(firstBody.retriableWithSameDraft, true)
  assert.equal(count('/control/v1/change-sets'), 1)
  assert.equal(count('/control/v1/change-sets/cs-777/publish'), 2)
  assert.equal(count('/control/v1/change-sets/cs-777/reject'), 1)

  // 客户端带 change_set_id 重试：直接复用既有草稿，不再 create（禁止静默重造）
  const resume = await putConfig({ change_set_id: 'cs-777' })
  assert.equal(resume.status, 500)
  assert.equal((await resume.json()).changeSetId, 'cs-777')
  assert.equal(count('/control/v1/change-sets'), 1)
  assert.equal(count('/control/v1/change-sets/cs-777/publish'), 4)

  // 上游提供 reject：草稿被撤销，不留孤儿
  rejectAvailable = true
  const compensated = await putConfig()
  const compensatedBody = await compensated.json()
  assert.equal(compensatedBody.code, 'change_publish_failed_rejected')
  assert.equal(compensatedBody.draftRetained, false)
  assert.equal(count('/control/v1/change-sets'), 2)
  // 三次失败请求各补偿一次（前两次上游 404，第三次成功撤销）
  assert.equal(count('/control/v1/change-sets/cs-777/reject'), 3)
})

test('B-1: a missing wordlist body returns JSON 400 and uncaught errors never leak a stack', async t => {
  const { base, headers, tokenHeader } = await startBff(t, {
    control: (req, res) => { res.statusCode = 404; res.end('404 page not found') },
  })

  const noBody = await fetch(`${base}/api/wordlists`, { method: 'PUT', headers: tokenHeader })
  assert.equal(noBody.status, 400)
  assert.match(noBody.headers.get('content-type') || '', /application\/json/)
  const noBodyText = await noBody.text()
  assert.match(noBodyText, /词表载荷缺失或格式错误/)
  assert.doesNotMatch(noBodyText, /TypeError|at file:|\/Users\/|server\/index\.js/)

  const arrayBody = await fetch(`${base}/api/wordlists`, { method: 'PUT', headers, body: JSON.stringify([]) })
  assert.equal(arrayBody.status, 400)

  // 畸形 JSON 走全局错误中间件：JSON 400，不回显栈/绝对路径
  const malformed = await fetch(`${base}/api/wordlists`, { method: 'PUT', headers, body: '{not json' })
  assert.equal(malformed.status, 400)
  assert.match(malformed.headers.get('content-type') || '', /application\/json/)
  const malformedText = await malformed.text()
  assert.match(malformedText, /请求体不是合法 JSON/)
  assert.doesNotMatch(malformedText, /TypeError|SyntaxError|at file:|\/Users\/|server\/index\.js/)
})

test('B-6: /api/performance and /api/runtime share one upstream /runtime read', async t => {
  const calls = []
  const { base, headers } = await startBff(t, {
    control: (req, res) => {
      calls.push({ method: req.method, url: req.url })
      const send = (status, payload) => { res.statusCode = status; res.setHeader('Content-Type', 'application/json'); res.end(JSON.stringify(payload)) }
      if (req.url === '/control/v1/runtime' && req.method === 'GET') return send(200, { schemaVersion: 1, resourceVersion: 11, data: { engine: { window: { messages: 3 } }, operations: {} }, warnings: [] })
      if (req.url === '/control/v1/config' && req.method === 'GET') return send(200, { schemaVersion: 1, resourceVersion: 4, data: { version: 4, managed_groups: [], owner_id: 0 }, warnings: [] })
      if (req.url === '/control/v1/change-sets' && req.method === 'POST') return send(201, { schemaVersion: 1, resourceVersion: 5, data: { id: 'cs-1' }, warnings: [] })
      if (req.url === '/control/v1/change-sets/cs-1/publish' && req.method === 'POST') return send(200, { schemaVersion: 1, resourceVersion: 5, data: { config: {} }, warnings: [] })
      return send(404, { error: 'not found' })
    },
  })
  const runtimeCalls = () => calls.filter(call => call.url === '/control/v1/runtime').length

  assert.equal((await fetch(`${base}/api/performance`, { headers })).status, 200)
  assert.equal(runtimeCalls(), 1)
  assert.equal((await fetch(`${base}/api/runtime`, { headers })).status, 200)
  assert.equal(runtimeCalls(), 1)
  const parallel = await Promise.all([
    fetch(`${base}/api/performance`, { headers }),
    fetch(`${base}/api/runtime`, { headers }),
    fetch(`${base}/api/performance`, { headers }),
  ])
  assert.deepEqual(parallel.map(response => response.status), [200, 200, 200])
  assert.equal(runtimeCalls(), 1)

  // 写入成功后缓存必须失效，下一次读取打上游
  const write = await fetch(`${base}/api/config`, { method: 'PUT', headers, body: JSON.stringify({ version: 4, managed_groups: [] }) })
  assert.equal(write.status, 200)
  assert.equal((await fetch(`${base}/api/performance`, { headers })).status, 200)
  assert.equal(runtimeCalls(), 2)
})
