import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import {
  binaryCandidates,
  controlBuildInfo,
  invalidateBotVersion,
  manifestVersion,
  parseSelfDescription,
  probeBinaryVersion,
  probeTargetUsable,
  resetBotVersionNotes,
  resolveBotVersion,
} from '../server/bot-version.js'

// task-15 / C2：机器人版本实时解析（Control API → 二进制自述 → BOT_VERSION → manifest），
// TTL 缓存 + 并发去重 + 失败也缓存；子进程 env 白名单（绝不下传 BOT_TOKEN/API_KEY）。
// task-18 / C3：Control API 为首要来源（R116 起 /health 带 data.build）、降级可观测、
// 候选二进制路径、TTL 夹紧 [5s,1h]、64KB 截断与 stderr 用例。

const dashboardRoot = fs.existsSync(path.resolve('server/index.js')) ? path.resolve('.') : path.resolve('dashboard')
const tmp = prefix => fs.mkdtempSync(path.join(os.tmpdir(), prefix))
const freePort = () => new Promise(resolve => { const server = net.createServer(); server.listen(0, '127.0.0.1', () => { const port = server.address().port; server.close(() => resolve(port)) }) })
// mock 上游一律让内核分配端口（listen(0) 后读回实际端口）：避免 freePort() 的
// 「探测-关闭-再监听」TOCTOU 竞态在并行跑多个测试文件时撞端口/连到别的测试的 mock。
async function listenRandom(server) {
  await new Promise((resolve, reject) => { server.once('error', reject); server.listen(0, '127.0.0.1', resolve) })
  return server.address().port
}

// 每个用例都从干净缓存 + 干净 env 出发，避免跨用例污染（模块级缓存是刻意的设计）。
async function withEnv(vars, fn) {
  const saved = new Map()
  for (const [key, value] of Object.entries(vars)) { saved.set(key, process.env[key]); if (value === undefined) delete process.env[key]; else process.env[key] = value }
  invalidateBotVersion()
  resetBotVersionNotes()
  try { return await fn() } finally {
    for (const [key, value] of saved) { if (value === undefined) delete process.env[key]; else process.env[key] = value }
    invalidateBotVersion()
  }
}

// 生成一个可控的 stub 二进制：可计数、可 dump env、可 sleep、可输出任意文本、可失败退出。
function makeStubBinary(dir, { version = 'R115', revision = 'a'.repeat(40), counterFile = '', envDumpFile = '', exitCode = 0, sleepSeconds = 0, rawOutput = null, executable = true, name = 'tg-bot' } = {}) {
  const file = path.join(dir, name)
  const lines = ['#!/bin/sh']
  if (counterFile) lines.push(`echo x >> '${counterFile}'`)
  if (envDumpFile) lines.push(`env | sort > '${envDumpFile}'`)
  if (sleepSeconds) lines.push(`sleep ${sleepSeconds}`)
  if (rawOutput !== null) lines.push(`printf '%s' '${String(rawOutput).replace(/'/g, "'\\''")}'`)
  else {
    lines.push(`printf 'tg-go-bot %s\\n' '${version}'`)
    lines.push(`printf 'version:    %s\\n' '${version}'`)
    if (revision) lines.push(`printf 'revision:   %s\\n' '${revision}'`)
    lines.push(`printf 'sha256:      deadbeef\\n'`)
  }
  if (exitCode) lines.push(`exit ${exitCode}`)
  fs.writeFileSync(file, `${lines.join('\n')}\n`)
  fs.chmodSync(file, executable ? 0o755 : 0o644)
  return file
}

const countLines = file => (fs.existsSync(file) ? fs.readFileSync(file, 'utf8').split('\n').filter(Boolean).length : 0)

test('解析 --version 自述块：正常 / 多余空行 / 缺失 revision / 非法输出', () => {
  const revision = '552fd6b1234567890abcdef1234567890abcdef12'
  assert.deepEqual(parseSelfDescription(`tg-go-bot R115\nversion:    R115\nrevision:   ${revision}\nsha256:      deadbeef\n`), { version: 'R115', revision })
  assert.deepEqual(parseSelfDescription(`\n\nversion: R115\n\n\nrevision: ${revision}\n\n`), { version: 'R115', revision })
  assert.deepEqual(parseSelfDescription('version: R115\n'), { version: 'R115', revision: '' })
  assert.deepEqual(parseSelfDescription(`revision: ${revision}\n`), { version: '', revision })
  assert.equal(parseSelfDescription('no version here\n'), null)
  assert.equal(parseSelfDescription(''), null)
  // 超长/含控制字符的输出一律丢弃（不把任意输出透传到响应）
  assert.equal(parseSelfDescription(`version: ${'x'.repeat(200)}\n`), null)
  assert.equal(parseSelfDescription('version: R1\u000715\n'), null)
})

