import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'

const dashboardRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const read = file => fs.readFileSync(path.join(dashboardRoot, file), 'utf8')

const router = read('src/router.js')
const api = read('src/api.js')
const auditView = read('src/modules/audit/AuditView.vue')
const view = read('src/modules/audit/AppealsPane.vue')
const pkg = JSON.parse(read('package.json'))

test('mounts AppealsPane inside the unified Audit module and preserves /appeals redirect', () => {
  assert.match(router, /path: '\/audit',[\s\S]*?AuditView\.vue/)
  assert.match(router, /path: '\/appeals', redirect: \{ path: '\/audit', query: \{ tab: 'appeals' \} \}/)
  assert.match(auditView, /import AppealsPane from '\.\/AppealsPane\.vue'/)
})

test('exposes appealsOverview through the shared cachedGet helper', () => {
  assert.match(api, /appealsOverview: \(params\) => cachedGet\('\/appeals\/overview', \{ params \}, 30000\)/)
})

test('binds the frozen backend contract field names', () => {
  for (const field of ['received', 'notRestricted', 'groupsListed', 'actionAuto', 'granted', 'rejected', 'limitReached', 'throttled', 'pending']) {
    assert.match(view, new RegExp(`\\b${field}\\b`), `funnel.${field} 未使用`)
  }
  for (const field of ['appealUsers', 'punishedUsers', 'appealRate', 'successRate', 'cumulativeUsers', 'cumulativeCountSum', 'inProgressSessions']) {
    assert.match(view, new RegExp(`\\b${field}\\b`), `kpis.${field} 未使用`)
  }
  assert.match(view, /data\.value\?\.banReasons/)
  assert.match(view, /data\.value\?\.series/)
  assert.match(view, /data\.value\?\.recentAppeals/)
  assert.match(view, /data\.value\?\.recentPunished/)
  assert.match(view, /item\?\.bucket/)
  for (const field of ['received', 'granted', 'restricted', 'banned']) {
    assert.match(view, new RegExp(`item\\.${field}`), `series.${field} 未使用`)
  }
  for (const field of ['userId', 'action', 'outcome', 'detail', 'reason']) {
    assert.match(view, new RegExp(`row\\.${field}`), `recentAppeals.${field} 未使用`)
  }
  for (const field of ['label', 'score']) {
    assert.match(view, new RegExp(`row\\.${field}`), `recentPunished.${field} 未使用`)
  }
  assert.match(view, /const range = ref\('7d'\)/)
  for (const key of ['24h', '7d', '30d', 'all']) assert.match(view, new RegExp(`key: '${key}'`))
  assert.match(view, /range\?\.truncated/)
})

test('maps the real backend outcome vocabulary and zero-filled buckets', () => {
  for (const outcome of ['received', 'granted', 'rejected', 'limit_reached', 'throttled', 'not_restricted', 'groups_listed', 'action_auto']) {
    assert.match(view, new RegExp(`${outcome}: \\{ type:`), `OUTCOME_META 缺少 ${outcome}`)
  }
  assert.doesNotMatch(view, /series\.value\.length > 0/, '空态不能用 series.length 判定')
  assert.match(view, /后端会预填 0 值的 series 桶/)
  assert.match(view, /const RECENT_LIMIT = 12/)
  assert.match(view, /\.slice\(0, RECENT_LIMIT\)/)
})

test('implements the three data states and an explicit retry path', () => {
  assert.match(view, /import StateBlock from '\.\.\/\.\.\/components\/StateBlock\.vue'/)
  assert.match(view, /state="loading"/)
  assert.match(view, /state="empty"/)
  assert.match(view, /state="error"/)
  assert.match(view, /@retry="load"/)
  assert.match(view, /useRequestGuard/)
  assert.match(view, /request\.begin\(\)/)
})

test('renders funnel, ban reasons and trend without a chart dependency', () => {
  for (const name of ['echarts', 'chart.js', 'd3', 'vue-chartjs', 'apexcharts', 'plotly']) {
    assert.equal(pkg.dependencies?.[name] ?? pkg.devDependencies?.[name], undefined, `${name} 不应成为依赖`)
    assert.doesNotMatch(view, new RegExp(`from ['"]${name}`))
  }
  assert.match(view, /class="vi-bar-row"/)
  assert.match(view, /stage\.value/)
  assert.match(view, /pct\(/)
  assert.match(view, /<svg/)
  assert.match(view, /class="trend-svg"/)
  assert.match(view, /viewBox/)
  assert.match(view, /<title>/)
  assert.match(view, /role="img"/)
  assert.match(view, /:aria-label="funnelAria"/)
  assert.match(view, /:aria-label="reasonsAria"/)
  assert.match(view, /:aria-label="trendAria"/)
})

test('keeps narrow screens usable and colors token-driven in both themes', () => {
  assert.match(view, /vi-table-scroll desktop-table-shell/)
  assert.match(view, /class="mobile-cards"/)
  assert.match(view, /mobile-data-card/)
  assert.doesNotMatch(view, /#[0-9a-fA-F]{6}\b/)
  assert.match(view, /var\(--vi-/)
  const components = read('src/styles/components.css')
  assert.match(components, /\.vi-bar-track > i\.tone-success,[\s\S]*?background: var\(--vi-success\);/)
  assert.match(components, /\.vi-bar-track > i\.tone-violet,[\s\S]*?background: var\(--vi-chart-violet\);/)
  assert.match(components, /\.trend-svg \.series-line\.received \{ stroke: var\(--vi-brand\); \}/)
})
