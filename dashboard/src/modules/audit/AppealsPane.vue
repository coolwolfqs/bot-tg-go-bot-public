<template>
  <div class="appeals-pane">
    <div class="range-bar">
      <div class="range-left">
        <span class="range-label">统计窗口</span>
        <el-radio-group v-model="range" size="small" aria-label="时间范围" @change="load">
          <el-radio-button v-for="item in RANGES" :key="item.key" :value="item.key">{{ item.label }}</el-radio-button>
        </el-radio-group>
      </div>
      <el-button size="small" text :loading="loading" @click="load"><el-icon><Refresh /></el-icon>刷新</el-button>
    </div>

    <el-alert v-if="data?.range?.truncated" type="warning" :closable="false" show-icon title="数据仅覆盖最近一段日志">
      <template #default>服务端日志读取有上限，更早的记录未纳入本次统计。</template>
    </el-alert>

    <el-alert v-if="data?.range?.coverageLimited" type="info" :closable="false" show-icon :title="`日志仅保留 ${fmtDay(data.range.dataFrom)} 之后的数据`">
      <template #default>所选范围（{{ rangeLabel }}）大于日志覆盖时，以下统计包含 {{ fmtDay(data.range.dataFrom) }} → {{ fmtDay(data.range.dataTo) }}。</template>
    </el-alert>

    <StateBlock v-if="loading && !hasData" state="loading" title="正在汇总申诉与处置数据" :rows="5" />
    <StateBlock v-else-if="error" state="error" :text="error" @retry="load" />
    <StateBlock v-else-if="!hasData" state="empty" title="所选时间段内没有数据" text="可切换更长的时间范围再查看。">
      <el-button size="small" @click="range = '30d'; load()">查看最近 30 天</el-button>
    </StateBlock>

    <template v-else>
      <section class="kpi-grid appeals-kpi" aria-label="申诉关键指标">
        <article v-for="item in kpiList" :key="item.label" class="kpi-card" :data-tone="item.tone || undefined">
          <div class="kpi-top">
            <span class="kpi-label-wrap">
              <span class="kpi-badge-icon" :style="{ color: item.color }"><el-icon><component :is="item.icon" /></el-icon></span>
              <span>{{ item.label }}</span>
            </span>
            <span v-if="item.pill" class="kpi-pill" :class="item.pillTone">{{ item.pill }}</span>
          </div>
          <div class="kpi-main">
            <strong :title="item.title || item.value">{{ item.value }}</strong>
            <Sparkline v-if="item.spark" :values="item.spark" :color="item.color" :width="84" :height="28" :label="`${item.label}趋势`" />
          </div>
          <small>{{ item.note }}</small>
          <span v-if="item.progress != null" class="kpi-track"><i :style="{ width: `${item.progress}%` }"></i></span>
        </article>
      </section>

      <section class="appeals-visual-grid">
        <article class="card panel funnel-panel">
          <div class="card-head">
            <div class="section-heading">
              <span class="section-icon"><el-icon><Filter /></el-icon></span>
              <div><b>申诉漏斗</b><small>以「发起申诉」为 100% 基准</small></div>
            </div>
            <span class="count-badge"><b>{{ funnelTotal }}</b> 次受理</span>
          </div>

          <div class="funnel" role="img" :aria-label="funnelAria">
            <div v-for="group in funnelGroups" :key="group.title" class="funnel-group">
              <div class="funnel-group-head">
                <span class="funnel-group-title">{{ group.title }}</span>
                <span v-if="group.badge" class="funnel-group-badge">{{ group.badge }}</span>
              </div>
              <div v-for="stage in group.stages" :key="stage.key" class="vi-bar-row">
                <span class="vi-bar-label">{{ stage.label }}<small v-if="stage.hint">{{ stage.hint }}</small></span>
                <div class="vi-bar-track" :class="{ 'is-overflow': stage.overflow }">
                  <i :class="`tone-${stage.tone}`" :style="{ width: barWidth(stage.value) }"></i>
                </div>
                <b class="vi-bar-value">{{ fmtInt(stage.value) }}</b>
                <span class="vi-bar-ratio" :class="{ 'is-over': stage.overflow }">{{ pct(stage.value) }}</span>
              </div>
            </div>
          </div>

          <div class="vi-note funnel-note">
            <el-icon><InfoFilled /></el-icon>
            <span>中间分支与结果为并列口径，同一申诉可能多次命中分支，不与结果累加。</span>
          </div>
        </article>

        <article class="card panel reasons-panel">
          <div class="card-head">
            <div class="section-heading">
              <span class="section-icon"><el-icon><Warning /></el-icon></span>
              <div><b>处置原因与关联解封率</b><small>仅统计同一窗口内能关联到原始处置的解封</small></div>
            </div>
            <div class="reasons-head-badges">
              <span v-if="highFpCount > 0" class="fp-alert-badge">解封偏高预警 {{ highFpCount }} 条</span>
              <span class="count-badge"><b>{{ reasonsTotal }}</b> 次处置</span>
            </div>
          </div>

          <StateBlock v-if="!reasonRows.length" state="empty" compact title="该范围没有处置记录" />
          <div v-else class="reason-bars" role="img" :aria-label="reasonsAria">
            <div v-for="row in reasonRows" :key="row.rule" class="vi-bar-row" :class="{ 'is-high-fp': row.highFalsePositive }">
              <span class="vi-bar-label" :title="row.rule">
                <span class="reason-title-line">
                  <span>{{ row.label }}</span>
                  <span v-if="row.grantedCount > 0" class="fp-pill" :class="row.highFalsePositive ? 'is-danger' : 'is-warn'">
                    {{ row.highFalsePositive ? '解封偏高 · ' : '' }}解封 {{ row.grantedCount }} ({{ fmtPercent(row.unbanRate) }})
                  </span>
                </span>
                <small>{{ row.rule }}</small>
              </span>
              <div class="vi-bar-track"><i :class="row.highFalsePositive ? 'reason-danger' : `reason-${row.tone}`" :style="{ width: row.width }"></i></div>
              <b class="vi-bar-value">{{ fmtInt(row.count) }}</b>
              <span class="vi-bar-ratio">{{ fmtPercent(row.ratio) }}</span>
            </div>
          </div>
        </article>
      </section>

      <section class="card panel trend-panel">
        <div class="card-head">
          <div class="section-heading">
            <span class="section-icon"><el-icon><TrendCharts /></el-icon></span>
            <div><b>申诉与处置趋势</b><small>{{ trendSubtitle }}</small></div>
          </div>
          <div class="chart-legend" role="group" aria-label="图例筛选">
            <button type="button" class="trend-chip" :aria-pressed="String(vis.received)" :class="{ 'is-inspecting': activeBucket && vis.received }" @click="toggleVis('received')">
              <i class="legend-received"></i><span>收到申诉</span><b>{{ fmtInt(activeBucket ? activeBucket.received : latestBucket.received) }}</b>
            </button>
            <button type="button" class="trend-chip" :aria-pressed="String(vis.granted)" :class="{ 'is-inspecting': activeBucket && vis.granted }" @click="toggleVis('granted')">
              <i class="legend-granted"></i><span>解封成功</span><b>{{ fmtInt(activeBucket ? activeBucket.granted : latestBucket.granted) }}</b>
            </button>
            <button type="button" class="trend-chip" :aria-pressed="String(vis.restricted)" :class="{ 'is-inspecting': activeBucket && vis.restricted }" @click="toggleVis('restricted')">
              <i class="legend-restricted"></i><span>禁言</span><b>{{ fmtInt(activeBucket ? activeBucket.restricted : latestBucket.restricted) }}</b>
            </button>
            <button type="button" class="trend-chip" :aria-pressed="String(vis.banned)" :class="{ 'is-inspecting': activeBucket && vis.banned }" @click="toggleVis('banned')">
              <i class="legend-banned"></i><span>封禁</span><b>{{ fmtInt(activeBucket ? activeBucket.banned : latestBucket.banned) }}</b>
            </button>
          </div>
        </div>

        <div ref="trendBox" class="trend-box" role="img" :aria-label="trendAria" @pointerleave="activeIndex = null">
          <div v-if="activeBucket" class="trend-tooltip" :style="{ left: activeTipLeft }">
            <div class="tip-time">{{ activeBucket.label }}</div>
            <div v-if="vis.received" class="tip-row"><i class="tip-dot received"></i><span>收到申诉</span><b>{{ fmtInt(activeBucket.received) }}</b></div>
            <div v-if="vis.granted" class="tip-row"><i class="tip-dot granted"></i><span>解封成功</span><b>{{ fmtInt(activeBucket.granted) }}</b></div>
            <div v-if="vis.restricted" class="tip-row"><i class="tip-dot restricted"></i><span>禁言</span><b>{{ fmtInt(activeBucket.restricted) }}</b></div>
            <div v-if="vis.banned" class="tip-row"><i class="tip-dot banned"></i><span>封禁</span><b>{{ fmtInt(activeBucket.banned) }}</b></div>
          </div>
          <svg v-if="series.length" class="trend-svg" :width="chartWidth" :height="chartHeight" :viewBox="`0 0 ${chartWidth} ${chartHeight}`">
            <defs>
              <linearGradient id="appeals-grad-received" x1="0" y1="0" x2="0" y2="1">
                <stop offset="0%" stop-color="var(--vi-brand)" stop-opacity=".22" />
                <stop offset="100%" stop-color="var(--vi-brand)" stop-opacity="0" />
              </linearGradient>
              <linearGradient id="appeals-grad-banned" x1="0" y1="0" x2="0" y2="1">
                <stop offset="0%" stop-color="var(--vi-danger)" stop-opacity=".18" />
                <stop offset="100%" stop-color="var(--vi-danger)" stop-opacity="0" />
              </linearGradient>
            </defs>

            <text class="axis-title" :x="padLeft" :y="plotTop - 10">申诉 · 峰值 {{ fmtInt(topPeak) }}</text>
            <g v-for="tick in topTicks" :key="`t-${tick.value}`">
              <line class="grid-line" :x1="padLeft" :x2="chartWidth - padRight" :y1="tick.y" :y2="tick.y" />
              <text class="axis-label" :x="padLeft - 6" :y="tick.y + 3" text-anchor="end">{{ fmtInt(tick.value) }}</text>
            </g>
            <line v-if="activeCursorX != null" class="cursor-line" :x1="activeCursorX" :x2="activeCursorX" :y1="plotTop - 4" :y2="chartHeight - 20" />
            <path v-if="vis.received" class="series-fill received" :d="receivedArea" fill="url(#appeals-grad-received)" />
            <path v-if="vis.received" class="series-line received" :d="receivedLine" />
            <path v-if="vis.granted" class="series-line granted" :d="grantedLine" />
            <g v-if="vis.received">
              <circle v-for="point in receivedPoints" :key="`rp-${point.index}`" class="dot received" :class="{ 'is-active': activeIndex === point.index }" :cx="point.x" :cy="point.y" :r="activeIndex === point.index ? 4.2 : 2.4"><title>{{ point.tip }}</title></circle>
            </g>
            <g v-if="vis.granted">
              <circle v-for="point in grantedPoints" :key="`gp-${point.index}`" class="dot granted" :class="{ 'is-active': activeIndex === point.index }" :cx="point.x" :cy="point.y" :r="activeIndex === point.index ? 4.2 : 2.4"><title>{{ point.tip }}</title></circle>
            </g>

            <text class="axis-title" :x="padLeft" :y="bottomTop - 10">处置 · 峰值 {{ fmtInt(bottomPeak) }}</text>
            <g v-for="tick in bottomTicks" :key="`b-${tick.value}`">
              <line class="grid-line" :x1="padLeft" :x2="chartWidth - padRight" :y1="tick.y" :y2="tick.y" />
              <text class="axis-label" :x="padLeft - 6" :y="tick.y + 3" text-anchor="end">{{ fmtInt(tick.value) }}</text>
            </g>
            <path v-if="vis.banned" class="series-fill banned" :d="bannedArea" fill="url(#appeals-grad-banned)" />
            <path v-if="vis.restricted" class="series-line restricted" :d="restrictedLine" />
            <path v-if="vis.banned" class="series-line banned" :d="bannedLine" />
            <g v-if="vis.restricted">
              <circle v-for="point in restrictedPoints" :key="`sp-${point.index}`" class="dot restricted" :class="{ 'is-active': activeIndex === point.index }" :cx="point.x" :cy="point.y" :r="activeIndex === point.index ? 4.2 : 2.4"><title>{{ point.tip }}</title></circle>
            </g>
            <g v-if="vis.banned">
              <circle v-for="point in bannedPoints" :key="`bp-${point.index}`" class="dot banned" :class="{ 'is-active': activeIndex === point.index }" :cx="point.x" :cy="point.y" :r="activeIndex === point.index ? 4.2 : 2.4"><title>{{ point.tip }}</title></circle>
            </g>

            <g v-for="slot in hoverSlots" :key="`h-${slot.index}`">
              <rect :x="slot.x" :y="plotTop - 8" :width="slot.width" :height="chartHeight - plotTop - 20" fill="transparent" style="cursor: crosshair" @pointerenter="activeIndex = slot.index">
                <title>{{ slot.tip }}</title>
              </rect>
            </g>

            <text v-for="label in xLabels" :key="`x-${label.index}`" class="axis-label x" :x="label.x" :y="chartHeight - 4" :text-anchor="label.anchor">{{ label.text }}</text>
          </svg>
          <StateBlock v-else state="empty" compact title="该范围没有趋势数据" />
        </div>
      </section>

      <section class="appeals-tables">
        <article class="card detail-card">
          <div class="card-head">
            <div class="section-heading">
              <span class="section-icon"><el-icon><CircleCheck /></el-icon></span>
              <div><b>最近申诉</b><small>展示最新 {{ recentAppeals.length }} 条</small></div>
            </div>
          </div>
          <StateBlock v-if="!recentAppeals.length" state="empty" compact title="暂无申诉记录" />
          <template v-else>
            <div class="vi-table-scroll desktop-table-shell">
              <el-table class="vi-table" :data="recentAppeals" size="small">
                <el-table-column label="时间" width="120"><template #default="{ row }"><span class="vi-mono muted">{{ fmtTime(row.at) }}</span></template></el-table-column>
                <el-table-column label="用户 ID" width="108"><template #default="{ row }"><span class="vi-mono">{{ row.userId }}</span></template></el-table-column>
                <el-table-column label="动作" width="84"><template #default="{ row }"><span class="code-pill">{{ actionLabel(row.action) }}</span></template></el-table-column>
                <el-table-column label="结果" width="96"><template #default="{ row }"><span class="vi-status-pill" :class="outcomePillTone(row.outcome)"><i aria-hidden="true"></i>{{ outcomeLabel(row.outcome) }}</span></template></el-table-column>
                <el-table-column label="关联原因" min-width="150"><template #default="{ row }"><div class="identity" :title="row.reason?.evidenceRefs?.length ? `证据: ${row.reason.evidenceRefs.join(', ')}` : ''"><b>{{ row.reason?.label || (row.executionAttribution === 'unverified' ? '执行来源未核实' : '—') }}<span v-if="row.reason?.score != null" class="reason-score-tag">{{ row.reason.score }}分</span></b><small>{{ row.executionAttribution === 'verified' ? '已核对执行回执' : (row.reason?.rule || row.detail || '') }}</small></div></template></el-table-column>
              </el-table>
            </div>
            <div class="mobile-cards">
              <article v-for="(row, index) in recentAppeals" :key="`${row.at}-${row.userId}-${index}`" class="mobile-data-card">
                <div class="mobile-card-head"><div class="identity"><b>{{ row.userId }}</b><small>{{ fmtTime(row.at) }}</small></div><el-tag size="small" :type="outcomeType(row.outcome)">{{ outcomeLabel(row.outcome) }}</el-tag></div>
                <div class="mobile-field"><span>动作</span><small>{{ actionLabel(row.action) }}</small></div>
                <div class="mobile-field mobile-field-column"><span>原因</span><small class="mobile-wrap-text">{{ row.reason?.label || (row.executionAttribution === 'unverified' ? '执行来源未核实' : '—') }}</small></div>
              </article>
            </div>
          </template>
        </article>

        <article class="card detail-card">
          <div class="card-head">
            <div class="section-heading">
              <span class="section-icon"><el-icon><Warning /></el-icon></span>
              <div><b>最近处置</b><small>展示最新 {{ recentPunished.length }} 条</small></div>
            </div>
          </div>
          <StateBlock v-if="!recentPunished.length" state="empty" compact title="暂无处置记录" />
          <template v-else>
            <div class="vi-table-scroll desktop-table-shell">
              <el-table class="vi-table" :data="recentPunished" size="small">
                <el-table-column label="时间" width="120"><template #default="{ row }"><span class="vi-mono muted">{{ fmtTime(row.at) }}</span></template></el-table-column>
                <el-table-column label="用户 ID" width="108"><template #default="{ row }"><span class="vi-mono">{{ row.userId }}</span></template></el-table-column>
                <el-table-column label="规则" min-width="140"><template #default="{ row }"><div class="identity"><b>{{ row.label }}</b><small>{{ row.rule }}</small></div></template></el-table-column>
                <el-table-column label="分数" width="110">
                  <template #default="{ row }"><div class="score-cell"><span class="vi-mono">{{ row.score ?? '—' }}</span><div class="score-track"><i :style="{ width: scoreWidth(row.score) }"></i></div></div></template>
                </el-table-column>
                <el-table-column label="动作" width="86"><template #default="{ row }"><span class="vi-status-pill" :class="row.action === 'ban' ? 'is-danger' : 'is-warning'"><i aria-hidden="true"></i>{{ actionLabel(row.action) }}</span></template></el-table-column>
              </el-table>
            </div>
            <div class="mobile-cards">
              <article v-for="(row, index) in recentPunished" :key="`${row.at}-${row.userId}-${index}`" class="mobile-data-card">
                <div class="mobile-card-head"><div class="identity"><b>{{ row.userId }}</b><small>{{ fmtTime(row.at) }}</small></div><el-tag size="small" :type="row.action === 'ban' ? 'danger' : 'warning'" effect="light">{{ actionLabel(row.action) }}</el-tag></div>
                <div class="mobile-field mobile-field-column"><span>规则</span><small class="mobile-wrap-text">{{ row.label }} · {{ row.rule }}</small></div>
                <div class="mobile-field"><span>分数</span><small class="vi-mono">{{ row.score ?? '—' }}</small></div>
              </article>
            </div>
          </template>
        </article>
      </section>
    </template>
  </div>
