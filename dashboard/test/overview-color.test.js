import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'

/*
 * 架构重构后的「色彩、可访问性与 5 模块结构」契约测试：
 *   · 令牌是唯一颜色来源，浅色默认、深色由 [data-theme="dark"] 覆盖；
 *   · Element Plus 变量全部映射到语义令牌；
 *   · 5 个一级模块路由收敛清晰，旧路径均保留兼容重定向；
 *   · 数据面板统一使用 StateBlock 三态占位；
 *   · 焦点环、强制高对比、prefers-reduced-motion 与窄屏降级策略存在。
 */
const dashboardRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const read = file => fs.readFileSync(path.join(dashboardRoot, file), 'utf8')

const fluentRuntime = read('src/styles/fluent-theme.js')
const tokens = read('src/styles/tokens.css')
const base = read('src/styles/base.css')
const shell = read('src/styles/shell.css')
const components = read('src/styles/components.css')
const appSource = read('src/App.vue')
const mainSource = read('src/main.js')
const routerSource = read('src/router.js')
const fluentIconSource = read('src/components/FluentIcon.vue')

const DATA_PANES = [
  'src/modules/overview/OverviewView.vue',
  'src/modules/groups/GroupsView.vue',
  'src/modules/rules/WordlistsPane.vue',
  'src/modules/rules/WhitelistPane.vue',
  'src/modules/audit/LiveLogsPane.vue',
  'src/modules/audit/AppealsPane.vue',
  'src/modules/system/ModelsPane.vue',
  'src/modules/system/AgentConfigPane.vue',
  'src/modules/system/OpsDocsPane.vue',
]

test('wires the four style layers and keeps the Fluent runtime writer', () => {
  assert.match(fluentRuntime, /import \{ webDarkTheme, webLightTheme \} from '@fluentui\/tokens'/)
  assert.match(fluentRuntime, /light: webLightTheme/)
  assert.match(fluentRuntime, /dark: webDarkTheme/)
  assert.match(fluentRuntime, /root\.style\.setProperty\(`--\$\{token\}`/)
  assert.match(appSource, /applyFluentTheme\(theme\)/)
  assert.match(appSource, /localStorage\.setItem\('tg-theme', theme\)/)

  for (const file of ['tokens.css', 'base.css', 'shell.css', 'components.css']) {
    assert.match(mainSource, new RegExp(`import '\\./styles/${file.replace('.', '\\.')}'`))
  }
  assert.match(mainSource, /applyFluentTheme\(storedTheme\)/)
})

test('keeps light as the default theme with a dark override of the same semantic tokens', () => {
  assert.match(tokens, /:root \{[\s\S]*?--vi-bg: var\(--vi-slate-50\);/)
  assert.match(tokens, /:root\[data-theme="dark"\],\n\[data-theme="dark"\] \{/)
  assert.match(tokens, /--vi-bg: var\(--vi-ink-900\);/)
  assert.match(tokens, /--vi-text: var\(--vi-ink-100\);/)
  assert.match(tokens, /color-scheme: dark;/)
  assert.match(tokens, /--vi-fs-body: 13px;/)
  assert.match(tokens, /--vi-font-num: var\(--vi-font-mono\);/)
  assert.match(tokens, /--vi-dur-fast: 140ms;/)
})

test('maps the console structure to Element Plus variables from the same tokens', () => {
  assert.match(tokens, /--el-color-primary: var\(--vi-brand\);/)
  assert.match(tokens, /--el-color-success: var\(--vi-success\);/)
  assert.match(tokens, /--el-color-warning: var\(--vi-warning\);/)
  assert.match(tokens, /--el-color-danger: var\(--vi-danger\);/)
  assert.match(tokens, /--el-bg-color: var\(--vi-surface\);/)
  assert.match(tokens, /--el-text-color-primary: var\(--vi-text\);/)
  assert.match(tokens, /--el-border-color: var\(--vi-control-border\);/)
  assert.match(base, /\.el-tag--success \{[\s\S]*?--el-tag-bg-color: var\(--vi-success-bg\);/)
  assert.match(base, /\.el-tag--warning \{[\s\S]*?--el-tag-bg-color: var\(--vi-warning-bg\);/)
  assert.match(base, /\.el-tag--danger \{[\s\S]*?--el-tag-bg-color: var\(--vi-danger-bg\);/)
})

test('consolidates navigation into flat domain modules with legacy route redirects', () => {
  for (const pathName of ['/', '/groups', '/rules', '/audit', '/calibration', '/setup', '/system']) {
    assert.match(routerSource, new RegExp(`path: '${pathName.replace('/', '\\/')}'`))
  }
  for (const legacy of ['/settings', '/words', '/whitelist', '/logs', '/appeals', '/model', '/agent', '/docs']) {
    assert.match(routerSource, new RegExp(`path: '${legacy.replace('/', '\\/')}', redirect:`))
  }
  assert.equal(fs.existsSync(path.join(dashboardRoot, 'src/views')), false, '旧 src/views 目录应已清理')
  assert.match(fluentIconSource, /@fluentui\/svg-icons\/icons\/home_20_regular\.svg\?raw/)
})

test('uses a shared three-state StateBlock across all domain panes', () => {
  assert.match(read('src/components/StateBlock.vue'), /\['loading', 'empty', 'error'\]/)
  for (const file of DATA_PANES) {
    const source = read(file)
    assert.match(source, /import StateBlock from '\.\.\/\.\.\/components\/StateBlock\.vue'/, `${file} 缺少 StateBlock`)
    assert.match(source, /state="loading"/, `${file} 缺少加载态`)
    assert.match(source, /state="error"/, `${file} 缺少错误态`)
  }
})

test('keeps the narrow-screen console vertical, focusable and motion-safe', () => {
  assert.match(shell, /@media \(max-width: 900px\)[\s\S]*?\.content \{[\s\S]*?overflow-x: hidden;/)
  assert.match(shell, /\.app-shell\.menu-open \.sidebar \{ transform: none; \}/)
  assert.match(base, /:focus-visible \{[\s\S]*?outline: var\(--vi-focus-outline\);/)
  assert.match(base, /@media \(forced-colors: active\)/)
  assert.match(base, /@media \(prefers-reduced-motion: reduce\)[\s\S]*?transition-duration: 1ms !important;/)
  assert.match(components, /\.desktop-table-shell,\n  \.vi-table-scroll \{ display: none; \}/)
  assert.match(components, /\.mobile-cards \{ display: grid;/)
})
