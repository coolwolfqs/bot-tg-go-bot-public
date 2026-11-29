<template>
  <div class="vi-page calibration-page">
    <SegmentedTabs v-model="tab" :items="tabs" aria-label="接入与调优功能切换" />

    <SetupWizardPane v-if="tab === 'setup'" />

    <section v-else class="card">
      <div class="card-head">
        <div class="section-heading">
          <span class="section-icon"><el-icon><DataAnalysis /></el-icon></span>
          <div>
            <b>MECE 观察标注调优台</b>
            <small>快捷键：J/K 切换行，A 广告，N 正常，U 存疑；支持 7–14 天观察校准与历史处置评估。</small>
          </div>
        </div>
        <div class="head-actions">
          <el-select v-model="selectedChatId" size="small" placeholder="全部托管群" clearable style="width: 170px" @change="reloadAll">
            <el-option v-for="g in groups" :key="g.chatId" :label="g.name || String(g.chatId)" :value="String(g.chatId)" />
          </el-select>
          <el-button size="small" @click="startCycle(7)">发起 7 天观察</el-button>
          <el-button size="small" @click="startCycle(14)">发起 14 天观察</el-button>
          <el-button size="small" type="primary" :loading="replaying" @click="runReplay">评估历史处置</el-button>
        </div>
      </div>

      <div class="card-body">
        <el-alert v-if="notice" :title="notice" :type="noticeType" :closable="true" show-icon style="margin-bottom: 12px" @close="notice = ''" />

        <div class="kpi-grid" v-if="report">
          <div class="kpi-tile">
            <div class="kpi-row">
              <div>
                <span class="kpi-label">已标注 / 总样本</span>
                <b class="kpi-val">{{ report.labeledCount }} / {{ report.totalSamples }}</b>
              </div>
              <el-tag size="small" type="info" effect="plain">{{ labelPct }}%</el-tag>
            </div>
            <SegmentBar :segments="labelSegments" :height="5" />
          </div>

          <div class="kpi-tile kpi-gauge">
            <RingGauge :value="Math.round((report.adRecall || 0) * 100)" :tone="report.adRecall >= 0.9 ? 'ok' : 'warn'" :size="42" :stroke-width="4" />
            <div class="kpi-col">
              <span class="kpi-label">标注样本广告召回率</span>
              <b class="kpi-val">{{ report.adCount ? pct(report.adRecall) : "—" }}</b>
              <small class="muted">广告 {{ report.adCount }} 条 · CI {{ report.adCount ? ciText(report.adRecallCI) : "—" }}<span v-if="report.adLowSample"> · 样本不足</span></small>
            </div>
          </div>

          <div class="kpi-tile kpi-gauge">
            <RingGauge :value="Math.round((report.normalFPRate || 0) * 100)" :tone="report.normalFPRate <= 0.01 ? 'ok' : 'danger'" :size="42" :stroke-width="4" />
            <div class="kpi-col">
              <span class="kpi-label">标注样本正常误伤率</span>
              <b class="kpi-val">{{ report.normalCount ? pct(report.normalFPRate) : "—" }}</b>
              <small class="muted">正常 {{ report.normalCount }} 条 · CI {{ report.normalCount ? ciText(report.normalFPCI) : "—" }}<span v-if="report.normalLowSample"> · 样本不足</span></small>
            </div>
          </div>

          <div class="kpi-tile">
            <span class="kpi-label">降级误封护栏</span>
            <b class="kpi-val" :class="report.degradedToRestrict === 0 ? 'tone-ok' : 'tone-bad'">
              {{ report.degradedToRestrict === 0 ? '0 · 安全' : report.degradedToRestrict + ' · 告警' }}
            </b>
            <small class="muted">模型异常绝不升级自动封禁</small>
          </div>

          <div class="kpi-tile" v-if="replayResult">
            <span class="kpi-label">历史处置评估</span>
            <el-tag :type="replayResult.historicalStatus === 'within_thresholds' ? 'success' : 'warning'" effect="light" size="small" style="width: fit-content">
              {{ historyAssessmentText }}
            </el-tag>
            <small class="muted">正常 {{ replayResult.normalCount }}/{{ replayResult.minNormals }} · 广告 {{ replayResult.adCount }}/{{ replayResult.minAds }}</small>
          </div>
        </div>

        <template v-if="tab === 'samples'">
          <div class="toolbar-row">
            <el-select v-model="stratum" size="small" placeholder="全部分层" clearable style="width: 160px" @change="loadSamples">
              <el-option label="放行 · 高风险" value="allow_risky" />
              <el-option label="放行 · 随机" value="allow_random" />
              <el-option label="放行 · 历史样本" value="allow_legacy" />
              <el-option label="处置 · 封禁/限制" value="decision_restrict" />
              <el-option label="处置 · 仅警告" value="decision_warn" />
              <el-option label="用户申诉" value="appeal" />
            </el-select>
            <el-checkbox v-model="unlabeledOnly" size="small" @change="loadSamples">仅看未标注</el-checkbox>
            <el-button size="small" text :loading="loading" @click="loadSamples"><el-icon><Refresh /></el-icon>刷新</el-button>
          </div>

          <el-table
            class="vi-table"
            :data="samples"
            size="small"
            stripe
            highlight-current-row
            :row-class-name="rowClassName"
            @row-click="onRowClick"
          >
            <el-table-column label="时间 / 群" width="145">
              <template #default="{ row }">
                <div>{{ (row.at || '').slice(5, 19).replace('T', ' ') }}</div>
                <small class="muted vi-mono">{{ row.chatId }}</small>
              </template>
            </el-table-column>
            <el-table-column label="分层 / 规则 (MECE)" width="195">
              <template #default="{ row }">
                <div><el-tag size="small" effect="plain">{{ row.stratum }}</el-tag></div>
                <small class="muted">{{ row.ruleId || '-' }} · {{ row.meceDim }}</small>
              </template>
            </el-table-column>
            <el-table-column label="消息摘录" min-width="240">
              <template #default="{ row }">
                <span class="excerpt-text">{{ row.contextSnapshot?.textExcerpt || row.outcome || '-' }}</span>
              </template>
            </el-table-column>
            <el-table-column label="标注" width="84" align="center">
              <template #default="{ row }">
                <el-tag size="small" :type="labelTagType(row.humanLabel)" effect="light">{{ labelText(row.humanLabel) }}</el-tag>
              </template>
            </el-table-column>
            <el-table-column label="快捷操作" width="215" align="right">
              <template #default="{ row, $index }">
                <el-button-group size="small">
                  <el-button :type="row.humanLabel === 'ad' ? 'danger' : ''" @click.stop="selectedIdx = $index; labelSample(row, 'ad')">广告(A)</el-button>
                  <el-button :type="row.humanLabel === 'normal' ? 'success' : ''" @click.stop="selectedIdx = $index; labelSample(row, 'normal')">正常(N)</el-button>
                  <el-button :type="row.humanLabel === 'insufficient' ? 'warning' : ''" @click.stop="selectedIdx = $index; labelSample(row, 'insufficient')">存疑(U)</el-button>
                </el-button-group>
              </template>
            </el-table-column>
          </el-table>
        </template>

        <div v-else-if="tab === 'mece' && report">
          <el-table class="vi-table" :data="report.meceDimensions || []" size="small" stripe>
            <el-table-column prop="dimension" label="MECE 维度" width="140" />
            <el-table-column prop="total" label="已标注" width="90" align="center" />
            <el-table-column prop="adCaught" label="广告命中" width="100" align="center" />
            <el-table-column prop="adMissed" label="广告漏放" width="100" align="center" />
            <el-table-column prop="normalFp" label="正常误伤 (FP)" width="120" align="center" />
            <el-table-column label="命中 / 漏放 / 误伤分布" min-width="180">
              <template #default="{ row }">
                <SegmentBar :segments="meceSegments(row)" :height="6" />
              </template>
            </el-table-column>
          </el-table>

          <el-table v-if="trend.length" class="vi-table" :data="trend" size="small" stripe style="margin-top: 14px">
            <el-table-column prop="date" label="日期（含冷归档）" width="145" />
            <el-table-column prop="restrict" label="封禁/限制" width="100" align="center" />
            <el-table-column prop="warn" label="警告" width="90" align="center" />
            <el-table-column prop="vote" label="投票" width="90" align="center" />
            <el-table-column prop="allows" label="放行记录" width="100" align="center" />
            <el-table-column prop="appeals" label="申诉" width="90" align="center" />
            <el-table-column prop="burstShields" label="爆发护盾" width="100" align="center" />
          </el-table>
        </div>

        <el-table v-else-if="tab === 'cycles'" class="vi-table" :data="cycles" size="small" stripe>
          <el-table-column prop="id" label="周期 ID" width="160" />
          <el-table-column label="群组" min-width="140"><template #default="{ row }">{{ row.groupName || row.chatId || '全部' }}</template></el-table-column>
          <el-table-column label="天数" width="90" align="center"><template #default="{ row }">{{ row.days }} 天</template></el-table-column>
          <el-table-column prop="reason" label="原因" width="160" />
          <el-table-column label="状态" width="100" align="center"><template #default="{ row }"><el-tag size="small" type="success" effect="plain">{{ row.status }}</el-tag></template></el-table-column>
          <el-table-column label="起止时间" width="210"><template #default="{ row }">{{ (row.startedAt || '').slice(0, 10) }} ~ {{ (row.endsAt || '').slice(0, 10) }}</template></el-table-column>
        </el-table>

        <div v-else-if="tab === 'policy'" class="policy-stack">
          <el-table class="vi-table" :data="presets" size="small" stripe>
            <el-table-column prop="name" label="场景模板" width="160" />
            <el-table-column prop="target" label="适用群组" width="220" />
            <el-table-column prop="description" label="策略说明" min-width="240" />
            <el-table-column label="单群灰度" width="140" align="right">
              <template #default="{ row }">
                <el-button size="small" type="primary" plain :disabled="!selectedChatId" @click="applyCanary(row.id)">
                  灰度到当前群
                </el-button>
              </template>
            </el-table-column>
          </el-table>
          <el-table class="vi-table" :data="snapshots" size="small" stripe style="margin-top: 14px">
            <el-table-column prop="id" label="快照 ID" width="170" />
            <el-table-column prop="reason" label="变更原因" min-width="200" />
            <el-table-column label="创建时间" width="180"><template #default="{ row }">{{ (row.createdAt || '').slice(0, 19).replace('T', ' ') }}</template></el-table-column>
            <el-table-column label="回滚" width="120" align="right">
              <template #default="{ row }">
                <el-button size="small" type="warning" plain @click="rollbackSnap(row.id)">一键回滚</el-button>
              </template>
            </el-table-column>
          </el-table>
        </div>

        <div v-else-if="tab === 'alerts'" class="alert-form">
          <div class="alert-row">
            <el-switch v-model="alertCfg.enabled" active-text="启用 Webhook 主动告警" />
          </div>
          <el-input v-model="alertCfg.webhookUrl" size="small" placeholder="飞书 / 企微 / 钉钉 / Slack / 自定义 Webhook URL" />
          <div class="alert-row">
            <el-checkbox v-model="alertCfg.onBurstShield" size="small">团伙爆发护盾激活</el-checkbox>
            <el-checkbox v-model="alertCfg.onAiDegraded" size="small">模型超时/熔断降级</el-checkbox>
            <el-checkbox v-model="alertCfg.onQueueBacklog" size="small">审核队列拒绝/超时积压</el-checkbox>
          </div>
          <div class="alert-row">
            <el-button size="small" type="primary" @click="saveAlerts">保存告警配置</el-button>
            <el-button size="small" @click="testAlerts">发送测试告警</el-button>
          </div>
        </div>
      </div>
    </section>
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { DataAnalysis, Refresh } from '@element-plus/icons-vue'
import { api } from '../../api'
import SegmentedTabs from '../../components/SegmentedTabs.vue'
import RingGauge from '../../components/viz/RingGauge.vue'
import SegmentBar from '../../components/viz/SegmentBar.vue'
import SetupWizardPane from '../system/SetupWizardPane.vue'

