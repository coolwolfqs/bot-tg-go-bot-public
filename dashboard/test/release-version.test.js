import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import { spawn, spawnSync } from 'node:child_process'
import fs from 'node:fs'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'

// SPEC-PRODUCT-SEMANTICS-R114 §4：控制台独立版本号（dashboard/VERSION = C<数字>）。
// 覆盖：dashboard/VERSION 优先、缺省回退仓库根 VERSION、格式校验、manifest 字段、
// 以及 /api/release 同时返回独立 dashboardVersion 与 botVersion。

const dashboardRoot = fs.existsSync(path.resolve('server/index.js')) ? path.resolve('.') : path.resolve('dashboard')
const read = file => fs.readFileSync(path.join(dashboardRoot, file), 'utf8')
const tmp = prefix => fs.mkdtempSync(path.join(os.tmpdir(), prefix))
const freePort = () => new Promise(resolve => { const server = net.createServer(); server.listen(0, '127.0.0.1', () => { const port = server.address().port; server.close(() => resolve(port)) }) })
const extractFunction = (script, name) => {
  const match = script.match(new RegExp(`^${name}\\(\\) \\{[\\s\\S]*?^\\}`, 'm'))
  assert.ok(match, `deploy-61.sh 中未找到 ${name}()`)
  return match[0]
}

test('dashboard/VERSION 是控制台自有序列 C<数字>，且是服务端第一顺位版本来源', () => {
  const version = fs.readFileSync(path.join(dashboardRoot, 'VERSION'), 'utf8').trim()
  assert.match(version, /^C[0-9]{1,6}$/)
  // 不写死具体编号（C1→C2→… 会随发布递增），只校验序列下限与格式。
  assert.ok(Number(version.slice(1)) >= 1)

  const server = read('server/index.js')
  // 第一顺位 ../VERSION（部署 stage 根 = dashboard/VERSION），第二顺位 ../../VERSION（旧布局）
  assert.match(server, /path\.join\(__dirname, '\.\.', 'VERSION'\), path\.join\(__dirname, '\.\.', '\.\.', 'VERSION'\)/)
  // knownVersion 无格式白名单：C<数字> 与 R<版本> 均按原样接受
  assert.match(server, /const knownVersion = value => \(typeof value === 'string' && value && value !== 'unknown' \? value : ''\)/)
  assert.doesNotMatch(server, /knownVersion[^\n]*C\[0-9\]/)
})

test('deploy-61.sh 版本解析：dashboard/VERSION 优先；缺失回退仓库根 VERSION 并告警；都缺失则报错', () => {
  const script = read('scripts/deploy-61.sh')
  const fn = extractFunction(script, 'resolve_console_version')
  const run = cwd => spawnSync('bash', ['-c', `${fn}\nresolve_console_version; echo "rc=$?"; echo "src=$CONSOLE_VERSION_SRC"`], { cwd, encoding: 'utf8' })

  // 1) dashboard/VERSION 存在 → 优先，且不告警
  const preferred = tmp('tg-ver-preferred-')
  fs.mkdirSync(path.join(preferred, 'dashboard'), { recursive: true })
  fs.writeFileSync(path.join(preferred, 'dashboard', 'VERSION'), 'C1\n')
  fs.writeFileSync(path.join(preferred, 'VERSION'), 'R999\n')
  const preferredResult = run(path.join(preferred, 'dashboard'))
  assert.equal(preferredResult.status, 0)
  assert.match(preferredResult.stdout, /rc=0/)
  assert.match(preferredResult.stdout, /src=VERSION/)
  assert.equal(preferredResult.stderr, '')

  // 2) 缺省回退仓库根 VERSION（旧流程兼容）→ 打印告警
  const fallback = tmp('tg-ver-fallback-')
  fs.mkdirSync(path.join(fallback, 'dashboard'), { recursive: true })
  fs.writeFileSync(path.join(fallback, 'VERSION'), 'R113\n')
  const fallbackResult = run(path.join(fallback, 'dashboard'))
  assert.equal(fallbackResult.status, 0)
  assert.match(fallbackResult.stdout, /src=\.\.\/VERSION/)
  assert.match(fallbackResult.stderr, /警告: 未找到 dashboard\/VERSION，回退仓库根 VERSION（R113）/)

  // 3) 两者都不存在 → 失败（由调用方报错退出）
  const missing = tmp('tg-ver-missing-')
  fs.mkdirSync(path.join(missing, 'dashboard'), { recursive: true })
  const missingResult = run(path.join(missing, 'dashboard'))
  assert.match(missingResult.stdout, /rc=1/)

  // 脚本确实用解析结果作为 stage 根 VERSION，并把控制台版本交给 manifest 生成器
  assert.match(script, /tar -C "\$\(dirname "\$CONSOLE_VERSION_SRC"\)" --no-xattrs --no-mac-metadata --exclude '\._\*' --exclude '\*\/\._\*' -cf - "\$\(basename "\$CONSOLE_VERSION_SRC"\)"/)
  assert.match(script, /--bot-version "\$bot_version" --version-file VERSION/)
  assert.match(script, /if ! resolve_console_version; then/)
})