</template>

<script setup>
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import { CircleCheck, DataLine, Filter, InfoFilled, Refresh, TrendCharts, User, UserFilled, Warning } from '@element-plus/icons-vue'
import { api } from '../../api'
import StateBlock from '../../components/StateBlock.vue'
import Sparkline from '../../components/viz/Sparkline.vue'
import { useRequestGuard } from '../../composables/useRequestGuard'

const RANGES = [
  { key: '24h', label: '24 小时' },
  { key: '7d', label: '7 天' },
  { key: '30d', label: '30 天' },
  { key: 'all', label: '全部' },
]

const range = ref('7d')
const loading = ref(false)
const error = ref('')
const data = ref(null)
const request = useRequestGuard()
const trendBox = ref(null)
const chartWidth = ref(720)
let resizeObserver = null

const series = computed(() => (Array.isArray(data.value?.series) ? data.value.series : []))
const funnel = computed(() => data.value?.funnel || {})
const kpis = computed(() => data.value?.kpis || {})
const RECENT_LIMIT = 12
const recentAppeals = computed(() => (Array.isArray(data.value?.recentAppeals) ? data.value.recentAppeals : []).slice(0, RECENT_LIMIT))
const recentPunished = computed(() => (Array.isArray(data.value?.recentPunished) ? data.value.recentPunished : []).slice(0, RECENT_LIMIT))
const rangeKey = computed(() => data.value?.range?.key || range.value)
const rangeLabel = computed(() => (RANGES.find(item => item.key === rangeKey.value) || {}).label || rangeKey.value)