const route = useRoute()
const router = useRouter()

const validTabs = ['setup', 'samples', 'mece', 'cycles', 'policy', 'alerts']
const normalizeTab = (v) => (validTabs.includes(v) ? v : 'samples')

const tab = ref(normalizeTab(route.query.tab))
const loading = ref(false)
const replaying = ref(false)
const groups = ref([])
const selectedChatId = ref('')
const stratum = ref('')
const unlabeledOnly = ref(false)
const samples = ref([])
const selectedIdx = ref(0)
const report = ref(null)
const cycles = ref([])
const presets = ref([])
const snapshots = ref([])
const trend = ref([])
const alertCfg = ref({ enabled: false, webhookUrl: '', onBurstShield: true, onAiDegraded: true, onQueueBacklog: true })
const replayResult = ref(null)
const notice = ref('')
const noticeType = ref('info')

const tabs = computed(() => [
  { value: 'setup', label: '接入向导' },
  { value: 'samples', label: `待标注样本 (${samples.value.length})` },
  { value: 'mece', label: 'MECE 5 维归因' },
  { value: 'cycles', label: `观察周期 (${cycles.value.length})` },
  { value: 'policy', label: '策略灰度与回滚' },
  { value: 'alerts', label: '主动告警' },
])

const labelPct = computed(() => {
  const total = report.value?.totalSamples || 0
  return total ? Math.round(((report.value?.labeledCount || 0) / total) * 100) : 0
})
const labelSegments = computed(() => [
  { value: report.value?.adCount || 0, color: 'var(--vi-danger)' },
  { value: report.value?.normalCount || 0, color: 'var(--vi-success)' },
  { value: Math.max(0, (report.value?.totalSamples || 0) - (report.value?.labeledCount || 0)), color: 'var(--vi-border-strong)' },
])
const meceSegments = (row) => [
  { value: row.adCaught || 0, color: 'var(--vi-success)' },
  { value: row.adMissed || 0, color: 'var(--vi-warning)' },
  { value: row.normalFp || 0, color: 'var(--vi-danger)' },
]

