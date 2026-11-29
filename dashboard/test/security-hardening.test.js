import assert from 'node:assert/strict'
import fs from 'node:fs'
import test from 'node:test'
import { createRequestGuard } from '../src/composables/useRequestGuard.js'

const read = file => fs.readFileSync(new URL(`../${file}`, import.meta.url), 'utf8')

test('uses server-side sessions, proxy-aware origin checks and hardened response headers', () => {
  const server = read('server/index.js')
  assert.match(server, /tg_admin_session/)
  assert.doesNotMatch(server, /tg_admin_token=/)
  assert.match(server, /Content-Security-Policy/)
  assert.match(server, /requestUsesHttps\(req\) \? 'https:' : `\$\{req\.protocol\}:`/)
  assert.match(server, /LOGIN_MAX_FAILURES = 5/)
  assert.match(server, /app\.disable\('x-powered-by'\)/)
})

test('renders both Agent drawer and operator documents through the shared safe markdown boundary', () => {
  const ops = read('src/modules/system/OpsDocsPane.vue')
  const drawer = read('src/components/AgentDrawer.vue')
  const markdown = read('src/utils/markdown.js')
  assert.match(ops, /renderSafeMarkdown/)
  assert.match(drawer, /renderSafeMarkdown/)
  assert.doesNotMatch(ops, /marked\.parse/)
  assert.match(markdown, /querySelectorAll\('script,style,iframe,object,embed,form,svg,math,link,meta,img'\)/)
  assert.match(markdown, /noopener noreferrer/)
})

test('keeps hashed assets immutable and the HTML shell revalidated', () => {
  const server = read('server/index.js')
  assert.match(server, /max-age=31536000, immutable/)
  assert.match(server, /Cache-Control', 'no-cache'/)
  assert.match(server, /app\.use\(compression\(\)\)/)
})

test('derives the sidebar bot status strictly from health.ok === true in console store', () => {
  const api = read('src/api.js')
  const store = read('src/stores/console.js')
  assert.match(api, /health:\s*\(\)\s*=>\s*http\.get\('\/health'\)/)
  assert.match(store, /api\.health\(\)/)
  assert.match(store, /online\.value = h\.status === 'fulfilled' && h\.value\?\.ok === true/)
})

test('binds data-driven Element Plus icons as imported component references', () => {
  const unresolvedIconName = /icon\s*:\s*['"](?:OfficeBuilding|Collection|ChatDotRound|Cpu|MagicStick|Filter|Connection|Warning|SetUp|DataAnalysis|View|Tickets)['"]/
  for (const view of [
    'src/modules/overview/OverviewView.vue',
    'src/modules/groups/GroupPolicyPane.vue',
    'src/modules/audit/AppealsPane.vue',
  ]) {
    const source = read(view)
    assert.match(source, /from '@element-plus\/icons-vue'/)
    assert.doesNotMatch(source, unresolvedIconName)
  }
})

test('loads runtime logs on first mount while keeping auto refresh opt-in', () => {
  const logs = read('src/modules/audit/LiveLogsPane.vue')
  assert.match(logs, /import \{ ref, computed, onMounted \} from 'vue'/)
  assert.match(logs, /onMounted\(load\)/)
  assert.match(logs, /usePolling\(\(\) => \(auto\.value \? load\(\) : Promise\.resolve\(\)\), 10000, \{ immediate: false \}\)/)
})

test('keeps the sidebar health ring circular when the node label is long', () => {
  const shell = read('src/styles/shell.css')
  assert.match(shell, /\.node-ring \{[\s\S]*?flex: 0 0 32px;[\s\S]*?aspect-ratio: 1;/)
  assert.match(shell, /\.node-card > div:last-child \{ min-width: 0;/)
  assert.match(shell, /\.side-service > i \{[\s\S]*?flex-shrink: 0;/)
})

test('only applies the latest mounted request result to async panes and stores', () => {
  const first = createRequestGuard()
  const requestA = first.begin()
  const requestB = first.begin()
  assert.equal(requestA.isCurrent(), false)
  assert.equal(requestB.isCurrent(), true)
  first.dispose()
  assert.equal(requestB.isCurrent(), false)

  for (const file of [
    'src/stores/console.js',
    'src/components/AgentDrawer.vue',
    'src/modules/overview/OverviewView.vue',
    'src/modules/groups/GroupsView.vue',
    'src/modules/groups/GroupPolicyPane.vue',
    'src/modules/groups/GroupProtectionPane.vue',
    'src/modules/groups/GroupContentPane.vue',
    'src/modules/rules/WordlistsPane.vue',
    'src/modules/rules/WhitelistPane.vue',
    'src/modules/audit/LiveLogsPane.vue',
    'src/modules/audit/AppealsPane.vue',
    'src/modules/system/ModelsPane.vue',
    'src/modules/system/AgentConfigPane.vue',
    'src/modules/system/OpsDocsPane.vue',
  ]) {
    assert.match(read(file), /useRequestGuard|createRequestGuard/, `${file} 缺少请求竞态保护`)
  }
})

test('invalidates cached reads after writes without allowing stale in-flight responses to refill them', () => {
  const api = read('src/api.js')
  assert.match(api, /const cacheGenerations = new Map\(\)/)
  assert.match(api, /function invalidateGetCache\(paths = \[\]\)/)
  assert.match(api, /if \(getInflight\.get\(key\) === request\) getInflight\.delete\(key\)/)
  assert.match(api, /if \(\(cacheGenerations\.get\(key\) \|\| 0\) === generation\) getCache\.set\(key/)
  assert.match(api, /updateModelChannel:.*invalidateGetCache\(\['\/models', '\/model', '\/overview'\]\)/)
  assert.match(api, /saveWordlists:.*invalidateGetCache\(\['\/overview', '\/runtime', '\/performance', '\/metrics'\]\)/)
})
