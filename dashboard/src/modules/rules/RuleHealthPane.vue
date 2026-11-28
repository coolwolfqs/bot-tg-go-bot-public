<template>
  <div class="rule-health-pane">
    <div class="health-bar">
      <div class="health-left">
        <span class="bar-label">盘点窗口</span>
        <el-radio-group v-model="range" size="small" aria-label="盘点窗口" @change="load">
          <el-radio-button v-for="item in RANGES" :key="item.key" :value="item.key">{{ item.label }}</el-radio-button>
        </el-radio-group>
      </div>
      <div class="health-actions">
        <el-button size="small" type="primary" plain @click="openQuickAdd('')">快速加词</el-button>
        <el-button size="small" plain @click="$emit('open-words')">完整词表</el-button>
        <el-button size="small" text :loading="loading" @click="loadAll"><el-icon><Refresh /></el-icon>刷新</el-button>
      </div>
    </div>

    <StateBlock v-if="loading && !data" state="loading" title="正在执行规则与词表健康度盘点" :rows="4" />
    <StateBlock v-else-if="error" state="error" :text="error" @retry="loadAll" />
    <StateBlock v-else-if="!data" state="empty" title="暂无规则健康度数据" />

    <template v-else>
      <el-alert v-for="warning in data.dataWarnings" :key="warning.file" type="warning" :closable="false" :title="`无法读取 ${warning.file}（${warning.code}）`" />
      <section class="kpi-grid health-kpis" aria-label="规则健康度指标">
        <article v-for="item in kpis" :key="item.label" class="kpi-card" :data-tone="item.tone || undefined">
          <div class="kpi-top">
            <span class="kpi-label-wrap">
              <span class="kpi-badge-icon" :style="{ color: item.color }"><el-icon><component :is="item.icon" /></el-icon></span>
              <span>{{ item.label }}</span>
            </span>
            <span v-if="item.pill" class="kpi-pill" :class="item.pillTone">{{ item.pill }}</span>
          </div>
          <div class="kpi-main"><strong>{{ item.value }}</strong></div>
          <small>{{ item.note }}</small>
        </article>
      </section>

      <section class="health-grid">
        <article class="card panel">
          <div class="card-head">
            <div class="section-heading">
              <span class="section-icon"><el-icon><Grid /></el-icon></span>
              <div><b>词表业务分层分布</b><small>招嫖 / 赌博 / 灰产外挂 / 引流精细分层</small></div>
            </div>
            <span class="count-badge"><b>{{ fmtInt(summary.totalKeywords) }}</b> 条词条</span>
          </div>
          <div class="bar-list">
            <div v-for="row in taxonomyRows" :key="row.key" class="vi-bar-row">
              <span class="vi-bar-label">{{ row.label }}<small>{{ row.key }} · ad {{ row.adCount }} / porn {{ row.pornCount }}</small></span>
              <div class="vi-bar-track"><i :class="`tone-${row.tone}`" :style="{ width: row.width }"></i></div>
              <b class="vi-bar-value">{{ fmtInt(row.count) }}</b>
              <span class="vi-bar-ratio">{{ fmtPercent(row.ratio) }}</span>
            </div>
          </div>

          <div class="tier-section">
            <div class="tier-head">置信度分档分布</div>
            <div class="tier-chips">
              <span v-for="tier in confidenceTiers" :key="tier.key" class="tier-chip">
                <span>{{ tier.label }}</span>
                <b>{{ fmtInt(tier.count) }}</b>
              </span>
            </div>
          </div>

          <div class="tier-section">
            <div class="tier-head">策略护栏成效（R158–R160）</div>
            <div class="tier-chips">
              <span class="tier-chip">
                <span>老群友护盾触发</span>
                <b>{{ fmtInt(strategyTelemetry.veteranShieldCount) }}</b>
              </span>
              <span class="tier-chip">
                <span>个人关联频道拦截</span>
                <b>{{ fmtInt(strategyTelemetry.personalChatHitCount) }}</b>
              </span>
              <span class="tier-chip">
                <span>投票 0 票超时</span>
                <b>{{ fmtInt(strategyTelemetry.voteTimeoutZeroCount) }} / {{ fmtInt(strategyTelemetry.voteTimeoutTotal) }} ({{ fmtPercent(strategyTelemetry.voteTimeoutZeroRate) }})</b>
              </span>
            </div>
          </div>

          <div v-if="storageHealth.files.length" class="tier-section">
            <div class="tier-head">数据存储健康（总计 {{ storageHealth.totalMb }} MB · {{ storageHealth.status === 'warn' ? '建议清理' : '正常' }}）</div>
            <div class="tier-chips">
              <span v-for="f in storageHealth.files" :key="f.file" class="tier-chip">
                <span>{{ f.label }}</span>
                <b>{{ f.mb }} MB</b>
              </span>
            </div>
          </div>
        </article>

        <article class="card panel">
          <div class="card-head">
            <div class="section-heading">
              <span class="section-icon"><el-icon><Warning /></el-icon></span>
              <div><b>规则处置与关联解封率</b><small>仅统计同一窗口内能关联到原始处置的解封</small></div>
            </div>
            <span v-if="summary.highFpRulesCount > 0" class="fp-warn-badge">解封偏高 {{ summary.highFpRulesCount }} 条</span>
            <span v-else class="count-badge"><b>正常</b></span>
          </div>
          <StateBlock v-if="!ruleStats.length" state="empty" compact title="所选窗口内暂无规则处置记录" />
          <div v-else class="vi-table-scroll">
            <el-table class="vi-table" :data="ruleStats" size="small">
              <el-table-column label="规则" min-width="150">
                <template #default="{ row }">
                  <div class="identity"><b>{{ row.label }}</b><small>{{ row.rule }}</small></div>
                </template>
              </el-table-column>
              <el-table-column label="处置" width="74" align="right">
                <template #default="{ row }"><span class="vi-mono">{{ fmtInt(row.hits) }}</span></template>
              </el-table-column>
              <el-table-column label="解封" width="66" align="right">
                <template #default="{ row }"><span class="vi-mono">{{ fmtInt(row.grantedCount) }}</span></template>
              </el-table-column>
              <el-table-column label="解封率" width="80" align="right">
                <template #default="{ row }"><span class="vi-mono">{{ fmtPercent(row.unbanRate) }}</span></template>
              </el-table-column>
              <el-table-column label="状态" width="86">
                <template #default="{ row }">
                  <span class="vi-status-pill" :class="row.status === 'danger' ? 'is-danger' : row.status === 'warn' ? 'is-warning' : 'is-success'">
                    <i aria-hidden="true"></i>{{ row.status === 'danger' ? '解封偏高' : row.status === 'warn' ? '关注' : '正常' }}
                  </span>
                </template>
              </el-table-column>
            </el-table>
          </div>
        </article>
      </section>

      <section v-if="highRiskDirectBanCandidates.length" class="card panel">
        <div class="card-head">
          <div class="section-heading">
            <span class="section-icon"><el-icon><Warning /></el-icon></span>
            <div><b>高误伤风险直封词预警</b><small>置信度 ≥ 0.85 且属于日常/口癖词或 ≤2 字超短词，建议降权到复核档或下线</small></div>
          </div>
          <span class="fp-warn-badge">风险词 {{ fmtInt(highRiskDirectBanCandidates.length) }} 条</span>
        </div>
        <div class="vi-table-scroll">
          <el-table class="vi-table" :data="highRiskDirectBanCandidates" size="small" max-height="260">
            <el-table-column label="词条" min-width="110">
              <template #default="{ row }"><span class="vi-mono">{{ row.pattern }}</span></template>
            </el-table-column>
            <el-table-column label="置信度" width="84" align="right">
              <template #default="{ row }"><span class="vi-mono">{{ Number(row.confidence || 0).toFixed(2) }}</span></template>
            </el-table-column>
            <el-table-column label="风险原因" min-width="200">
              <template #default="{ row }"><span class="muted">{{ row.reason }}</span></template>
            </el-table-column>
            <el-table-column label="一键治理" width="126" align="right">
              <template #default="{ row }">
                <el-button size="small" link type="warning" :disabled="mutating" @click="downgradePattern(row.pattern)">降权</el-button>
                <el-button size="small" link type="danger" :disabled="mutating" @click="removePattern(row.pattern)">删除</el-button>
              </template>
            </el-table-column>
          </el-table>
        </div>
      </section>

      <section v-if="topHitPatterns.length" class="card panel">
        <div class="card-head">
          <div class="section-heading">
            <span class="section-icon"><el-icon><DataLine /></el-icon></span>
            <div><b>留存累计命中词条 Top {{ topHitPatterns.length }}</b><small>覆盖期未知，按留存累计次数排序</small></div>
          </div>
          <span class="count-badge">留存记录未见命中候选 <b>{{ fmtInt(zeroHitCandidates.length) }}</b></span>
        </div>
        <div class="candidate-chips">
          <span v-for="item in topHitPatterns" :key="item.pattern" class="candidate-chip">
            <b>{{ item.pattern }}</b>
            <small>命中 {{ fmtInt(item.hits) }} 次</small>
            <el-button size="small" link type="warning" :disabled="mutating" @click="downgradePattern(item.pattern)">降权</el-button>
          </span>
        </div>
      </section>

      <section class="health-grid">
        <article class="card panel">
          <div class="card-head">
            <div class="section-heading">
              <span class="section-icon"><el-icon><CircleCheck /></el-icon></span>
              <div><b>一键词表体检治理</b><small>未归类（other）与低置信（< 0.60）词条可一键降权或下线</small></div>
            </div>
            <span class="count-badge">重复 <b>{{ fmtInt(summary.duplicatesCount) }}</b> · 未归类 <b>{{ fmtInt(unclassifiedCandidates.length) }}</b></span>
          </div>
          <div v-if="duplicates.length" class="dup-alert">
            <el-alert type="warning" :closable="false" show-icon :title="`检测到 ${duplicates.length} 条重复词条`">
              <template #default>{{ duplicates.map(d => `${d.pattern} (×${d.count})`).join('、') }}</template>
            </el-alert>
          </div>
          <StateBlock v-if="!cleanupRows.length" state="empty" compact title="当前无待清理词条" />
          <div v-else class="vi-table-scroll">
            <el-table class="vi-table" :data="cleanupRows" size="small" max-height="280">
              <el-table-column label="词条" min-width="130">
                <template #default="{ row }"><span class="vi-mono">{{ row.pattern }}</span></template>
              </el-table-column>
              <el-table-column label="分层 / 置信" width="118">
                <template #default="{ row }"><span class="muted">{{ row.tag }} · {{ row.confidence.toFixed(2) }}</span></template>
              </el-table-column>
              <el-table-column label="一键治理" width="118" align="right">
                <template #default="{ row }">
                  <el-button size="small" link type="warning" :disabled="mutating || row.confidence <= 0.5" @click="downgradePattern(row.pattern)">降权</el-button>
                  <el-button size="small" link type="danger" :disabled="mutating" @click="removePattern(row.pattern)">删除</el-button>
                </template>
              </el-table-column>
            </el-table>
          </div>
        </article>

        <article class="card panel">
          <div class="card-head">
            <div class="section-heading">
              <span class="section-icon"><el-icon><DataLine /></el-icon></span>
              <div><b>近 24h 被放行转发抽检</b><small>排查新型漏网广告转发，支持一键加词拦截</small></div>
            </div>
            <span class="count-badge"><b>{{ fmtInt(forwardSamples.length) }}</b> 条样本</span>
          </div>
          <StateBlock v-if="!forwardSamples.length" state="empty" compact title="近 24h 暂无被放行转发样本" />
          <div v-else class="vi-table-scroll">
            <el-table class="vi-table" :data="forwardSamples" size="small" max-height="280">
              <el-table-column label="发送者 / 群组" min-width="140">
                <template #default="{ row }">
                  <div class="identity"><b>{{ row.sender }}</b><small>{{ row.time }} · {{ row.group }}</small></div>
                </template>
              </el-table-column>
              <el-table-column label="内容" min-width="110">
                <template #default="{ row }"><span class="muted">{{ row.text || '（空文本）' }}</span></template>
              </el-table-column>
              <el-table-column label="操作" width="82" align="right">
                <template #default="{ row }">
                  <el-button size="small" link type="primary" @click="openQuickAdd(suggestPattern(row))">加词</el-button>
                </template>
              </el-table-column>
            </el-table>
          </div>
        </article>
      </section>
    </template>

    <el-dialog v-model="addDialog.open" title="快速加入拦截词表" width="420px" destroy-on-close>
      <el-form label-width="82px" size="small">
        <el-form-item label="词条文本">
          <el-input v-model="addDialog.pattern" placeholder="输入高置信黑产词条或广告特征" clearable />
        </el-form-item>
        <el-form-item label="主分类">
          <el-radio-group v-model="addDialog.category">
            <el-radio value="ad">广告 (ad)</el-radio>
            <el-radio value="porn">色情 (porn)</el-radio>
          </el-radio-group>
        </el-form-item>
        <el-form-item label="业务分层">
          <el-select v-model="addDialog.tag" style="width: 100%">
            <el-option value="escort" label="招嫖 / 色情服务 (escort)" />
            <el-option value="gambling" label="赌博 / 盘口 (gambling)" />
            <el-option value="gray_market" label="灰产 / 外挂 / 发票 (gray_market)" />
            <el-option value="lead" label="引流 / 推广 (lead)" />
          </el-select>
        </el-form-item>
        <el-form-item label="置信度">
          <el-slider v-model="addDialog.confidence" :min="0.5" :max="0.98" :step="0.05" show-input />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button size="small" @click="addDialog.open = false">取消</el-button>
        <el-button size="small" type="primary" :loading="mutating" @click="submitQuickAdd">确认发布</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<script setup>
