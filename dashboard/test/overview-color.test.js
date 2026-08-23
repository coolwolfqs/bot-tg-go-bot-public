import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'

const dashboardRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const read = file => fs.readFileSync(path.join(dashboardRoot, file), 'utf8')
const fluentRuntime = read('src/styles/fluent-theme.js')
const fluentStyles = read('src/styles/fluent2.css')
const appSource = read('src/App.vue')
const mainSource = read('src/main.js')
const fluentIconSource = read('src/components/FluentIcon.vue')

test('uses Fluent web themes as the only runtime token source', () => {
  assert.match(fluentRuntime, /import \{ webDarkTheme, webLightTheme \} from '@fluentui\/tokens'/)
  assert.match(fluentRuntime, /light: webLightTheme/)
  assert.match(fluentRuntime, /dark: webDarkTheme/)
  assert.match(fluentRuntime, /for \(const \[token, value\] of Object\.entries\(theme\)\)/)
  assert.match(fluentRuntime, /root\.style\.setProperty\(`--\$\{token\}`/)
  assert.match(appSource, /applyFluentTheme\(theme\)/)
  assert.match(mainSource, /import '\.\/styles\/fluent2\.css'/)
})

test('maps the console structure to Fluent neutral, brand, and semantic tokens', () => {
  assert.match(fluentStyles, /--bg: var\(--colorNeutralBackground2\) !important/)
  assert.match(fluentStyles, /--surface: var\(--colorNeutralBackground1\) !important/)
  assert.match(fluentStyles, /--accent: var\(--colorBrandBackground\) !important/)
  assert.match(fluentStyles, /--green: var\(--colorStatusSuccessForeground1\) !important/)
  assert.match(fluentStyles, /--amber: var\(--colorStatusWarningForeground1\) !important/)
  assert.match(fluentStyles, /--red: var\(--colorStatusDangerForeground1\) !important/)
  assert.match(fluentStyles, /\.el-tag--success[\s\S]*?--el-tag-bg-color: var\(--colorStatusSuccessBackground1\)/)
  assert.match(fluentStyles, /\.el-tag--warning[\s\S]*?--el-tag-bg-color: var\(--colorStatusWarningBackground1\)/)
  assert.match(fluentStyles, /\.el-tag--danger[\s\S]*?--el-tag-bg-color: var\(--colorStatusDangerBackground1\)/)
})

test('keeps cards solid and reserves color for actions or operational state', () => {
  assert.doesNotMatch(fluentStyles, /(?:linear-gradient|radial-gradient)/)
  assert.match(fluentStyles, /\.overview-page :is\(.kpi-card, .performance-card, .panel, .service-strip[\s\S]*?background-color: var\(--colorNeutralBackground1\)/)
  assert.match(fluentStyles, /\.overview-page \.pipeline-node\.green \.node-icon[\s\S]*?color: var\(--colorStatusSuccessForeground1\)/)
  assert.match(fluentStyles, /\.overview-page \.pipeline-node\.amber \.node-icon[\s\S]*?color: var\(--colorStatusWarningForeground1\)/)
  assert.match(fluentStyles, /\.overview-page \.pipeline-node\.red \.node-icon[\s\S]*?color: var\(--colorStatusDangerForeground1\)/)
  assert.match(fluentStyles, /\.el-button--primary:not\(\.is-text\):not\(\.el-button--text\)[\s\S]*?background: var\(--colorBrandBackground\)/)
})

test('uses Fluent SVGs consistently for every route-level module identity', () => {
  assert.match(fluentIconSource, /@fluentui\/svg-icons\/icons\/home_20_regular\.svg\?raw/)
  assert.match(fluentIconSource, /@fluentui\/svg-icons\/icons\/shield_checkmark_20_regular\.svg\?raw/)

  const routeIcons = {
    'src/views/Overview.vue': 'dashboard',
    'src/views/Agent.vue': 'agent',
    'src/views/Groups.vue': 'groups',
    'src/views/Words.vue': 'words',
    'src/views/Whitelist.vue': 'whitelist',
    'src/views/Logs.vue': 'logs',
    'src/views/Model.vue': 'model',
    'src/views/Settings.vue': 'settings',
    'src/views/Setup.vue': 'setup',
    'src/views/Docs.vue': 'docs',
  }

  for (const [file, name] of Object.entries(routeIcons)) {
    const source = read(file)
    assert.match(source, new RegExp(`<FluentIcon name="${name}" :size="24"`))
    assert.match(source, /import FluentIcon from '\.\.\/components\/FluentIcon\.vue'/)
  }
})

test('keeps the narrow-screen console vertical and focusable', () => {
  assert.match(fluentStyles, /@media \(max-width: 720px\)[\s\S]*?overflow-x: hidden/)
  assert.match(fluentStyles, /:focus-visible[\s\S]*?outline: 2px solid var\(--colorStrokeFocus2\)/)
  assert.match(fluentStyles, /@media \(forced-colors: active\)/)
})