function fmtDay(value) {
  if (!value) return '—'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
}

// 后端会预填 0 值的 series 桶，不能用 series.length 判空
const hasData = computed(() => {
  if (!data.value) return false
  const funnelSum = Object.values(funnel.value).reduce((sum, value) => sum + (Number(value) || 0), 0)
  const punished = Number(kpis.value.punishedUsers || 0) + Number(kpis.value.cumulativeUsers || 0)
  return funnelSum + punished > 0 || reasonsTotal.value > 0 || recentAppeals.value.length > 0 || recentPunished.value.length > 0
})

async function load() {
  const selected = range.value
  const guard = request.begin()
  loading.value = true
  try {
    const payload = await api.appealsOverview({ range: selected })
    if (!guard.isCurrent() || range.value !== selected) return
    data.value = payload || null
    error.value = ''
  } catch (e) {
    if (!guard.isCurrent() || range.value !== selected) return
    error.value = e?.response?.data?.error || '申诉数据读取失败，请确认 Control API 在线。'
    data.value = null
  } finally {
    if (guard.isCurrent() && range.value === selected) loading.value = false
  }
}

function fmtInt(value) { const n = Number(value); return Number.isFinite(n) ? n.toLocaleString('zh-CN') : '—' }
function fmtRate(value) {
  const n = Number(value)
  if (!Number.isFinite(n) || n < 0) return '—'
  if (n >= 0.01) return `${(n * 100).toFixed(2)}%`
  if (n === 0) return '0.00%'
  return `${(n * 1000).toFixed(1)}‰`
}
function fmtPercent(value) { const n = Number(value); return Number.isFinite(n) ? `${(n * 100).toFixed(n >= 0.1 ? 0 : 1)}%` : '—' }
function scoreWidth(score) { const n = Number(score); return Number.isFinite(n) ? `${Math.max(0, Math.min(100, n))}%` : '0%' }

