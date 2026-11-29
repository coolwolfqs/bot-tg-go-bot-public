#!/usr/bin/env node
// 生成 release-manifest.json（B-3 版本元数据漂移修复的单一实现）。
// 部署时由 scripts/deploy-61.sh 在 61 上调用，也可在本地 dry-run。
//
// 用法:
//   node scripts/release-metadata.mjs --out release-manifest.json \
//     --commit <dashboard 构建 commit> --release-id <id> --deployed-at <iso> \
//     --bot-commit <sha> --bot-version <R113> [--version-file VERSION]
//
// --version-file 缺省指向**控制台版本文件**（与脚本同属 dashboard 树的 VERSION，即
// dashboard/VERSION，格式 `C<数字>`）；显式传入时按当前工作目录解析（部署时 cwd=stage，
// 传 `VERSION` 即 stage 根的控制台版本）。回退兼容旧流程的仓库根 VERSION（`R<版本>`）。
//
// 输出字段:
//   commit / dashboardCommit / dashboardVersion  —— 本次构建的 dashboard 血统
//   botCommit / botVersion                       —— 运行二进制自述（独立序列）
//   releaseId / deployedAt                       —— 发布标识
//   dashboardDist                                —— dist 内容 sha256 清单（可校验线上产物）
import crypto from 'node:crypto'
import fs from 'node:fs'
import path from 'node:path'

// 版本校验（与 deploy-61.sh 的 version_is_valid 同规则）：`C` 开头必须是控制台序列
// `C<数字>`（1-6 位）；非 C 开头走仓库根旧形式（R113 / R113-hotfix / v1.0.1）；拒绝空值与 unknown。
const isVersionValid = value => {
  if (!value || value === 'unknown') return false
  if (value.startsWith('C')) return /^C[0-9]{1,6}$/.test(value)
  return /^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$/.test(value)
}
const args = process.argv.slice(2)
const valueOf = (name, fallback = '') => {
  const index = args.indexOf(`--${name}`)
  return index >= 0 && args[index + 1] !== undefined ? args[index + 1] : fallback
}
const out = valueOf('out', 'release-manifest.json')
const distDir = path.resolve(valueOf('dist', 'dist'))
const versionFileArg = valueOf('version-file')
// 显式参数按 cwd 解析（向后兼容）；缺省用脚本位置推导，避免受 cwd 影响。
const versionFile = versionFileArg ? path.resolve(versionFileArg) : path.resolve(import.meta.dirname, '..', 'VERSION')

function readVersion() {
  try { return fs.readFileSync(versionFile, 'utf8').trim() } catch { return '' }
}
function sha256(file) {
  return crypto.createHash('sha256').update(fs.readFileSync(file)).digest('hex')
}
// AppleDouble（macOS `._*`）是扩展属性元数据，不是构建产物：绝不进清单，
// 否则 fileCount 会虚高、且会让人误以为发布包里真有这些文件（生产曾混入 56 个）。
let skippedAppleDouble = 0
const isAppleDouble = name => name.startsWith('._')
function listFiles(dir, prefix = '') {
  const rows = []
  for (const entry of fs.readdirSync(dir, { withFileTypes: true }).sort((a, b) => a.name.localeCompare(b.name))) {
    if (isAppleDouble(entry.name)) { skippedAppleDouble++; continue }
    const full = path.join(dir, entry.name)
    const rel = prefix ? `${prefix}/${entry.name}` : entry.name
    if (entry.isDirectory()) rows.push(...listFiles(full, rel))
    else if (entry.isFile()) rows.push([rel, sha256(full)])
  }
  return rows
}

const dashboardVersion = readVersion()
if (!isVersionValid(dashboardVersion)) {
  throw new Error(`控制台版本文件无效: ${versionFile}（读到 '${dashboardVersion}'，期望 C<数字>；回退兼容 R<版本>）`)
}
if (!fs.existsSync(distDir)) throw new Error(`dist 目录不存在: ${distDir}`)
const entry = fs.readFileSync(path.join(distDir, 'index.html'), 'utf8').match(/<script[^>]+src="([^"]+)"/)?.[1] || ''
const files = Object.fromEntries(listFiles(distDir))
// 硬断言：清单里绝不能出现 `._*`（即使将来有人把过滤去掉也会在这里失败）
const junkInManifest = Object.keys(files).filter(relative => isAppleDouble(relative.split('/').pop()))
if (junkInManifest.length) throw new Error(`dist 清单混入 AppleDouble 元数据: ${junkInManifest.length} 个（例如 ${junkInManifest[0]}）`)
const botBinarySha256 = valueOf('bot-sha256')
if (botBinarySha256 && !/^[a-f0-9]{64}$/.test(botBinarySha256)) throw new Error('机器人二进制 SHA-256 无效')
if (!entry || !files[entry.replace(/^\//, '')]) throw new Error('控制台入口资源缺失')
const manifest = {
  commit: valueOf('commit').slice(0, 12),
  dashboardCommit: valueOf('commit'),
  dashboardVersion,
  botCommit: valueOf('bot-commit'),
  botVersion: valueOf('bot-version') || valueOf('bot-commit'),
  ...(botBinarySha256 ? { botBinarySha256 } : {}),
  releaseId: valueOf('release-id'),
  deployedAt: valueOf('deployed-at') || new Date().toISOString(),
  dashboardDist: {
    entry,
    entrySha256: entry ? files[entry.replace(/^\//, '')] || '' : '',
    fileCount: Object.keys(files).length,
    files,
  },
}
fs.writeFileSync(out, `${JSON.stringify(manifest, null, 2)}\n`, { mode: 0o644 })
console.log(JSON.stringify({ out, dashboardVersion, botVersion: manifest.botVersion, fileCount: manifest.dashboardDist.fileCount, entrySha256: manifest.dashboardDist.entrySha256, skippedAppleDouble }))