test('探测前置校验：不存在 / 目录 / 非普通文件 / 无执行位 都不探测', () => {
  const dir = tmp('tg-botver-target-')
  const exec = makeStubBinary(dir, { name: 'exec-bot' })
  const noExec = makeStubBinary(dir, { name: 'noexec-bot', executable: false })
  fs.mkdirSync(path.join(dir, 'adir'))
  assert.equal(probeTargetUsable(exec), true)
  assert.equal(probeTargetUsable(noExec), false)
  assert.equal(probeTargetUsable(path.join(dir, 'adir')), false)
  assert.equal(probeTargetUsable(path.join(dir, 'missing-bot')), false)
  assert.equal(probeTargetUsable(''), false)
})

test('TTL 内不重复探测；超 TTL 重新探测（BOT_VERSION_TTL_MS 可覆盖）', async () => {
  const dir = tmp('tg-botver-ttl-')
  const counter = path.join(dir, 'count')
  const bin = makeStubBinary(dir, { counterFile: counter })

  await withEnv({ BOT_BIN: bin, BOT_DATA_DIR: undefined, BOT_VERSION: undefined, BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const first = await resolveBotVersion()
    const second = await resolveBotVersion()
    assert.equal(first.version, 'R115')
    assert.equal(first.source, 'binary')
    assert.equal(countLines(counter), 1, 'TTL 内第二次调用不应再探测')
    assert.equal(second.version, 'R115')
  })

  await withEnv({ BOT_BIN: bin, BOT_DATA_DIR: undefined, BOT_VERSION: undefined, BOT_VERSION_TTL_MS: '0', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    await resolveBotVersion()
    await resolveBotVersion()
    assert.equal(countLines(counter), 3, 'TTL=0 时每次调用都重新探测（累计第 3 次）')
  })
})

test('并发调用合并为一次探测（in-flight 去重）', async () => {
  const dir = tmp('tg-botver-conc-')
  const counter = path.join(dir, 'count')
  const bin = makeStubBinary(dir, { counterFile: counter, sleepSeconds: 0.2 })
  await withEnv({ BOT_BIN: bin, BOT_DATA_DIR: undefined, BOT_VERSION: undefined, BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const results = await Promise.all([resolveBotVersion(), resolveBotVersion(), resolveBotVersion()])
    assert.equal(countLines(counter), 1, '三个并发调用只应 spawn 一次')
    assert.deepEqual(results.map(r => r.version), ['R115', 'R115', 'R115'])
    // 时间戳用容差比较（负载下毫秒级漂移不应导致偶发红灯）
    const stamped = results.map(r => Date.parse(r.checkedAt))
    assert.ok(stamped.every(value => Number.isFinite(value)), 'checkedAt 应为可解析的 ISO 时间')
    assert.ok(Math.max(...stamped) - Math.min(...stamped) <= 50, '并发去重结果的时间戳应一致（≤50ms 容差）')
  })
})