const receivedSpark = computed(() => series.value.map(item => Number(item.received || 0)))
const grantedSpark = computed(() => series.value.map(item => Number(item.granted || 0)))
const punishedSpark = computed(() => series.value.map(item => Number(item.banned || 0) + Number(item.restricted || 0)))

const kpiList = computed(() => {
  const f = funnel.value, k = kpis.value
  const sr = Number(k.successRate), ar = Number(k.appealRate), inProg = Number(k.inProgressSessions || 0)
  return [
    { label: '申诉发起人数', value: fmtInt(k.appealUsers), note: `窗口内发起申诉 ${fmtInt(k.appealUsers)} 人`, color: 'var(--vi-brand)', icon: User, pill: rangeLabel.value, spark: receivedSpark.value },
    { label: '解封成功', value: fmtInt(f.granted), note: '成功解封 / 解除禁言次数', color: 'var(--vi-success)', icon: CircleCheck, pill: '已恢复', pillTone: 'ok', spark: grantedSpark.value },
    { label: '申诉成功率', value: fmtRate(k.successRate), note: `已解封 ${fmtInt(f.granted)} / 已拒绝 ${fmtInt(f.rejected)}`, color: 'var(--vi-success)', icon: DataLine, pill: Number.isFinite(sr) && sr > 0.4 ? '偏高' : '正常', pillTone: Number.isFinite(sr) && sr > 0.4 ? 'warn' : 'ok', progress: Number.isFinite(sr) ? Math.min(100, Math.round(sr * 100)) : null },
    { label: '被处置人数', value: fmtInt(k.punishedUsers), note: '窗口内被禁言或封禁用户', color: 'var(--vi-danger)', icon: Warning, pill: '处罚面', pillTone: 'danger', spark: punishedSpark.value },
    { label: '申诉率', value: fmtRate(k.appealRate), note: '申诉发起人数 / 被处置人数', color: 'var(--vi-warning)', icon: Filter, pill: '反馈比', pillTone: 'warn', title: k.appealRate, progress: Number.isFinite(ar) ? Math.min(100, Math.max(ar > 0 ? 3 : 0, Math.round(ar * 100))) : null },
    { label: '累计解封', value: `${fmtInt(k.cumulativeUsers)} 人`, note: `数据库累计解封 ${fmtInt(k.cumulativeCountSum)} 次`, color: 'var(--vi-info)', icon: UserFilled, pill: '历史总计' },
    { label: '进行中会话', value: fmtInt(k.inProgressSessions), note: '等待管理员处理的申诉会话', color: 'var(--vi-violet)', icon: TrendCharts, pill: inProg > 0 ? '待处理' : '已清零', pillTone: inProg > 0 ? 'warn' : 'ok', tone: inProg >= 10 ? 'warn' : '' },
  ]
})