test('deploy-61.sh：打包禁 xattr/mac-metadata + 排除 ._* + 上传后硬断言（故障安全）', () => {
  const script = read('scripts/deploy-61.sh')
  // 三处**打包上传**（dist/server/scripts、stage VERSION、docs）都要同时带：
  //   --no-xattrs --no-mac-metadata（真正阻止 61 上 GNU tar 解包时物化 ._*）
  //   --exclude '._*' --exclude '*/._*'（防归档里真出现 ._* 成员）
  // 另有 1 处本地 `archive_junk` 预计算也复用同一套选项（用 tar -tf 列成员，不上传）
  const packaged = script.match(/tar -C [^\n]*--no-xattrs --no-mac-metadata --exclude '\._\*' --exclude '\*\/\._\*'[^\n]*ssh "\$HOST" "tar -xf -[^\n]*/g) || []
  assert.equal(packaged.length, 3, `应有 3 处打包上传带 --no-xattrs --no-mac-metadata --exclude，实际 ${packaged.length}`)
  // 上传后硬断言：find 统计必须为 0，否则 exit 1
  assert.match(script, /staged_junk=\$\(ssh "\$HOST" "find '\$STAGE' -name '\._\*' \| wc -l" \| tr -d '\[:space:\]'\)/)
  assert.match(script, /if \[ "\$staged_junk" != 0 \]; then[\s\S]*?exit 1\nfi/)
  // 失败分支要同时给出「归档内成员数」与「stage 内解包后数量」，用于区分两种成因
  assert.match(script, /archive_junk=\$\(tar -C \.[^\n]*\| tar -tf - \| grep -c '\\\._' \|\| true\)/)
  assert.match(script, /归档内成员 \$archive_junk 个，stage 内解包后 \$staged_junk 个/)
  assert.match(script, /隔离目录校验通过（归档内 \._\* 成员 \$archive_junk 个，stage 内 0 个）/)
})

test('版本格式校验：接受 C<数字> 与回退兼容的 R<版本>，拒绝非法值；L 序列不得从本分支发布', () => {
  const script = read('scripts/deploy-61.sh')
  const fn = extractFunction(script, 'version_is_valid')
  const isValid = value => spawnSync('bash', ['-c', `${fn}\nversion_is_valid "$TEST_VALUE"`], { encoding: 'utf8', env: { ...process.env, TEST_VALUE: value } }).status === 0
  for (const value of ['C1', 'C42', 'C100000', 'R113', 'R113-hotfix', 'v1.0.1']) assert.equal(isValid(value), true, `应接受 '${value}'`)
  for (const value of ['', 'unknown', 'C 1', 'C-1', 'C1234567', 'foo/bar', 'a'.repeat(40), 'C1\nC2']) assert.equal(isValid(value), false, `应拒绝 '${JSON.stringify(value)}'`)
  // 部署脚本在上传前用同一函数校验本地与 stage 内的版本文件
  assert.match(script, /if ! version_is_valid "\$CONSOLE_VERSION"; then/)
  assert.match(script, /version_is_valid "\$\(cat VERSION\)"/)
  // 命名空间闸门：L 属于 laya 决策引擎控制台，正式服务控制台不得发布 L 版本。
  assert.match(script, /if \[\[ "\$CONSOLE_VERSION" == L\* \]\]; then/)
  assert.match(script, /属于 laya 决策引擎控制台的 L 序列/)
})

function makeDist(root, jsName = 'index-test.js') {
  fs.mkdirSync(path.join(root, 'assets'), { recursive: true })
  fs.writeFileSync(path.join(root, 'index.html'), `<!doctype html><html><head><link rel="stylesheet" href="/assets/index-test.css"></head><body><script type="module" src="/assets/${jsName}"></script></body></html>`)
  fs.writeFileSync(path.join(root, 'assets', jsName), 'console.log(1)\n')
  fs.writeFileSync(path.join(root, 'assets', 'index-test.css'), 'body{}\n')
  return path.join(root, 'assets', jsName)
}

const runMetadata = (args, cwd = dashboardRoot) => spawnSync(process.execPath, [path.join(dashboardRoot, 'scripts/release-metadata.mjs'), ...args], { cwd, encoding: 'utf8' })

test('release-metadata.mjs：以控制台 VERSION 生成 manifest 字段与 dist sha256 清单', () => {
  const root = tmp('tg-manifest-')
  const distDir = path.join(root, 'dist')
  const entryFile = makeDist(distDir)
  const versionFile = path.join(root, 'VERSION')
  fs.writeFileSync(versionFile, 'C1\n')
  const outFile = path.join(root, 'release-manifest.json')
  const commit = 'a'.repeat(40)
  const botCommit = 'b'.repeat(40)

  const result = runMetadata(['--out', outFile, '--dist', distDir, '--commit', commit, '--release-id', '20261018T000000Z-aaaaaaaaaaaa', '--deployed-at', '2026-10-18T00:00:00Z', '--bot-commit', botCommit, '--bot-version', 'R113', '--bot-sha256', 'c'.repeat(64), '--version-file', versionFile])
  assert.equal(result.status, 0, result.stderr)
  const manifest = JSON.parse(fs.readFileSync(outFile, 'utf8'))
  assert.equal(manifest.dashboardVersion, 'C1')
  assert.equal(manifest.commit, commit.slice(0, 12))
  assert.equal(manifest.dashboardCommit, commit)
  assert.equal(manifest.botCommit, botCommit)
  assert.equal(manifest.botVersion, 'R113')
  assert.equal(manifest.botBinarySha256, 'c'.repeat(64))
  assert.equal(manifest.releaseId, '20261018T000000Z-aaaaaaaaaaaa')
  assert.equal(manifest.dashboardDist.entry, '/assets/index-test.js')
  assert.equal(manifest.dashboardDist.fileCount, 3)
  assert.equal(manifest.dashboardDist.entrySha256, crypto.createHash('sha256').update(fs.readFileSync(entryFile)).digest('hex'))
  assert.equal(manifest.dashboardDist.files['assets/index-test.js'], manifest.dashboardDist.entrySha256)
  // botVersion 缺省回退到 botCommit（机器人序列独立）
  const fallbackOut = path.join(root, 'fallback.json')
  assert.equal(runMetadata(['--out', fallbackOut, '--dist', distDir, '--commit', commit, '--bot-commit', botCommit, '--version-file', versionFile]).status, 0)
  assert.equal(JSON.parse(fs.readFileSync(fallbackOut, 'utf8')).botVersion, botCommit)

  // 缺省 --version-file 指向控制台版本文件（与 cwd 无关）
  const defaultOut = path.join(root, 'default.json')
  const defaultRun = runMetadata(['--out', defaultOut, '--dist', distDir, '--commit', commit, '--bot-commit', botCommit], os.tmpdir())
  assert.equal(defaultRun.status, 0, defaultRun.stderr)
  assert.equal(JSON.parse(fs.readFileSync(defaultOut, 'utf8')).dashboardVersion, fs.readFileSync(path.join(dashboardRoot, 'VERSION'), 'utf8').trim())

  // 回退兼容：仓库根 R<版本> 仍可生成 manifest
  fs.writeFileSync(versionFile, 'R113\n')
  const legacyOut = path.join(root, 'legacy.json')
  assert.equal(runMetadata(['--out', legacyOut, '--dist', distDir, '--commit', commit, '--version-file', versionFile]).status, 0)
  assert.equal(JSON.parse(fs.readFileSync(legacyOut, 'utf8')).dashboardVersion, 'R113')

  // 非法/占位版本必须失败
  for (const bad of ['unknown', 'C 1', '']) {
    fs.writeFileSync(versionFile, `${bad}\n`)
    const badRun = runMetadata(['--out', path.join(root, 'bad.json'), '--dist', distDir, '--commit', commit, '--version-file', versionFile])
    assert.notEqual(badRun.status, 0, `应拒绝版本 '${bad}'`)
    assert.match(badRun.stderr, /控制台版本文件无效/)
  }
})

test('release-metadata.mjs：AppleDouble（._*）不计入 fileCount/files，并报告跳过数量', () => {
  const root = tmp('tg-manifest-junk-')
  const distDir = path.join(root, 'dist')
  const entryFile = makeDist(distDir)
  // 模拟 macOS 混入的扩展属性元数据文件（生产曾混入 56 个）
  fs.writeFileSync(path.join(distDir, '._index.html'), 'junk\n')
  fs.writeFileSync(path.join(distDir, 'assets', '._index-test.js'), 'junk\n')
  fs.mkdirSync(path.join(distDir, '._junkdir'), { recursive: true })
  fs.writeFileSync(path.join(distDir, '._junkdir', 'inside'), 'junk\n')
  const versionFile = path.join(root, 'VERSION')
  fs.writeFileSync(versionFile, 'C1\n')
  const outFile = path.join(root, 'release-manifest.json')

  const result = runMetadata(['--out', outFile, '--dist', distDir, '--commit', 'a'.repeat(40), '--version-file', versionFile])
  assert.equal(result.status, 0, result.stderr)
  const manifest = JSON.parse(fs.readFileSync(outFile, 'utf8'))
  // 只统计真实文件：3 个（index.html + assets/index-test.js + assets/index-test.css）
  assert.equal(manifest.dashboardDist.fileCount, 3)
  assert.deepEqual(Object.keys(manifest.dashboardDist.files).sort(), ['assets/index-test.css', 'assets/index-test.js', 'index.html'])
  assert.equal(Object.keys(manifest.dashboardDist.files).some(name => name.split('/').pop().startsWith('._')), false)
  assert.equal(manifest.dashboardDist.entrySha256, crypto.createHash('sha256').update(fs.readFileSync(entryFile)).digest('hex'))
  assert.ok(JSON.parse(result.stdout).skippedAppleDouble >= 3, '应报告被跳过的 AppleDouble 数量')
})

// BFF 是外部进程，只能先挑端口再启动；并行跑测试文件时可能撞端口（EADDRINUSE 会立刻退出），
// 失败后换端口重试（最多 3 次），避免偶发红灯。
async function startStagedBff(t, stageDir, env = {}) {
  let lastError
  for (let attempt = 0; attempt < 3; attempt++) {
    const port = await freePort()
    const child = spawn(process.execPath, ['server/index.js'], {
      cwd: stageDir,
      env: { ...process.env, PORT: String(port), NODE_ENV: 'production', DASHBOARD_AUTH_TOKEN: 'version-test-token', BOT_DATA_DIR: path.join(stageDir, 'data'), BOT_SERVICE_FILE: path.join(stageDir, 'missing.service'), ...env },
      stdio: ['ignore', 'pipe', 'pipe'],
    })
    try {
      await new Promise((resolve, reject) => {
        const timer = setTimeout(() => reject(new Error('dashboard timeout')), 5000)
        child.stdout.on('data', chunk => { if (String(chunk).includes('监听')) { clearTimeout(timer); resolve() } })
        child.once('exit', code => reject(new Error(`dashboard exited ${code}`)))
      })
      t.after(() => child.kill('SIGTERM'))
      return `http://127.0.0.1:${port}`
    } catch (error) {
      try { child.kill('SIGTERM') } catch {}
      lastError = error
    }
  }
  throw lastError
}

function makeStage(root, { version, parentVersion, manifest }) {
  const stage = path.join(root, 'dashboard')
  fs.mkdirSync(path.join(stage, 'data'), { recursive: true })
  fs.cpSync(path.join(dashboardRoot, 'server'), path.join(stage, 'server'), { recursive: true })
  fs.symlinkSync(path.join(dashboardRoot, 'node_modules'), path.join(root, 'node_modules'))
  if (version) fs.writeFileSync(path.join(stage, 'VERSION'), `${version}\n`)
  if (parentVersion) fs.writeFileSync(path.join(root, 'VERSION'), `${parentVersion}\n`)
  if (manifest) fs.writeFileSync(path.join(stage, 'release-manifest.json'), `${JSON.stringify(manifest, null, 2)}\n`)
  return stage
}

test('/api/release 同时返回独立 dashboardVersion(C1) 与 botVersion，实时值优先于 manifest', async t => {
  const root = tmp('tg-release-')
  const stage = makeStage(root, { version: 'C1', manifest: { dashboardVersion: 'C99', botVersion: 'R112', releaseId: 'old' } })
  const base = await startStagedBff(t, stage, { BOT_VERSION: 'R113' })
  const release = await (await fetch(`${base}/api/release`, { headers: { Authorization: 'Bearer version-test-token' } })).json()
  assert.equal(release.dashboardVersion, 'C1')          // 实时值（C 序列）优先于 manifest 的 C99
  assert.equal(release.botVersion, 'R113')              // 机器人序列独立，来自 BOT_VERSION
  assert.equal(release.releaseId, 'old')                // manifest 的其它字段照常透出

  // BOT_VERSION 未设置（unknown）→ botVersion 回退 manifest，dashboardVersion 仍是实时 C1
  const stage2 = makeStage(tmp('tg-release2-'), { version: 'C1', manifest: { dashboardVersion: 'C99', botVersion: 'R112' } })
  const base2 = await startStagedBff(t, stage2, { BOT_VERSION: '' })
  const release2 = await (await fetch(`${base2}/api/release`, { headers: { Authorization: 'Bearer version-test-token' } })).json()
  assert.equal(release2.dashboardVersion, 'C1')
  assert.equal(release2.botVersion, 'R112')

  // 旧布局：stage 无 VERSION，回退父目录仓库根 VERSION（R<版本>）
  const stage3 = makeStage(tmp('tg-release3-'), { parentVersion: 'R113' })
  const base3 = await startStagedBff(t, stage3, { BOT_VERSION: 'R113' })
  const release3 = await (await fetch(`${base3}/api/release`, { headers: { Authorization: 'Bearer version-test-token' } })).json()
  assert.equal(release3.dashboardVersion, 'R113')
  assert.equal(release3.botVersion, 'R113')
})
