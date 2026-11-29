import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import { buildRuleHealth, inferWordlistTag, inspectDirectBanRisk, parseForwardPassSamples, summarizeWordlists } from '../server/rule-health-store.js'

const dashboardRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const read = file => fs.readFileSync(path.join(dashboardRoot, file), 'utf8')

test('inferWordlistTag：按业务大类细分为 escort/gambling/gray_market/lead/other', () => {
  assert.equal(inferWordlistTag('极品甜妹', 'porn'), 'escort')
  assert.equal(inferWordlistTag('同城选妃上门', 'ad'), 'escort')
  assert.equal(inferWordlistTag('开元棋牌首存彩金', 'ad'), 'gambling')
  assert.equal(inferWordlistTag('DMA透视自瞄软路由', 'ad'), 'gray_market')
  assert.equal(inferWordlistTag('看竹叶私聊滴滴', 'ad'), 'lead')
  assert.equal(inferWordlistTag('任意词', 'ad', 'gambling'), 'gambling')
  assert.equal(inferWordlistTag('无特征普通词', 'ad'), 'other')
})

test('summarizeWordlists & buildRuleHealth：聚合业务分层、重复词、低置信与规则误杀率', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tg-rule-health-'))
  const now = Date.now()
  fs.writeFileSync(path.join(dir, 'wordlists.json'), JSON.stringify({
    keyword_patterns: [
      { pattern: '极品甜妹', category: 'porn', confidence: 0.95 },
      { pattern: '开元棋牌', category: 'ad', confidence: 0.9 },
      { pattern: 'DMA软路由', category: 'ad', confidence: 0.85 },
      { pattern: '看竹叶', category: 'ad', confidence: 0.55 },
      { pattern: '看竹叶', category: 'ad', confidence: 0.55 },
    ],
    short_sensitive: ['色', '赌'],
    fwd_probe_words: ['在吗'],
    known_probe_words: ['洗咪'],
  }))
  fs.writeFileSync(path.join(dir, 'events.jsonl'), [
    JSON.stringify({ type: 'decision', at: new Date(now - 3600e3).toISOString(), chatId: -1001, userId: 10, correlationId: 'penalty-10', action: 'restrict', outcome: 'queued', detail: 'keyword.ac;score=90;disposition=restrict;本地关键词规则' }),
    JSON.stringify({ type: 'appeal', at: new Date(now - 1800e3).toISOString(), chatId: -1001, userId: 10, correlationId: 'penalty-10', action: 'unban', outcome: 'granted', detail: 'ok', payload: { ruleId: 'keyword.ac', label: '本地关键词规则', score: 90 } }),
    JSON.stringify({ type: 'veteran_shield', at: new Date(now - 1200e3).toISOString(), chatId: -1001, userId: 11, action: 'downgrade_to_ai', outcome: 'triggered' }),
    JSON.stringify({ type: 'personal_chat_hit', at: new Date(now - 900e3).toISOString(), chatId: -1001, userId: 12, action: 'profile_scored', outcome: 'matched' }),
    JSON.stringify({ type: 'vote_timeout', at: new Date(now - 600e3).toISOString(), chatId: -1001, userId: 13, action: 'hold', outcome: 'tier_0', detail: 'tier=0;spam=0;clean=0;hold=2h0m0s' }),
    JSON.stringify({ type: 'vote_timeout', at: new Date(now - 300e3).toISOString(), chatId: -1001, userId: 14, action: 'hold', outcome: 'tier_1', detail: 'tier=1;spam=2;clean=0;hold=1h0m0s' }),
  ].join('\n') + '\n')

  const health = buildRuleHealth({ dataDir: dir, range: '30d', now })
  assert.equal(health.summary.totalKeywords, 5)
  assert.equal(health.summary.duplicatesCount, 1)
  assert.equal(health.summary.lowConfidenceCount, 2)
  assert.equal(health.summary.highFpRulesCount, 1)
  assert.equal(health.duplicates[0].pattern, '看竹叶')
  assert.equal(health.ruleStats[0].rule, 'keyword.ac')
  assert.equal(health.ruleStats[0].status, 'danger')
  assert.equal(health.strategyTelemetry.veteranShieldCount, 1)
  assert.equal(health.strategyTelemetry.personalChatHitCount, 1)
  assert.equal(health.strategyTelemetry.voteTimeoutTotal, 2)
  assert.equal(health.strategyTelemetry.voteTimeoutZeroCount, 1)
  assert.equal(health.strategyTelemetry.voteTimeoutZeroRate, 0.5)
  assert.equal(health.storageHealth.status, 'ok')
  assert.equal(health.storageHealth.files.length, 6)

  const wlOnly = summarizeWordlists({ keyword_patterns: [] })
  assert.equal(wlOnly.counts.totalKeywords, 0)
})