const funnelTotal = computed(() => Number(funnel.value.received || 0))
const funnelGroups = computed(() => {
  const f = funnel.value, base = Math.max(1, funnelTotal.value)
  const mark = stage => ({ ...stage, overflow: Number(stage.value || 0) > base })
  return [
    { title: '入口', stages: [mark({ key: 'received', label: '发起申诉', value: f.received, tone: 'brand', hint: '申诉会话总数' })] },
    { title: '中间分支', badge: '可多次触发 · 独立口径', stages: [
      mark({ key: 'notRestricted', label: '未受限', value: f.notRestricted, tone: 'neutral', hint: '申诉时已不在限制中' }),
      mark({ key: 'groupsListed', label: '群组已列出', value: f.groupsListed, tone: 'neutral' }),
      mark({ key: 'actionAuto', label: '自动处置', value: f.actionAuto, tone: 'brand', hint: '满足自动解封条件' }),
    ] },
    { title: '结果', stages: [
      mark({ key: 'granted', label: '已解封', value: f.granted, tone: 'success' }),
      mark({ key: 'rejected', label: '已驳回', value: f.rejected, tone: 'danger' }),
      mark({ key: 'limitReached', label: '达到上限', value: f.limitReached, tone: 'warning' }),
      mark({ key: 'throttled', label: '被限流', value: f.throttled, tone: 'neutral' }),
      mark({ key: 'pending', label: '待处理', value: f.pending, tone: 'violet', hint: '等待管理员处理' }),
    ] },
  ]
})
function barWidth(value) { const n = Number(value) || 0; return n ? `${Math.min(100, Math.max(2, (n / Math.max(1, funnelTotal.value)) * 100))}%` : '0%' }
function pct(value) { const t = funnelTotal.value; if (!t) return '—'; const r = (Number(value) || 0) / t; return `${(r * 100).toFixed(Number(value) > 0 && r < 0.1 ? 1 : 0)}%` }
const funnelAria = computed(() => `申诉漏斗：发起 ${funnel.value.received || 0}，已解封 ${funnel.value.granted || 0}，已驳回 ${funnel.value.rejected || 0}`)