import { computed, onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { CircleCheck, DataLine, Grid, Refresh, Warning } from '@element-plus/icons-vue'
import { api } from '../../api'
import StateBlock from '../../components/StateBlock.vue'
import { useRequestGuard } from '../../composables/useRequestGuard'

defineEmits(['open-words'])

const RANGES = [
  { key: '24h', label: '24 小时' },
  { key: '7d', label: '7 天' },
  { key: '30d', label: '30 天' },
  { key: 'all', label: '全部' },
]

const range = ref('30d')
const loading = ref(false)
const mutating = ref(false)
const error = ref('')
const data = ref(null)
const forwardSamples = ref([])
const request = useRequestGuard()
const forwardRequest = useRequestGuard()

const addDialog = reactive({ open: false, pattern: '', category: 'ad', tag: 'gray_market', confidence: 0.85 })

async function load() {
  const selected = range.value
  const guard = request.begin()
  loading.value = true
  try {
    const payload = await api.rulesHealth({ range: selected })
    if (!guard.isCurrent() || range.value !== selected) return
    data.value = payload || null
    error.value = ''
  } catch (e) {
    if (!guard.isCurrent() || range.value !== selected) return
    error.value = e?.response?.data?.error || '规则健康度读取失败。'
    data.value = null
  } finally {
    if (guard.isCurrent() && range.value === selected) loading.value = false
  }
}

async function loadForwardSamples() {
  const guard = forwardRequest.begin()
  try {
    const res = await api.rulesForwardSamples()
    if (!guard.isCurrent()) return
    forwardSamples.value = Array.isArray(res?.samples) ? res.samples : []
  } catch {
    if (!guard.isCurrent()) return
    forwardSamples.value = []
  }
}

function loadAll() {
  load()
  loadForwardSamples()
}

function suggestPattern(row) {
  const cleanText = String(row?.text || '').replace(/[\p{Emoji_Presentation}\p{Extended_Pictographic}\s]+/gu, '').trim()
  if (cleanText.length >= 3) return cleanText.slice(0, 24)
  return String(row?.sender || '').replace(/\(\d+\)$/, '').trim().slice(0, 24)
}

function openQuickAdd(prefill = '') {
  addDialog.pattern = prefill
  addDialog.category = 'ad'
  addDialog.tag = 'gray_market'
  addDialog.confidence = 0.85
  addDialog.open = true
}

async function mutateWordlists(mutator, successMsg) {
  mutating.value = true
  try {
    const current = await api.wordlists()
    const next = {
      keyword_patterns: Array.isArray(current?.keyword_patterns) ? current.keyword_patterns.map(e => ({ ...e })) : [],
      short_sensitive: Array.isArray(current?.short_sensitive) ? [...current.short_sensitive] : [],
      fwd_probe_words: Array.isArray(current?.fwd_probe_words) ? [...current.fwd_probe_words] : [],
      known_probe_words: Array.isArray(current?.known_probe_words) ? [...current.known_probe_words] : [],
      expected_version: current?.version,
    }
    const changed = mutator(next)
    if (!changed) return false
    await api.saveWordlists(next)
    ElMessage.success(successMsg)
    await load()
    return true
  } catch (e) {
    ElMessage.error(e?.response?.data?.error || '词表更新失败')
    return false
  } finally {
    mutating.value = false
  }
}

async function downgradePattern(pattern) {
  await mutateWordlists(next => {
    let hit = false
    for (const item of next.keyword_patterns) {
      if (item.pattern === pattern) {
        item.confidence = Math.max(0.5, Math.round((Number(item.confidence || 0.8) - 0.15) * 100) / 100)
        hit = true
      }
    }
    if (!hit) ElMessage.warning(`词表中未找到「${pattern}」`)
    return hit
  }, `已将「${pattern}」置信度降权并热发布`)
}

async function removePattern(pattern) {
  try {
    await ElMessageBox.confirm(`确认从拦截词表删除「${pattern}」并立即热发布？`, '确认下线词条', { type: 'warning' })
  } catch {
    return
  }
  await mutateWordlists(next => {
    const before = next.keyword_patterns.length
    next.keyword_patterns = next.keyword_patterns.filter(item => item.pattern !== pattern)
    if (next.keyword_patterns.length === before) {
      ElMessage.warning(`词表中未找到「${pattern}」`)
      return false
    }
    return true
  }, `已下线词条「${pattern}」并热发布`)
}

async function submitQuickAdd() {
  const pattern = String(addDialog.pattern || '').trim()
  if (!pattern) {
    ElMessage.warning('请输入词条文本')
    return
  }
  const saved = await mutateWordlists(next => {
    if (next.keyword_patterns.some(item => item.pattern === pattern)) {
      ElMessage.warning(`词条「${pattern}」已存在`)
      return false
    }
    next.keyword_patterns.push({
      pattern,
      category: addDialog.category,
      confidence: Number(addDialog.confidence) || 0.85,
      tag: addDialog.tag,
    })
    return true
  }, `已添加词条「${pattern}」并热发布`)
  if (saved) addDialog.open = false
}

const summary = computed(() => data.value?.summary || {})
const ruleStats = computed(() => (Array.isArray(data.value?.ruleStats) ? data.value.ruleStats : []))
const confidenceTiers = computed(() => (Array.isArray(data.value?.confidenceTiers) ? data.value.confidenceTiers : []))
const duplicates = computed(() => (Array.isArray(data.value?.duplicates) ? data.value.duplicates : []))
const lowConfidenceCandidates = computed(() => (Array.isArray(data.value?.lowConfidenceCandidates) ? data.value.lowConfidenceCandidates : []))
const unclassifiedCandidates = computed(() => (Array.isArray(data.value?.unclassifiedCandidates) ? data.value.unclassifiedCandidates : []))
const highRiskDirectBanCandidates = computed(() => (Array.isArray(data.value?.highRiskDirectBanCandidates) ? data.value.highRiskDirectBanCandidates : []))
const strategyTelemetry = computed(() => data.value?.strategyTelemetry || { veteranShieldCount: 0, personalChatHitCount: 0, voteTimeoutTotal: 0, voteTimeoutZeroCount: 0, voteTimeoutZeroRate: 0 })
const storageHealth = computed(() => data.value?.storageHealth || { totalMb: 0, status: 'ok', files: [] })
const topHitPatterns = computed(() => (Array.isArray(data.value?.topHitPatterns) ? data.value.topHitPatterns : []))
const zeroHitCandidates = computed(() => (Array.isArray(data.value?.zeroHitCandidates) ? data.value.zeroHitCandidates : []))

const cleanupRows = computed(() => {
  const seen = new Set()
  const rows = []
  for (const item of [...unclassifiedCandidates.value, ...lowConfidenceCandidates.value]) {
    if (!item?.pattern || seen.has(item.pattern)) continue
    seen.add(item.pattern)
    rows.push(item)
  }
  return rows.slice(0, 40)
})

const taxonomyRows = computed(() => {
  const list = Array.isArray(data.value?.taxonomy) ? data.value.taxonomy : []
  const max = Math.max(1, ...list.map(i => Number(i.count) || 0))
  return list.map(i => ({ ...i, width: `${Math.max(i.count > 0 ? 4 : 0, (Number(i.count || 0) / max) * 100)}%` }))
})

const kpis = computed(() => {
  const s = summary.value
  return [
    { label: '关键词词表', value: fmtInt(s.totalKeywords), note: `短敏感 ${fmtInt(s.shortSensitive)} · 转发试探 ${fmtInt(s.fwdProbe)} · 已知试探 ${fmtInt(s.knownProbe)}`, color: 'var(--vi-brand)', icon: Grid, pill: '业务分层' },
    { label: '窗口处置总数', value: fmtInt(s.totalDecisions), note: `窗口内申诉解封 ${fmtInt(s.totalGrantedAppeals)} 次`, color: 'var(--vi-info)', icon: DataLine, pill: range.value },
    { label: '解封偏高规则', value: fmtInt(s.highFpRulesCount), note: s.highFpRulesCount > 0 ? '建议优先人工核查' : '暂无解封偏高预警', color: s.highFpRulesCount > 0 ? 'var(--vi-danger)' : 'var(--vi-success)', icon: Warning, pill: s.highFpRulesCount > 0 ? '需排查' : '健康', pillTone: s.highFpRulesCount > 0 ? 'danger' : 'ok', tone: s.highFpRulesCount > 0 ? 'danger' : '' },
    { label: '词表冗余 / 低置信', value: `${fmtInt(s.duplicatesCount)} / ${fmtInt(s.lowConfidenceCount)}`, note: '重复词条数 / <0.60 弱信号词条数', color: 'var(--vi-warning)', icon: CircleCheck, pill: s.duplicatesCount > 0 ? '有重复' : '无重复', pillTone: s.duplicatesCount > 0 ? 'warn' : 'ok' },
  ]
})

function fmtInt(v) { const n = Number(v); return Number.isFinite(n) ? n.toLocaleString('zh-CN') : '—' }
function fmtPercent(v) { const n = Number(v); return Number.isFinite(n) ? `${(n * 100).toFixed(n >= 0.1 ? 0 : 1)}%` : '—' }

onMounted(loadAll)
</script>

<style scoped>
.rule-health-pane { display: grid; gap: 12px; }
.health-bar { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; }
.health-left, .health-actions { display: inline-flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.bar-label { font-size: 12px; color: var(--vi-text-3); }
.health-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; align-items: stretch; }
.bar-list { display: grid; gap: 8px; padding: 10px 16px 12px; }
.tier-section { padding: 10px 16px 14px; border-top: 1px dashed var(--vi-border); display: grid; gap: 8px; }
.tier-head { font-size: 11px; font-weight: 600; color: var(--vi-text-3); }
.tier-chips, .candidate-chips { display: flex; flex-wrap: wrap; gap: 8px; }
.candidate-chips { padding: 10px 16px 14px; }
.tier-chip, .candidate-chip {
  display: inline-flex; align-items: center; gap: 6px; padding: 4px 10px; border-radius: 999px;
  background: var(--vi-seg-bg); border: 1px solid var(--vi-border); font-size: 12px; color: var(--vi-text-2);
}
.tier-chip b, .candidate-chip b { color: var(--vi-text); font-family: var(--vi-font-num); }
.candidate-chip small { color: var(--vi-text-3); font-size: 11px; }
.fp-warn-badge {
  font-size: 11px; font-weight: 600; padding: 2px 8px; border-radius: 999px;
  color: var(--vi-danger); background: var(--vi-danger-bg); border: 1px solid var(--vi-danger-border);
}
.dup-alert { padding: 10px 16px 0; }
@media (max-width: 1100px) {
  .health-grid { grid-template-columns: minmax(0, 1fr); }
}
</style>