test('探测失败按优先级回退：env → manifest → unknown，且 source 正确', async () => {
  const dir = tmp('tg-botver-fallback-')
  const manifestFile = path.join(dir, 'release-manifest.json')
  fs.writeFileSync(manifestFile, `${JSON.stringify({ botVersion: 'R113', botCommit: 'c'.repeat(40) })}\n`)
  const deadBin = path.join(dir, 'missing-bot')

  // ① 二进制不可用 + 有 env → env
  await withEnv({ BOT_BIN: deadBin, BOT_DATA_DIR: undefined, BOT_VERSION: 'R114', BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const result = await resolveBotVersion({ manifestFile })
    assert.equal(result.source, 'env')
    assert.equal(result.version, 'R114')
  })

  // ② 二进制不可用 + 无 env → manifest
  await withEnv({ BOT_BIN: deadBin, BOT_DATA_DIR: undefined, BOT_VERSION: undefined, BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const result = await resolveBotVersion({ manifestFile })
    assert.equal(result.source, 'manifest')
    assert.equal(result.version, 'R113')
    assert.equal(result.revision, 'c'.repeat(40))
  })

  // ③ 全都不可用 → unknown（且不抛）
  await withEnv({ BOT_BIN: deadBin, BOT_DATA_DIR: undefined, BOT_VERSION: undefined, BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const result = await resolveBotVersion({ manifestFile: path.join(dir, 'nope.json') })
    assert.equal(result.source, 'unknown')
    assert.equal(result.version, 'unknown')
    assert.equal(result.revision, '')
  })

  // ④ 二进制存在但自述失败（exit 1）→ 同样回退，且不把 stderr 带出来
  const failing = makeStubBinary(dir, { exitCode: 1, rawOutput: '', name: 'failing-bot' })
  await withEnv({ BOT_BIN: failing, BOT_DATA_DIR: undefined, BOT_VERSION: 'R114', BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const result = await resolveBotVersion({ manifestFile })
    assert.equal(result.source, 'env')
    assert.equal(result.version, 'R114')
    assert.equal(result.revision, '')
  })

  // ⑤ 自述只有 revision（缺 version）→ 回退 version 但保留 revision
  const revOnly = makeStubBinary(dir, { rawOutput: `revision: ${'d'.repeat(40)}\n`, name: 'revonly-bot' })
  await withEnv({ BOT_BIN: revOnly, BOT_DATA_DIR: undefined, BOT_VERSION: 'R114', BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const result = await resolveBotVersion({ manifestFile })
    assert.equal(result.source, 'env')
    assert.equal(result.version, 'R114')
    assert.equal(result.revision, 'd'.repeat(40))
  })

  // ⑥ BOT_VERSION_PROBE=0 时完全关闭探测（即使二进制可用也不 spawn，直接走 env）
  const working = makeStubBinary(dir, { version: 'R120', counterFile: path.join(dir, 'probe-count'), name: 'working-bot' })
  await withEnv({ BOT_BIN: working, BOT_DATA_DIR: undefined, BOT_VERSION: 'R114', BOT_VERSION_TTL_MS: '60000', BOT_VERSION_PROBE: '0', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const result = await resolveBotVersion({ manifestFile })
    assert.equal(result.source, 'env')
    assert.equal(result.version, 'R114')
    assert.equal(countLines(path.join(dir, 'probe-count')), 0, 'PROBE=0 时不应探测二进制')
  })
})

test('不存在 / 不可执行的二进制不会被 spawn（marker 不出现）', async () => {
  const dir = tmp('tg-botver-nospawn-')
  const marker = path.join(dir, 'spawned.marker')
  const script = path.join(dir, 'noexec-bot')
  fs.writeFileSync(script, `#!/bin/sh\ntouch '${marker}'\necho "version: R115"\n`)
  fs.chmodSync(script, 0o644)

  await withEnv({ BOT_BIN: script, BOT_DATA_DIR: undefined, BOT_VERSION: 'R114', BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const result = await resolveBotVersion()
    assert.equal(result.source, 'env')
    assert.equal(fs.existsSync(marker), false, '不可执行的二进制绝不能被执行')
  })

  await withEnv({ BOT_BIN: path.join(dir, 'does-not-exist'), BOT_DATA_DIR: undefined, BOT_VERSION: 'R114', BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const result = await resolveBotVersion()
    assert.equal(result.source, 'env')
    assert.equal(fs.existsSync(marker), false)
  })

  // BOT_DATA_DIR 回退路径同样遵守「存在 + 普通文件 + 可执行」
  await withEnv({ BOT_BIN: undefined, BOT_DATA_DIR: dir, BOT_VERSION: 'R114', BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const result = await resolveBotVersion()
    assert.equal(result.source, 'env')
    assert.equal(fs.existsSync(marker), false)
  })
})