watch(() => route.query.tab, (v) => { if (v) tab.value = normalizeTab(v) })
watch(tab, (v) => { if (route.query.tab !== v) router.replace({ path: '/calibration', query: { tab: v } }) })

const pct = (v) => `${((Number(v) || 0) * 100).toFixed(1)}%`
const ciText = (ci) => Array.isArray(ci) && ci.length === 2 ? `${pct(ci[0])}–${pct(ci[1])}` : '-'
const labelText = (l) => ({ ad: '广告', normal: '正常', insufficient: '存疑' }[l] || '未标')
const labelTagType = (l) => ({ ad: 'danger', normal: 'success', insufficient: 'warning' }[l] || 'info')
const rowClassName = ({ rowIndex }) => (rowIndex === selectedIdx.value ? 'is-selected-row' : '')
const onRowClick = (row) => {
  const idx = samples.value.findIndex(x => x.sampleId === row.sampleId)
  if (idx >= 0) selectedIdx.value = idx
}

async function loadGroups() {
  const res = await api('/api/groups/discover')
  groups.value = res?.groups || []
}
async function loadSamples() {
  loading.value = true
  try {
    const qs = new URLSearchParams({ limit: '60' })
    if (selectedChatId.value) qs.set('chatId', selectedChatId.value)
    if (stratum.value) qs.set('stratum', stratum.value)
    if (unlabeledOnly.value) qs.set('unlabeledOnly', 'true')
    const res = await api(`/api/calibration/samples?${qs.toString()}`)
    samples.value = res?.samples || []
    selectedIdx.value = 0
  } finally {
    loading.value = false
  }
}
async function loadReport() {
  const qs = selectedChatId.value ? `?chatId=${encodeURIComponent(selectedChatId.value)}` : ''
  report.value = await api(`/api/calibration/report${qs}`)
}
async function loadCycles() {
  const res = await api('/api/calibration/cycles')
  cycles.value = res?.cycles || []
}
async function labelSample(s, label) {
  await api(`/api/calibration/samples/${encodeURIComponent(s.sampleId)}/label`, {
    method: 'POST',
    body: { chatId: s.chatId, label, meceDim: s.meceDim, reviewer: 'console-admin' },
  })
  s.humanLabel = label
  noticeType.value = 'success'
  notice.value = `已标注样本 ${s.sampleId.slice(-8)} 为「${labelText(label)}」`
  if (selectedIdx.value < samples.value.length - 1) selectedIdx.value += 1
  await loadReport()
}
async function startCycle(days) {
  const c = await api('/api/calibration/cycles', {
    method: 'POST',
    body: { chatId: Number(selectedChatId.value || 0), days, reason: 'console_calibration' },
  })
  noticeType.value = 'success'
  notice.value = `已发起 ${days} 天观察校准周期（${c?.id || 'ok'}）`
  await loadCycles()
  tab.value = 'cycles'
}
const historyAssessmentText = computed(() => ({
  insufficient_samples: '样本不足，阻止放行',
  within_thresholds: '历史指标达标，仍需候选策略验证',
  outside_thresholds: '历史指标超限',
})[replayResult.value?.historicalStatus] || '历史评估状态不可用')