test('RuleHealthPane 挂载进 RulesView 且遵循 Token 与三态规范', () => {
  const rulesView = read('src/modules/rules/RulesView.vue')
  const pane = read('src/modules/rules/RuleHealthPane.vue')
  assert.match(rulesView, /import RuleHealthPane from '\.\/RuleHealthPane\.vue'/)
  assert.match(rulesView, /value: 'health', label: '健康度与盘点'/)
  assert.match(pane, /api\.rulesHealth/)
  assert.match(pane, /api\.rulesForwardSamples/)
  assert.match(pane, /downgradePattern/)
  assert.match(pane, /removePattern/)
  assert.match(pane, /submitQuickAdd/)
  assert.match(pane, /StateBlock/)
  assert.match(pane, /useRequestGuard/)
  assert.doesNotMatch(pane, /#[0-9a-fA-F]{6}\b/)
})

test('parseForwardPassSamples：解析 24h 被放行转发日志并截断', () => {
  const log = [
    'Nov 27 10:24:55 tg-bot[428517]: 2026/11/27 10:24:55.921802 [转发] 🔥SJZ-霸王龙(7070314910) in 北京 放行 | ✨✨✨✨✨',
    'Nov 27 10:25:00 tg-bot[428517]: 2026/11/27 10:25:00.100000 [评分审核] 普通日志忽略',
  ].join('\n')
  const samples = parseForwardPassSamples(log, 10)
  assert.equal(samples.length, 1)
  assert.equal(samples[0].group, '北京')
  assert.match(samples[0].sender, /SJZ-霸王龙/)
  assert.equal(samples[0].text, '✨✨✨✨✨')
})

test('inspectDirectBanRisk (C30)：识别日常词/口癖脏话与 ≤2 字超短直封词', () => {
  assert.match(inspectDirectBanRisk('附近', 0.85) || '', /日常词\/口癖脏话/)
  assert.match(inspectDirectBanRisk('鸡巴', 0.95) || '', /日常词\/口癖脏话/)
  assert.match(inspectDirectBanRisk('jb', 0.85) || '', /日常词\/口癖脏话/)
  assert.match(inspectDirectBanRisk('刷单', 0.95) || '', /超短直封词/)
  assert.equal(inspectDirectBanRisk('附近', 0.6), null)
  assert.equal(inspectDirectBanRisk('开元棋牌首存', 0.9), null)
})

test('buildRuleHealth：词表不可读（非 ENOENT）显式给出 dataWarnings，缺文件则无告警', () => {
  const missing = fs.mkdtempSync(path.join(os.tmpdir(), 'rh-missing-'))
  assert.deepEqual(buildRuleHealth({ dataDir: missing }).dataWarnings, [{ file: 'word_hits.json', code: 'ENOENT' }])
  const broken = fs.mkdtempSync(path.join(os.tmpdir(), 'rh-broken-'))
  fs.mkdirSync(path.join(broken, 'wordlists.json')) // EISDIR 模拟权限/IO 读取失败
  const warnings = buildRuleHealth({ dataDir: broken }).dataWarnings.filter(warning => warning.file === 'wordlists.json')
  assert.equal(warnings.length, 1)
  assert.equal(warnings[0].file, 'wordlists.json')
})