test('子进程 env 白名单：不下传 BOT_TOKEN / API_KEY / 控制台令牌', async () => {
  const dir = tmp('tg-botver-env-')
  const dump = path.join(dir, 'env.dump')
  const bin = makeStubBinary(dir, { envDumpFile: dump })
  await withEnv({
    BOT_BIN: bin, BOT_DATA_DIR: undefined, BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1',
    BOT_TOKEN: '123456789:AAsecretsecretsecretsecretsecret', API_KEY: 'sk-secretsecretsecret', OPENAI_API_KEY: 'sk-othersecret',
    DASHBOARD_AUTH_TOKEN: 'admin-token-value', CONTROL_API_TOKEN: 'control-token-value',
  }, async () => {
    const result = await resolveBotVersion()
    assert.equal(result.version, 'R115')
    const dumped = fs.readFileSync(dump, 'utf8')
    for (const name of ['BOT_TOKEN', 'API_KEY', 'OPENAI_API_KEY', 'DASHBOARD_AUTH_TOKEN', 'CONTROL_API_TOKEN']) {
      assert.doesNotMatch(dumped, new RegExp(`^${name}=`, 'm'), `子进程 env 不应包含 ${name}`)
    }
    assert.doesNotMatch(dumped, /AAsecretsecret|sk-secretsecret|admin-token-value|control-token-value/)
    // 白名单本身生效：PATH/HOME 保留，CONFIG_PATH 指向探测用的不存在的文件
    assert.match(dumped, /^PATH=/m)
    assert.match(dumped, /^HOME=/m)
    assert.match(dumped, /^CONFIG_PATH=\/nonexistent\/tg-bot-admin-probe\.json$/m)
  })
})

test('Control API 预留探测点：现在无 build 字段则回退二进制；一旦暴露即自动启用', async () => {
  const dir = tmp('tg-botver-control-')
  const bin = makeStubBinary(dir)
  const base = { BOT_BIN: bin, BOT_DATA_DIR: undefined, BOT_VERSION: undefined, BOT_VERSION_TTL_MS: '60000' }

  // ① /health 无 build 字段 → 回退二进制（当前生产形态）
  const plain = http.createServer((req, res) => { res.setHeader('Content-Type', 'application/json'); res.end(JSON.stringify({ schemaVersion: 1, data: { ok: true } })) })
  const plainPort = await listenRandom(plain)
  try {
    await withEnv({ ...base, BOT_CONTROL_URL: `http://127.0.0.1:${plainPort}/control/v1` }, async () => {
      const result = await resolveBotVersion()
      assert.equal(result.source, 'binary')
      assert.equal(result.version, 'R115')
    })
  } finally { plain.close() }

  // ② /health 暴露 data.build → 自动启用 control-api（无需再改控制台）
  const rich = http.createServer((req, res) => {
    res.setHeader('Content-Type', 'application/json')
    res.end(JSON.stringify({ schemaVersion: 1, data: { ok: true, build: { version: 'R116', revision: 'e'.repeat(40) } } }))
  })
  const richPort = await listenRandom(rich)
  try {
    await withEnv({ ...base, BOT_CONTROL_URL: `http://127.0.0.1:${richPort}/control/v1` }, async () => {
      const result = await resolveBotVersion()
      assert.equal(result.source, 'control-api')
      assert.equal(result.version, 'R116')
      assert.equal(result.revision, 'e'.repeat(40))
    })
  } finally { rich.close() }

  // ③ 调用方已取到的 Control 响应里有 build 时也识别（/api/overview 的免费路径）
  assert.deepEqual(controlBuildInfo({ data: { buildInfo: { version: 'R117', revision: 'f'.repeat(40) } } }), { version: 'R117', revision: 'f'.repeat(40) })
  assert.deepEqual(controlBuildInfo({ data: { botVersion: 'R118', botRevision: 'g'.repeat(40) } }), { version: 'R118', revision: 'g'.repeat(40) })
  // 刻意不接受裸 version/revision（业务响应里另有含义）
  assert.equal(controlBuildInfo({ data: { version: 7, revision: 3 } }), null)
  assert.equal(controlBuildInfo({ data: { ok: true } }), null)

  // manifestVersion 只认 botVersion（manifest 属于降级来源）
  // 注意：只调用一次并逐字段断言——原写法调用两次再比 checkedAt，跨毫秒边界会偶发失败。
  const manifestFile = path.join(dir, 'release-manifest.json')
  fs.writeFileSync(manifestFile, `${JSON.stringify({ botVersion: 'R113', botCommit: 'h'.repeat(40) })}\n`)
  const manifestEntry = manifestVersion(manifestFile)
  assert.deepEqual(
    { version: manifestEntry.version, revision: manifestEntry.revision, source: manifestEntry.source, degraded: manifestEntry.degraded },
    { version: 'R113', revision: 'h'.repeat(40), source: 'manifest', degraded: true },
  )
  assert.ok(Number.isFinite(Date.parse(manifestEntry.checkedAt)), 'checkedAt 应为可解析的 ISO 时间')
})