async function runReplay() {
  replaying.value = true
  try {
    replayResult.value = await api('/api/calibration/replay', {
      method: 'POST',
      body: { chatId: Number(selectedChatId.value || 0), maxRestrictFp: 0.01, maxWarnFp: 0.05 },
    })
    noticeType.value = replayResult.value?.historicalStatus === 'within_thresholds' ? 'success' : 'warning'
    notice.value = historyAssessmentText.value
  } finally {
    replaying.value = false
  }
}
async function loadPolicy() {
  const [p, s] = await Promise.all([api('/api/policy/presets'), api('/api/policy/snapshots')])
  presets.value = p?.presets || []
  snapshots.value = s?.snapshots || []
}
async function applyCanary(presetId) {
  if (!selectedChatId.value) return
  const res = await api('/api/policy/canary/apply', {
    method: 'POST',
    body: { chatId: Number(selectedChatId.value), presetId },
  })
  noticeType.value = 'success'
  notice.value = `已单群灰度应用模板 ${presetId}（回滚快照：${res?.snapshotId || 'ok'}）`
  await loadPolicy()
}
async function rollbackSnap(id) {
  await api(`/api/policy/snapshots/${encodeURIComponent(id)}/rollback`, { method: 'POST' })
  noticeType.value = 'warning'
  notice.value = `已回滚至快照 ${id}`
  await loadPolicy()
}
async function loadAlerts() {
  const res = await api('/api/alerts/channels')
  if (res && typeof res === 'object') alertCfg.value = { ...alertCfg.value, ...res }
}
async function saveAlerts() {
  await api('/api/alerts/channels', { method: 'PUT', body: alertCfg.value })
  noticeType.value = 'success'
  notice.value = '主动告警配置已保存'
}
async function testAlerts() {
  try {
    await api('/api/alerts/test', { method: 'POST', body: { webhookUrl: alertCfg.value.webhookUrl } })
    noticeType.value = 'success'
    notice.value = '测试告警发送成功'
  } catch (e) {
    noticeType.value = 'error'
    notice.value = e?.message || '测试告警发送失败'
  }
}
async function loadTrend() {
  const qs = new URLSearchParams({ days: '7' })
  if (selectedChatId.value) qs.set('chatId', selectedChatId.value)
  const res = await api(`/api/moderation/history-trend?${qs.toString()}`)
  trend.value = res?.series || []
}
async function reloadAll() {
  await Promise.all([loadSamples(), loadReport(), loadCycles(), loadPolicy(), loadAlerts(), loadTrend()])
}
function onKeydown(e) {
  if (tab.value !== 'samples' || !samples.value.length) return
  if (['INPUT', 'TEXTAREA', 'SELECT'].includes(document.activeElement?.tagName)) return
  const key = e.key.toLowerCase()
  if (key === 'j') selectedIdx.value = Math.min(samples.value.length - 1, selectedIdx.value + 1)
  else if (key === 'k') selectedIdx.value = Math.max(0, selectedIdx.value - 1)
  else if (key === 'a') labelSample(samples.value[selectedIdx.value], 'ad')
  else if (key === 'n') labelSample(samples.value[selectedIdx.value], 'normal')
  else if (key === 'u') labelSample(samples.value[selectedIdx.value], 'insufficient')
}
onMounted(async () => {
  window.addEventListener('keydown', onKeydown)
  await loadGroups()
  await reloadAll()
})
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
</script>