const REASON_TONES = { content: 'brand', profile: 'violet', behavior: 'warning', vote: 'success', ai: 'violet', spam: 'danger' }
function reasonTone(rule) { return REASON_TONES[String(rule || '').split('.')[0]] || 'neutral' }
const reasonRows = computed(() => {
  const list = (Array.isArray(data.value?.banReasons) ? data.value.banReasons : [])
    .map(item => ({
      rule: String(item.rule || '未知'),
      label: item.label || item.rule || '未知',
      count: Number(item.count) || 0,
      ratio: Number(item.ratio) || 0,
      grantedCount: Number(item.grantedCount) || 0,
      unbanRate: Number(item.unbanRate) || 0,
      highFalsePositive: Boolean(item.highFalsePositive),
    }))
    .filter(item => item.count > 0)
    .sort((a, b) => b.count - a.count)
  const head = list.slice(0, 12)
  const rest = list.slice(12)
  const restCount = rest.reduce((sum, item) => sum + item.count, 0)
  const rows = head.map(item => ({ ...item, tone: reasonTone(item.rule) }))
  if (restCount > 0) {
    const total = list.reduce((sum, item) => sum + item.count, 0) || 1
    const restGranted = rest.reduce((sum, item) => sum + item.grantedCount, 0)
    const restRate = restGranted / restCount
    rows.push({
      rule: 'other',
      label: `其他 ${list.length - 12} 条规则`,
      count: restCount,
      ratio: restCount / total,
      grantedCount: restGranted,
      unbanRate: restRate,
      highFalsePositive: (restGranted >= 2 && restRate >= 0.05) || (restGranted >= 1 && restRate >= 0.1),
      tone: 'neutral',
    })
  }
  const max = Math.max(1, ...rows.map(row => row.count))
  return rows.map(row => ({ ...row, width: `${Math.max(2, (row.count / max) * 100)}%` }))
})
const highFpCount = computed(() => reasonRows.value.filter(row => row.highFalsePositive).length)
const reasonsTotal = computed(() => (Array.isArray(data.value?.banReasons) ? data.value.banReasons : []).reduce((sum, item) => sum + (Number(item.count) || 0), 0))
const reasonsAria = computed(() => (reasonRows.value.length ? `封禁原因分布：${reasonRows.value.map(r => `${r.label} ${r.count}`).join('，')}` : '封禁原因分布：暂无数据'))

const vis = reactive({ received: true, granted: true, restricted: true, banned: true })
function toggleVis(key) {
  const group = key === 'received' || key === 'granted' ? ['received', 'granted'] : ['restricted', 'banned']
  if (vis[key] && group.filter(k => vis[k]).length <= 1) return
  vis[key] = !vis[key]
}
const latestBucket = computed(() => series.value.at(-1) || { received: 0, granted: 0, restricted: 0, banned: 0 })

const padLeft = 44, padRight = 12, plotHeight = 84, plotTop = 28, plotGap = 46
const bottomTop = plotTop + plotHeight + plotGap
const chartHeight = bottomTop + plotHeight + 26

function niceMax(value) {
  const n = Math.max(1, Number(value) || 1), mag = 10 ** Math.floor(Math.log10(n)), norm = n / mag
  return (norm <= 1 ? 1 : norm <= 2 ? 2 : norm <= 5 ? 5 : 10) * mag
}
const topPeak = computed(() => Math.max(0, ...series.value.map(item => Math.max(vis.received ? Number(item.received) || 0 : 0, vis.granted ? Number(item.granted) || 0 : 0))))
const bottomPeak = computed(() => Math.max(0, ...series.value.map(item => Math.max(vis.restricted ? Number(item.restricted) || 0 : 0, vis.banned ? Number(item.banned) || 0 : 0))))
const topMax = computed(() => niceMax(Math.max(topPeak.value, 1)))
const bottomMax = computed(() => niceMax(Math.max(bottomPeak.value, 1)))

function xAt(index) {
  const count = series.value.length, inner = Math.max(1, chartWidth.value - padLeft - padRight)
  return count <= 1 ? padLeft + inner / 2 : padLeft + (inner * index) / (count - 1)
}
function yAt(value, max, top) { return top + plotHeight - Math.max(0, Math.min(1, (Number(value) || 0) / max)) * plotHeight }
function linePath(getter, max, top) { return series.value.map((item, i) => `${i === 0 ? 'M' : 'L'}${xAt(i).toFixed(1)},${yAt(getter(item), max, top).toFixed(1)}`).join(' ') }
function areaPath(getter, max, top) {
  if (!series.value.length) return ''
  const baseline = top + plotHeight
  const pts = series.value.map((item, i) => `${xAt(i).toFixed(1)},${yAt(getter(item), max, top).toFixed(1)}`)
  return `M${xAt(0).toFixed(1)},${baseline} L${pts.join(' L')} L${xAt(series.value.length - 1).toFixed(1)},${baseline} Z`
}
function ticks(max, top) { return (max >= 4 ? [0, 0.5, 1] : [0, 1]).map(r => ({ value: Math.round(max * r), y: top + plotHeight - r * plotHeight })) }

const topTicks = computed(() => ticks(topMax.value, plotTop))
const bottomTicks = computed(() => ticks(bottomMax.value, bottomTop))
const bucketLabel = computed(() => item => { const k = String(item?.bucket || ''); return rangeKey.value === '24h' ? k.slice(11, 16) : k.slice(5, 10) })
function tipFor(item, kind) {
  const time = String(item?.bucket || '').replace('T', ' ')
  return kind === 'appeals' ? `${time} · 收到申诉 ${fmtInt(item.received)} · 解封 ${fmtInt(item.granted)}` : `${time} · 禁言 ${fmtInt(item.restricted)} · 封禁 ${fmtInt(item.banned)}`
}
function pointsOf(getter, max, top, kind) { return series.value.map((item, i) => ({ index: i, x: xAt(i), y: yAt(getter(item), max, top), tip: tipFor(item, kind) })) }

