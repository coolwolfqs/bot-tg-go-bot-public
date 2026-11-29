import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'

const dashboardRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const read = file => fs.readFileSync(path.join(dashboardRoot, file), 'utf8')

const tokens = read('src/styles/tokens.css')
const components = read('src/styles/components.css')

test('keeps the manual whitelist entry fields on one aligned large-control baseline', () => {
  const source = read('src/modules/rules/WhitelistPane.vue')

  assert.match(source, /class="vi-form-grid manual-fields"/)
  assert.match(source, /id="whitelist-user-id"[\s\S]*?size="large"/)
  assert.match(source, /id="whitelist-name"[\s\S]*?size="large"/)
  assert.match(source, /id="whitelist-username"[\s\S]*?size="large"/)
  assert.match(source, /manual-action-field[\s\S]*?class="add-button"[\s\S]*?size="large"/)
  assert.match(source, /\.manual-fields \{ grid-template-columns: minmax\(0, 1\.3fr\) minmax\(0, \.9fr\) minmax\(0, \.9fr\) minmax\(150px, auto\)/)
  assert.match(tokens, /--vi-control-h-lg: 40px;/)
  assert.match(tokens, /--el-component-size-large: var\(--vi-control-h-lg\);/)
})

test('keeps neighboring input and action controls at a deliberate shared scale', () => {
  const logs = read('src/modules/audit/LiveLogsPane.vue')
  const policy = read('src/modules/groups/GroupPolicyPane.vue')
  const content = read('src/modules/groups/GroupContentPane.vue')

  assert.match(logs, /<el-input v-model="filter"[\s\S]*?<el-select v-model="kind" class="kind-select">/)
  assert.doesNotMatch(logs, /<el-select v-model="kind" class="kind-select" size="small">/)

  assert.match(policy, /class="publish-bar card"/)
  assert.match(policy, /\.publish-bar \{ display: flex; align-items: center;/)

  assert.match(content, /class="filter-line"/)
  assert.match(components, /\.filter-line \{[\s\S]*?grid-template-columns: minmax\(0, 1fr\) minmax\(0, 1fr\) auto;/)
})

test('binds each Harness directly to discovered available models without exposing missing-model noise', () => {
  const models = read('src/modules/system/ModelsPane.vue')
  const api = read('src/api.js')
  const server = read('server/index.js')

  assert.match(models, /availableModels = computed\(\(\) => catalog\.value\.filter\(item => item\.available !== false\)\)/)
  assert.match(models, /changeHarnessModel\(harness, \$event\)/)
  assert.match(models, /api\.updateModelRoute\('moderation'/)
  assert.match(models, /api\.selectHarnessModel\(harness\.id/)
  assert.doesNotMatch(models, /配置引用未返回|上游未返回/)
  assert.match(api, /updateModelRoute: \(id, data\) => http\.patch\(`\/models\/routes/)
  assert.match(api, /selectHarnessModel: \(id, data\) => http\.patch\(`\/models\/harnesses/)
  assert.match(server, /app\.patch\('\/api\/models\/routes\/:id'/)
})

test('keeps Agent scene cards on shared flex vertical baselines', () => {
  const agent = read('src/modules/system/AgentConfigPane.vue')
  assert.match(agent, /class="service-card"/)
  assert.match(agent, /\.service-card \{ display: flex; flex-direction: column;/)
  assert.match(agent, /\.service-foot \{ margin-top: auto;/)
})
