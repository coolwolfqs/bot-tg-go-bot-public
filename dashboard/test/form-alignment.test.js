import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'

const dashboardRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const read = file => fs.readFileSync(path.join(dashboardRoot, file), 'utf8')

test('keeps the manual whitelist entry fields on one aligned large-control baseline', () => {
  const source = read('src/views/Whitelist.vue')
  const fluentStyles = read('src/styles/fluent2.css')

  assert.match(source, /manual-fields fluent-control-row fluent-control-row--large/)
  assert.doesNotMatch(source, /class="(?:manual-optional|optional-head|optional-grid|manual-actions)"/)
  assert.doesNotMatch(source, /\.(?:manual-optional|optional-head|optional-grid|manual-actions)\{/)
  assert.match(source, /id="whitelist-user-id"[\s\S]*?size="large"/)
  assert.match(source, /id="whitelist-name"[\s\S]*?size="large"/)
  assert.match(source, /id="whitelist-username"[\s\S]*?size="large"/)
  assert.match(source, /manual-action-field[\s\S]*?class="add-button"[\s\S]*?size="large"/)
  assert.match(source, /\.manual-fields\{display:grid;grid-template-columns:minmax\(0,1\.25fr\) minmax\(0,\.84fr\) minmax\(0,\.92fr\) minmax\(136px,auto\);gap:14px\}/)
  assert.match(source, /min-height:var\(--el-component-size-large\)/)
  assert.doesNotMatch(source, /min-height:42px/)
  assert.match(source, /@media\(max-width:600px\)\{\.manual-header\{align-items:flex-start;flex-direction:column;gap:10px;padding:16px\}/)
  assert.match(fluentStyles, /\.fluent-control-row--large :is\([\s\S]*?min-block-size: var\(--el-component-size-large\)/)
})

test('keeps neighboring input and action controls at a deliberate shared scale', () => {
  const logs = read('src/views/Logs.vue')
  const settings = read('src/views/Settings.vue')
  const groups = read('src/views/Groups.vue')
  const agent = read('src/views/Agent.vue')

  assert.match(logs, /<el-input v-model="filter"[\s\S]*?<el-select v-model="kind" class="kind-select">/)
  assert.doesNotMatch(logs, /<el-select v-model="kind" class="kind-select" size="small">/)
  assert.match(settings, /class="publish-bar card fluent-control-row"/)
  assert.match(settings, /\.publish-bar\{[\s\S]*?align-items:center\}/)
  assert.match(groups, /class="filter-line fluent-control-row"/)
  assert.match(groups, /\.filter-line\{[\s\S]*?align-items:center\}/)
  assert.match(groups, /@media\(max-width:600px\)\{[\s\S]*?\.filter-line\{grid-template-columns:minmax\(0,1fr\) auto\}/)
  assert.match(agent, /<el-select v-model="chatId" size="small"[\s\S]*?<el-button class="model-refresh" text circle size="small"/)
})