// BFF 是外部进程，只能先挑端口再启动；并行跑测试文件时可能撞端口（EADDRINUSE 会立刻退出），
// 因此失败后换端口重试（最多 3 次），避免偶发红灯。
async function spawnBffOnce(port, env) {
  const child = spawn(process.execPath, ['server/index.js'], {
    cwd: dashboardRoot,
    env: {
      ...process.env, PORT: String(port), NODE_ENV: 'production', DASHBOARD_AUTH_TOKEN: 'bot-version-token',
      BOT_DATA_DIR: tmp('tg-botver-data-'), BOT_SERVICE_FILE: '/nonexistent/tg-bot-admin.service',
      BOT_VERSION_PROBE: '1', BOT_VERSION_TTL_MS: '60000', ...env,
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  })
  try {
    await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error('dashboard timeout')), 5000)
      child.stdout.on('data', chunk => { if (String(chunk).includes('监听')) { clearTimeout(timer); resolve() } })
      child.once('exit', code => reject(new Error(`dashboard exited ${code}`)))
    })
    return child
  } catch (error) {
    try { child.kill('SIGTERM') } catch {}
    throw error
  }
}

async function startBff(t, env) {
  let lastError
  for (let attempt = 0; attempt < 3; attempt++) {
    const port = await freePort()
    try {
      const child = await spawnBffOnce(port, env)
      t.after(() => child.kill('SIGTERM'))
      const base = `http://127.0.0.1:${port}`
      const deadline = Date.now() + 3000
      while (Date.now() < deadline) {
        try {
          const res = await fetch(`${base}/api/auth/status`)
          await res.body?.cancel()
          break
        } catch {
          await new Promise(r => setTimeout(r, 40))
        }
      }
      return { base, headers: { Authorization: 'Bearer bot-version-token' } }
    } catch (error) { lastError = error }
  }
  throw lastError
}