<style scoped>
.calibration-page { display: flex; flex-direction: column; gap: 14px; }
.kpi-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 10px; margin-bottom: 14px; }
.kpi-tile {
  display: flex; flex-direction: column; gap: 6px; padding: 12px 14px;
  border-radius: var(--vi-radius-md, 10px); border: 1px solid var(--vi-border); background: var(--vi-surface-2);
}
.kpi-gauge { flex-direction: row; align-items: center; gap: 12px; }
.kpi-col { display: flex; flex-direction: column; gap: 2px; }
.kpi-row { display: flex; align-items: flex-start; justify-content: space-between; gap: 8px; }
.kpi-label { font-size: 12px; color: var(--vi-text-2); display: block; }
.kpi-val { font-size: 16px; color: var(--vi-text); }
.tone-ok { color: var(--vi-success); }
.tone-bad { color: var(--vi-danger); }
.toolbar-row { display: flex; align-items: center; gap: 10px; margin-bottom: 12px; flex-wrap: wrap; }
.excerpt-text { word-break: break-all; }
.muted { color: var(--vi-text-2); font-size: 12px; }
.alert-form { display: flex; flex-direction: column; gap: 12px; max-width: 560px; }
.alert-row { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
:deep(.is-selected-row td) { background: var(--vi-brand-soft) !important; }
</style>