const receivedPoints = computed(() => pointsOf(item => item.received, topMax.value, plotTop, 'appeals'))
const grantedPoints = computed(() => pointsOf(item => item.granted, topMax.value, plotTop, 'appeals'))
const restrictedPoints = computed(() => pointsOf(item => item.restricted, bottomMax.value, bottomTop, 'moderation'))
const bannedPoints = computed(() => pointsOf(item => item.banned, bottomMax.value, bottomTop, 'moderation'))
const receivedLine = computed(() => linePath(item => item.received, topMax.value, plotTop))
const grantedLine = computed(() => linePath(item => item.granted, topMax.value, plotTop))
const restrictedLine = computed(() => linePath(item => item.restricted, bottomMax.value, bottomTop))
const bannedLine = computed(() => linePath(item => item.banned, bottomMax.value, bottomTop))
const receivedArea = computed(() => areaPath(item => item.received, topMax.value, plotTop))
const bannedArea = computed(() => areaPath(item => item.banned, bottomMax.value, bottomTop))

const activeIndex = ref(null)
const activeBucket = computed(() => (activeIndex.value != null && series.value[activeIndex.value] ? { ...series.value[activeIndex.value], label: String(series.value[activeIndex.value].bucket || '').replace('T', ' ') } : null))
const activeCursorX = computed(() => (activeIndex.value != null && series.value[activeIndex.value] ? xAt(activeIndex.value) : null))
const activeTipLeft = computed(() => {
  if (activeCursorX.value == null) return '16px'
  const w = chartWidth.value || 600, x = activeCursorX.value
  return `${x + 180 > w ? Math.max(8, x - 180) : x + 14}px`
})
const hoverSlots = computed(() => {
  const count = series.value.length
  if (!count) return []
  const step = count > 1 ? (chartWidth.value - padLeft - padRight) / (count - 1) : chartWidth.value - padLeft - padRight
  const width = Math.max(8, step)
  return series.value.map((item, index) => ({ index, x: Math.max(padLeft, xAt(index) - width / 2), width, tip: `${tipFor(item, 'appeals')} ｜ ${tipFor(item, 'moderation').split(' · ').slice(1).join(' · ')}` }))
})
const xLabels = computed(() => {
  const count = series.value.length
  if (!count) return []
  const idxs = count <= 2 ? Array.from({ length: count }, (_, i) => i) : [0, Math.floor((count - 1) / 2), count - 1]
  return idxs.map(index => ({ index, x: xAt(index), text: bucketLabel.value(series.value[index]), anchor: index === 0 && count > 2 ? 'start' : index === count - 1 && count > 2 ? 'end' : 'middle' }))
})
const trendSubtitle = computed(() => `共 ${series.value.length} 个时间桶 · 收到申诉 ${fmtInt(funnel.value.received)} 次 · 被处置 ${fmtInt(kpis.value.punishedUsers)} 人`)
const trendAria = computed(() => (series.value.length ? `申诉与处置趋势，共 ${series.value.length} 个时间桶` : '申诉与处置趋势：暂无数据'))

const ACTION_LABELS = { unban: '解封', unmute: '解除禁言', ban: '封禁', restrict: '禁言', mute: '禁言', warn: '警告', delete: '删除', kick: '踢出' }
function actionLabel(action) { return ACTION_LABELS[action] || action || '—' }
const OUTCOME_META = {
  granted: { type: 'success', label: '已解封' },
  rejected: { type: 'danger', label: '已驳回' },
  received: { type: 'info', label: '已受理' },
  limit_reached: { type: 'warning', label: '达到上限' },
  limitReached: { type: 'warning', label: '达到上限' },
  throttled: { type: 'info', label: '被限流' },
  pending: { type: 'info', label: '待处理' },
  not_restricted: { type: 'info', label: '未受限' },
  notRestricted: { type: 'info', label: '未受限' },
  groups_listed: { type: 'info', label: '群组已列出' },
  groupsListed: { type: 'info', label: '群组已列出' },
  action_auto: { type: 'success', label: '自动处置' },
  actionAuto: { type: 'success', label: '自动处置' },
}
function outcomeType(o) { return OUTCOME_META[o]?.type || 'info' }
function outcomePillTone(o) {
  const t = outcomeType(o)
  return t === 'success' ? 'is-success' : t === 'danger' ? 'is-danger' : t === 'warning' ? 'is-warning' : ''
}
function outcomeLabel(o) { return OUTCOME_META[o]?.label || o || '—' }
function fmtTime(value) {
  if (!value) return '—'
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return String(value)
  const p = n => String(n).padStart(2, '0')
  const t = `${p(d.getHours())}:${p(d.getMinutes())}`
  return rangeKey.value === '24h' ? t : `${p(d.getMonth() + 1)}-${p(d.getDate())} ${t}`
}

onMounted(() => {
  load()
  resizeObserver = new ResizeObserver(entries => {
    const w = entries[0]?.contentRect?.width || 0
    if (w > 0) chartWidth.value = Math.max(280, Math.floor(w))
  })
  if (trendBox.value) resizeObserver.observe(trendBox.value)
})
onUnmounted(() => { resizeObserver?.disconnect() })
</script>

<style scoped>
.appeals-pane { display: grid; gap: 12px; --chart-received: var(--vi-brand); --chart-granted: var(--vi-success); --chart-restricted: var(--vi-warning); --chart-banned: var(--vi-danger); }
.range-bar { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; }
.range-left { display: inline-flex; align-items: center; gap: 8px; }
.range-label { font-size: 12px; color: var(--vi-text-3); }

.appeals-kpi .kpi-main { display: flex; align-items: flex-end; justify-content: space-between; gap: 10px; min-height: 32px; margin: 8px 0 6px; }
.appeals-kpi .kpi-main strong { margin: 0; font-size: var(--vi-fs-h1); }
.appeals-kpi .kpi-card small { margin-top: auto; }
@media (min-width: 601px) {
  .appeals-kpi > .kpi-card:last-child:nth-child(4n + 3) { grid-column: span 2; }
}