test('/api/release 与 /api/overview 的 botVersion 一致，且 release 暴露 botRevision/botVersionSource', async t => {
  const dir = tmp('tg-botver-bff-')
  const bin = makeStubBinary(dir, { version: 'R115', revision: '552fd6b1234567890abcdef1234567890abcdef12' })
  const controlPort = await freePort()
  let healthPayload = { schemaVersion: 1, resourceVersion: 9, data: { ok: true }, warnings: [] }
  const control = http.createServer((req, res) => {
    res.setHeader('Content-Type', 'application/json')
    if (req.url === '/control/v1/health') return res.end(JSON.stringify(healthPayload))
    if (req.url === '/control/v1/system/profile') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 9, data: { settings: { version: 9, templates: {} }, wordlists: {}, groupStates: {} }, warnings: [] }))
    if (req.url === '/control/v1/config') return res.end(JSON.stringify({ schemaVersion: 1, resourceVersion: 9, data: { managed_groups: [], owner_id: 0 }, warnings: [] }))
    res.statusCode = 404
    res.end(JSON.stringify({ error: 'not found' }))
  })
  await new Promise(resolve => control.listen(controlPort, '127.0.0.1', resolve))
  t.after(() => control.close())

  // ① 上游无 build 信息：实时来源 = 二进制自述（drop-in 的 R999 必须输给二进制）
  const { base, headers } = await startBff(t, { BOT_BIN: bin, BOT_VERSION: 'R999', BOT_CONTROL_URL: `http://127.0.0.1:${controlPort}/control/v1` })
  const release = await (await fetch(`${base}/api/release`, { headers })).json()
  const overview = await (await fetch(`${base}/api/overview`, { headers })).json()
  assert.equal(release.botVersion, 'R115')
  assert.equal(release.botRevision, '552fd6b1234567890abcdef1234567890abcdef12')
  assert.equal(release.botVersionSource, 'binary')
  assert.equal(overview.botVersion, release.botVersion, '/api/release 与 /api/overview 必须一致')
  assert.equal(release.dashboardVersion, fs.readFileSync(path.join(dashboardRoot, 'VERSION'), 'utf8').trim())
  // 非降级来源：不得出现 botVersionDegraded；且内部命中路径/字段不得泄露到响应
  assert.equal('botVersionDegraded' in release, false)
  assert.doesNotMatch(JSON.stringify(release), /\/tmp\/|binaryPath|botVersionSourceDetail/)
  assert.doesNotMatch(JSON.stringify(overview), /\/tmp\/|binaryPath|botVersionSourceDetail/)

  // ② 上游暴露 build → 两个接口都自动切到 control-api（同一进程内 TTL 缓存共享）
  healthPayload = { schemaVersion: 1, resourceVersion: 9, data: { ok: true, build: { version: 'R116', revision: 'e'.repeat(40) } }, warnings: [] }
  const second = await startBff(t, { BOT_BIN: bin, BOT_VERSION: 'R999', BOT_CONTROL_URL: `http://127.0.0.1:${controlPort}/control/v1` })
  const release2 = await (await fetch(`${second.base}/api/release`, { headers: second.headers })).json()
  const overview2 = await (await fetch(`${second.base}/api/overview`, { headers: second.headers })).json()
  assert.equal(release2.botVersionSource, 'control-api')
  assert.equal(release2.botVersion, 'R116')
  assert.equal(release2.botRevision, 'e'.repeat(40))
  assert.equal(overview2.botVersion, release2.botVersion)

  // ③ C3 降级：无 Control build、二进制不可用、只有 drop-in → botVersionDegraded: true
  healthPayload = { schemaVersion: 1, resourceVersion: 9, data: { ok: true }, warnings: [] }
  const third = await startBff(t, { BOT_BIN: path.join(dir, 'missing-bot'), BOT_VERSION: 'R114', BOT_CONTROL_URL: `http://127.0.0.1:${controlPort}/control/v1` })
  const release3 = await (await fetch(`${third.base}/api/release`, { headers: third.headers })).json()
  assert.equal(release3.botVersionSource, 'env')
  assert.equal(release3.botVersion, 'R114')
  assert.equal(release3.botVersionDegraded, true)
})

// ── C3（task-18）：残余风险清零相关用例 ──

function captureConsole() {
  const warns = []
  const logs = []
  const originalWarn = console.warn
  const originalLog = console.log
  console.warn = (...args) => warns.push(args.join(' '))
  console.log = (...args) => logs.push(args.join(' '))
  return { warns, logs, restore() { console.warn = originalWarn; console.log = originalLog } }
}

async function startControlMock(t, payloadOf) {
  const server = http.createServer((req, res) => {
    res.setHeader('Content-Type', 'application/json')
    res.end(JSON.stringify(payloadOf(req)))
  })
  const port = await listenRandom(server)
  t.after(() => server.close())
  return `http://127.0.0.1:${port}/control/v1`
}

test('C3：Control API（R116 /health 的 data.build）优先，且完全不 spawn 二进制', async t => {
  const dir = tmp('tg-c3-control-')
  const counter = path.join(dir, 'count')
  const bin = makeStubBinary(dir, { counterFile: counter })
  const controlUrl = await startControlMock(t, () => ({ schemaVersion: 1, resourceVersion: 9, data: { ok: true, build: { version: 'R116', revision: '552fd6b'.padEnd(40, '0'), sha256: 'deadbeef', goVersion: 'go1.24.13', modified: false, module: 'tg-go-bot' } }, warnings: [] }))
  await withEnv({ BOT_BIN: bin, BOT_DATA_DIR: undefined, BOT_VERSION: 'R999', BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: controlUrl }, async () => {
    const result = await resolveBotVersion()
    assert.equal(result.source, 'control-api')
    assert.equal(result.version, 'R116')
    assert.equal(result.degraded, false)
    assert.equal(countLines(counter), 0, 'control-api 命中时不应 spawn 二进制')
  })
})