.appeals-visual-grid, .appeals-tables { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; align-items: stretch; }
.funnel-panel, .reasons-panel, .trend-panel { display: flex; flex-direction: column; }
.funnel, .reason-bars { display: grid; gap: 8px; padding: 10px 16px 14px; align-content: start; }
.funnel-group { display: grid; gap: 6px; }
.funnel-group + .funnel-group { margin-top: 6px; padding-top: 10px; border-top: 1px dashed var(--vi-border); }
.funnel-group-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.funnel-group-title { font-size: 10px; font-weight: 700; letter-spacing: .08em; text-transform: uppercase; color: var(--vi-text-3); }
.funnel-group-badge { font-size: 10px; padding: 1px 6px; border-radius: 999px; color: var(--vi-text-3); background: var(--vi-seg-bg); border: 1px solid var(--vi-border); }
.vi-bar-track.is-overflow { box-shadow: inset 0 0 0 1px var(--vi-brand-soft-border); }
.vi-bar-ratio.is-over { color: var(--vi-brand-text); font-weight: 600; }
.funnel-note { margin-top: auto; }
.reasons-head-badges { display: inline-flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.fp-alert-badge {
  font-size: 11px; font-weight: 600; padding: 2px 8px; border-radius: 999px;
  color: var(--vi-danger); background: var(--vi-danger-bg); border: 1px solid var(--vi-danger-border);
}
.reason-title-line { display: inline-flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.fp-pill {
  font-size: 10px; font-weight: 600; padding: 1px 6px; border-radius: 999px; line-height: 1.4;
}
.fp-pill.is-danger { color: var(--vi-danger); background: var(--vi-danger-bg); border: 1px solid var(--vi-danger-border); }
.fp-pill.is-warn { color: var(--vi-warning); background: var(--vi-warning-bg); border: 1px solid var(--vi-warning-border); }
.vi-bar-row.is-high-fp { padding: 4px 6px; margin: -4px -6px; border-radius: 6px; background: var(--vi-danger-bg); }
.reason-score-tag {
  margin-left: 6px; font-size: 10.5px; font-weight: 600; font-family: var(--vi-font-num);
  padding: 0 5px; border-radius: 4px; color: var(--vi-text-2); background: var(--vi-seg-bg);
}

.trend-box { position: relative; padding: 4px 16px 12px; min-height: 180px; }
.trend-tooltip {
  position: absolute; top: 8px; min-width: 158px; padding: 7px 10px; border-radius: 8px;
  border: 1px solid var(--vi-border-strong); background: var(--vi-surface-glass); backdrop-filter: blur(10px);
  box-shadow: var(--vi-shadow-3); font-size: 11.5px; pointer-events: none; z-index: 4;
}
.trend-tooltip .tip-time { color: var(--vi-text-3); font-size: 11px; padding-bottom: 4px; margin-bottom: 4px; border-bottom: 1px solid var(--vi-border); }
.trend-tooltip .tip-row { display: flex; align-items: center; gap: 6px; margin-top: 2px; color: var(--vi-text-2); }
.trend-tooltip .tip-row b { margin-left: auto; color: var(--vi-text); font-family: var(--vi-font-num); }
.trend-tooltip .tip-dot { width: 6px; height: 6px; border-radius: 50%; flex: none; }
.tip-dot.received { background: var(--chart-received); }
.tip-dot.granted { background: var(--chart-granted); }
.tip-dot.restricted { background: var(--chart-restricted); }
.tip-dot.banned { background: var(--chart-banned); }

.trend-svg { display: block; width: 100%; height: auto; overflow: visible; }
.trend-svg .cursor-line { stroke: var(--vi-brand); stroke-width: 1; stroke-dasharray: 3 3; opacity: .7; }
.trend-svg .series-fill.received { fill: url(#appeals-grad-received); opacity: 1; }
.trend-svg .series-fill.banned { fill: url(#appeals-grad-banned); opacity: 1; }

.chart-legend { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.trend-chip {
  display: inline-flex; align-items: center; gap: 6px; height: 26px; padding: 0 9px;
  border-radius: 6px; border: 1px solid var(--vi-border); background: var(--vi-surface);
  color: var(--vi-text-2); font-size: 11.5px; font-weight: 500; cursor: pointer;
  transition: var(--vi-transition-control), opacity var(--vi-dur-fast) ease;
}
.trend-chip:hover { border-color: var(--vi-border-strong); background: var(--vi-surface-2); color: var(--vi-text); }
.trend-chip.is-inspecting { border-color: var(--vi-brand-soft-border); background: var(--vi-brand-soft); }
.trend-chip[aria-pressed="false"] { opacity: .42; }
.trend-chip[aria-pressed="false"] b { text-decoration: line-through; }
.trend-chip b { font-family: var(--vi-font-num); color: var(--vi-text); }
.trend-chip i { width: 10px; height: 3px; border-radius: 2px; flex: none; }
.legend-received { background: var(--chart-received); }
.legend-granted { background: var(--chart-granted); }
.legend-restricted { background: var(--chart-restricted); }
.legend-banned { background: var(--chart-banned); }

.detail-card { overflow: hidden; }
.score-cell { display: flex; align-items: center; gap: 8px; }
.score-track { flex: 1 1 auto; height: 4px; border-radius: 999px; background: var(--vi-track); overflow: hidden; min-width: 36px; }
.score-track > i { display: block; height: 100%; border-radius: 999px; background: linear-gradient(90deg, var(--vi-warning), var(--vi-danger)); }

@media (max-width: 1180px) {
  .appeals-visual-grid, .appeals-tables { grid-template-columns: minmax(0, 1fr); }
}
</style>