test('C3：二进制无执行权限 + Control API 可用 → 仍得 control-api（不再依赖执行权限）', async t => {
  const dir = tmp('tg-c3-noexec-')
  const script = makeStubBinary(dir, { executable: false, name: 'tg-bot' })
  const controlUrl = await startControlMock(t, () => ({ schemaVersion: 1, resourceVersion: 9, data: { ok: true, build: { version: 'R116', revision: 'a'.repeat(40) } }, warnings: [] }))
  await withEnv({ BOT_BIN: script, BOT_DATA_DIR: dir, BOT_VERSION: undefined, BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: controlUrl }, async () => {
    const result = await resolveBotVersion()
    assert.equal(result.source, 'control-api')
    assert.equal(result.version, 'R116')
    assert.equal(result.degraded, false)
  })
})

test('C3：候选路径——BOT_BIN 缺失时按 tg-bot → tg-bot*（mtime 新→旧）→ 历史路径', async () => {
  const dir = tmp('tg-c3-candidates-')
  const oldBin = makeStubBinary(dir, { version: 'R115', name: 'tg-bot-R115' })
  const newBin = makeStubBinary(dir, { version: 'R116', name: 'tg-bot-R116' })
  const past = new Date(Date.now() - 60000)
  fs.utimesSync(oldBin, past, past)   // 保证 tg-bot-R116 更新

  // tg-bot* 改名场景：目录里没有 `tg-bot`，仍能命中最新那个
  await withEnv({ BOT_BIN: undefined, BOT_DATA_DIR: dir, BOT_VERSION: undefined, BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const capture = captureConsole()
    try {
      const result = await resolveBotVersion()
      assert.equal(result.source, 'binary')
      assert.equal(result.version, 'R116', '候选应按 mtime 新→旧，命中 tg-bot-R116')
      // 命中路径供日志/内部使用；HTTP 响应层的「不泄露路径」由 BFF 集成用例断言
      assert.ok(capture.logs.some(line => line.includes(newBin)), '命中路径应出现在服务端日志')
      assert.equal(result.binaryPath, newBin)
    } finally { capture.restore() }
  })

  // 候选顺序（纯函数）：显式 BOT_BIN → ${dataDir}/tg-bot → tg-bot* → 历史默认
  await withEnv({ BOT_BIN: '/tmp/explicit-bot', BOT_DATA_DIR: dir, BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const candidates = binaryCandidates({ legacyPath: '/opt/tg-unban-bot/tg-bot' })
    assert.equal(candidates[0], '/tmp/explicit-bot')
    assert.equal(candidates[1], path.join(dir, 'tg-bot'))
    assert.ok(candidates.includes(newBin) && candidates.includes(oldBin))
    assert.ok(candidates.indexOf(newBin) < candidates.indexOf(oldBin), '同目录候选按 mtime 新→旧')
    assert.equal(candidates.at(-1), '/opt/tg-unban-bot/tg-bot')
  })
})

test('C3：TTL 夹紧 [5000, 3600000]，0 = 每次探测（显式语义）', async () => {
  const dir = tmp('tg-c3-ttl-')
  const counter = path.join(dir, 'count')
  const bin = makeStubBinary(dir, { counterFile: counter })
  const base = { BOT_BIN: bin, BOT_DATA_DIR: undefined, BOT_VERSION: undefined, BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }

  // 下界：1ms 被夹到 5000ms → 连续两次调用只探测一次
  await withEnv({ ...base, BOT_VERSION_TTL_MS: '1' }, async () => {
    await resolveBotVersion()
    await resolveBotVersion()
    assert.equal(countLines(counter), 1, 'TTL=1 应夹紧到 5000ms（第二次命中缓存）')
  })
  // 上界：10^7 被夹到 3600000 → 同样只探测一次
  await withEnv({ ...base, BOT_VERSION_TTL_MS: '10000000' }, async () => {
    await resolveBotVersion()
    await resolveBotVersion()
    assert.equal(countLines(counter), 2, 'TTL=10^7 应夹紧到 3600000ms（第二次命中缓存）')
  })
  // 0 = 每次探测（不夹紧）
  await withEnv({ ...base, BOT_VERSION_TTL_MS: '0' }, async () => {
    await resolveBotVersion()
    await resolveBotVersion()
    assert.equal(countLines(counter), 4, 'TTL=0 是显式的每次探测')
  })
  // 非法值 → 回落默认并告警
  await withEnv({ ...base, BOT_VERSION_TTL_MS: 'abc' }, async () => {
    const capture = captureConsole()
    try {
      await resolveBotVersion()
      await resolveBotVersion()
      assert.equal(capture.warns.filter(line => line.includes('BOT_VERSION_TTL_MS')).length, 1, '非法 TTL 只告警一次')
    } finally { capture.restore() }
  })
})

test('C3：降级来源标记 botVersionDegraded + 限频 WARN 只出现一次', async () => {
  const dir = tmp('tg-c3-degraded-')
  await withEnv({ BOT_BIN: path.join(dir, 'missing'), BOT_DATA_DIR: undefined, BOT_VERSION: 'R114', BOT_VERSION_TTL_MS: '0', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const capture = captureConsole()
    try {
      const results = [await resolveBotVersion(), await resolveBotVersion(), await resolveBotVersion()]
      assert.deepEqual(results.map(r => r.source), ['env', 'env', 'env'])
      assert.deepEqual(results.map(r => r.degraded), [true, true, true])
      const degradedWarns = capture.warns.filter(line => line.includes('降级为 env'))
      assert.equal(degradedWarns.length, 1, '限频 WARN 只应出现一次')
      assert.doesNotMatch(degradedWarns[0], /\/opt\/|\/tmp\/|R114/, '降级 WARN 不得含路径或环境变量值')
    } finally { capture.restore() }
  })
})

test('C3：stdout >64KB 截断（不 OOM/不抛，仍能解析首部自述）', async () => {
  const dir = tmp('tg-c3-bigout-')
  const bin = makeStubBinary(dir, { rawOutput: `version:    R115\nrevision:   ${'a'.repeat(40)}\n${'x'.repeat(200 * 1024)}\n`, name: 'bigout-bot' })
  await withEnv({ BOT_BIN: bin, BOT_DATA_DIR: undefined, BOT_VERSION: undefined, BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const started = Date.now()
    const result = await resolveBotVersion()
    assert.ok(Date.now() - started < 5000, '超量输出应立即截断而不是等超时')
    assert.equal(result.source, 'binary')
    assert.equal(result.version, 'R115')
    assert.equal(result.revision, 'a'.repeat(40))
    assert.ok(JSON.stringify(result).length < 500, '结果里不得残留超长原文')
  })
})

test('C3：大量 stderr 不进结果/日志，且探测仍成功', async () => {
  const dir = tmp('tg-c3-stderr-')
  const script = path.join(dir, 'stderr-bot')
  fs.writeFileSync(script, `#!/bin/sh\nfor i in $(seq 1 2000); do echo "SECRET-STDERR-LINE $i" >&2; done\necho "version:    R115"\necho "revision:   ${'b'.repeat(40)}"\n`)
  fs.chmodSync(script, 0o755)
  await withEnv({ BOT_BIN: script, BOT_DATA_DIR: undefined, BOT_VERSION: undefined, BOT_VERSION_TTL_MS: '60000', BOT_CONTROL_URL: 'http://127.0.0.1:1/control/v1' }, async () => {
    const capture = captureConsole()
    try {
      const result = await resolveBotVersion()
      assert.equal(result.source, 'binary')
      assert.equal(result.version, 'R115')
      assert.doesNotMatch(JSON.stringify(result), /SECRET-STDERR-LINE/)
      assert.equal([...capture.warns, ...capture.logs].some(line => line.includes('SECRET-STDERR-LINE')), false, 'stderr 原文不得进入日志')
    } finally { capture.restore() }
  })
})

test('C3：二进制不退出 → 探测超时返回 null 并杀进程（用小超时验证同一路径）', async () => {
  const dir = tmp('tg-c3-timeout-')
  const bin = makeStubBinary(dir, { sleepSeconds: 30, name: 'hang-bot' })
  const started = Date.now()
  const result = await probeBinaryVersion({ bin, timeoutMs: 300 })
  const elapsed = Date.now() - started
  assert.equal(result, null)
  // 超时 300ms；给到 5s 上限只是为了容忍极端负载（仍远小于 stub 的 30s sleep，能证明是「超时返回」而非「等它自己结束」）
  assert.ok(elapsed < 5000, `应在超时后尽快返回（实际 ${elapsed}ms）`)
})
