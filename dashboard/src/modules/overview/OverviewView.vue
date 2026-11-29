<template>
  <div class="vi-page overview-page">
    <StateBlock v-if="loading && !hasData" state="loading" title="正在汇总运行数据" :rows="4" />
    <StateBlock v-else-if="error" state="error" :text="error" @retry="load" />
    <template v-else>
      <!-- 第 1 层：双引擎状态条 -->
      <section class="engine-strip" aria-label="引擎与网关状态">
        <article class="engine-card" :data-tone="engineTone">
          <div class="engine-head">
            <div class="engine-id">
              <span class="engine-icon is-brand"><el-icon><Odometer /></el-icon></span>
              <b>Telegram 审核引擎</b>
              <code>{{ runtime.service || 'tg-bot-go' }}</code>
            </div>
            <span class="kpi-pill" :class="engineTone === 'danger' ? 'danger' : engineTone === 'warn' ? 'warn' : 'ok'">
              {{ engineTone === 'danger' ? '需排查' : engineTone === 'warn' ? '有压力' : '运行正常' }}
            </span>
          </div>
          <div class="engine-foot">
            <span class="engine-meta">
              托管 <b>{{ overview.groupCount ?? '—' }}</b> 群 · 词库 <b>{{ overview.kwTotal ?? '—' }}</b> · 队列 <b>{{ metrics.queueDepth ?? 0 }}/512</b>
            </span>
            <div class="engine-links">
              <button type="button" class="mini-nav" @click="$router.push('/groups')">群组</button>
              <button type="button" class="mini-nav" @click="$router.push('/rules')">规则</button>
              <button type="button" class="mini-nav" @click="$router.push('/audit?tab=logs')">日志</button>
            </div>
          </div>
        </article>

        <article class="engine-card" :data-tone="aiCardTone">
          <div class="engine-head">
            <div class="engine-id">
              <span class="engine-icon is-violet"><el-icon><Cpu /></el-icon></span>
              <b>AI 复核网关</b>
              <code>{{ model.AI_MODEL || consoleStore.modelName || '未配置' }}</code>
            </div>
            <span class="kpi-pill" :class="aiCardTone === 'danger' ? 'danger' : aiCardTone === 'warn' ? 'warn' : 'ok'">
              {{ metrics.degraded ? '降级运行' : modelRuntimeLabel === '稳定' ? '空闲就绪' : modelRuntimeLabel }}
            </span>
          </div>
          <div class="engine-foot">
            <span class="engine-meta">
              并发 <b>{{ performance.model?.inFlight ?? 0 }}/{{ performance.model?.concurrency ?? '—' }}</b> · 失败率 <b>{{ metrics.aiFailRate || '0.0%' }}</b> · 累计 <b>{{ performance.model?.requests ?? 0 }}</b> 请求
            </span>
            <div class="engine-links">
              <button type="button" class="mini-nav" @click="$router.push('/system?tab=models')">模型</button>
              <button type="button" class="mini-nav" @click="$router.push('/audit?tab=appeals')">申诉</button>
              <button type="button" class="mini-nav is-accent" @click="consoleStore.openAgent()">AI 助手</button>
            </div>
          </div>
        </article>
      </section>

      <!-- 第 2 层：核心指标 3×2 网格 -->
      <div class="section-bar">
        <span class="section-bar-title">实时审核指标 &amp; 宿主机遥测</span>
        <span class="section-bar-hint">{{ freshness }} · 30s 自动采样</span>
      </div>

      <section class="studio-kpi-grid" aria-label="关键指标">
        <article class="kpi-card is-clickable" tabindex="0" role="link" @click="$router.push('/audit?tab=logs')" @keydown.enter="$router.push('/audit?tab=logs')">
          <div class="kpi-top">
            <span class="kpi-label-wrap">
              <span class="kpi-badge-icon" style="color: var(--vi-brand)"><el-icon><ChatDotRound /></el-icon></span>
              <span>窗口消息</span>
            </span>
            <span class="kpi-pill">5m 窗口</span>
          </div>
          <div class="kpi-main">
            <div class="kpi-val-wrap">
              <strong>{{ metrics.messages ?? '—' }}</strong>
              <span class="kpi-unit">条</span>
            </div>
            <Sparkline :values="msgSpark" color="var(--vi-brand)" :width="104" :height="32" label="消息趋势" />
          </div>
          <small>近 5h 累计 {{ fmtNum(historyTotals.messages) }} 条 · 峰值 {{ msgPeak }} 条/5m</small>
        </article>

        <article class="kpi-card is-clickable" :data-tone="decisionTotal >= 150 ? 'warn' : undefined" tabindex="0" role="link" @click="$router.push('/audit?tab=appeals')" @keydown.enter="$router.push('/audit?tab=appeals')">
          <div class="kpi-top">
            <span class="kpi-label-wrap">
              <span class="kpi-badge-icon" style="color: var(--vi-danger)"><el-icon><Warning /></el-icon></span>
              <span>5h 风险处置</span>
            </span>
            <span class="kpi-pill" :class="historyTotals.bans ? 'danger' : 'ok'">封禁 {{ historyTotals.bans }}</span>
          </div>
          <div class="kpi-main">
            <div class="kpi-val-wrap">
              <strong>{{ decisionTotal }}</strong>
              <span class="kpi-unit">次</span>
            </div>
            <Sparkline :values="dispSpark" color="var(--vi-danger)" :width="104" :height="32" label="处置趋势" />
          </div>
          <small>封禁 {{ historyTotals.bans }} · 警告 {{ historyTotals.warns }} · 投票 {{ historyTotals.votes }}</small>
        </article>

        <article class="kpi-card is-clickable" tabindex="0" role="link" @click="$router.push('/audit?tab=logs')" @keydown.enter="$router.push('/audit?tab=logs')">
          <div class="kpi-top">
            <span class="kpi-label-wrap">
              <span class="kpi-badge-icon" style="color: var(--vi-accent-2)"><el-icon><DataAnalysis /></el-icon></span>
              <span>审核耗时</span>
            </span>
            <span class="kpi-pill">峰值 {{ handlerMaxLabel }}</span>
          </div>
          <div class="kpi-main">
            <div class="kpi-val-wrap">
              <strong>{{ handlerAvgVal }}</strong>
              <span class="kpi-unit">ms</span>
            </div>
            <Sparkline :values="latSpark" color="var(--vi-accent-2)" :width="104" :height="32" label="耗时趋势" />
          </div>
          <small>AI 复核 {{ fmtNum(historyTotals.aiCalls) }} 次 · 动作失败 {{ fmtNum(performance.engine?.actionFailures) }}</small>
        </article>

        <article class="kpi-card" :data-tone="cpuTone">
          <div class="kpi-top">
            <span class="kpi-label-wrap">
              <span class="kpi-badge-icon" style="color: var(--vi-brand)"><el-icon><Odometer /></el-icon></span>
              <span>宿主机 CPU</span>
            </span>
            <span class="kpi-pill" :class="cpuTone || 'ok'">{{ cpuTone === 'danger' ? '高载' : cpuTone === 'warn' ? '偏高' : '平稳' }}</span>
          </div>
          <div class="kpi-main">
            <div class="kpi-val-wrap">
              <strong>{{ pctNum(performance.host?.cpuPercent) }}</strong>
              <span class="kpi-unit">%</span>
            </div>
            <Sparkline :values="cpuSeries" color="var(--vi-brand)" :width="104" :height="32" :min="0" :max="100" label="CPU 趋势" />
          </div>
          <span class="kpi-track"><i :style="{ width: pct(performance.host?.cpuPercent) }"></i></span>
        </article>

        <article class="kpi-card" :data-tone="memTone">
          <div class="kpi-top">
            <span class="kpi-label-wrap">
              <span class="kpi-badge-icon" style="color: var(--vi-violet)"><el-icon><Collection /></el-icon></span>
              <span>宿主机内存</span>
            </span>
            <span class="kpi-pill" :class="memTone || 'ok'">{{ bytes(performance.host?.memoryUsedBytes) }}</span>
          </div>
          <div class="kpi-main">
            <div class="kpi-val-wrap">
              <strong>{{ pctNum(performance.host?.memoryUsedPercent) }}</strong>
              <span class="kpi-unit">%</span>
            </div>
            <Sparkline :values="memSeries" color="var(--vi-violet)" :width="104" :height="32" :min="0" :max="100" label="内存趋势" />
          </div>
          <span class="kpi-track"><i style="background: var(--vi-violet)" :style="{ width: pct(performance.host?.memoryUsedPercent) }"></i></span>
        </article>

        <article class="kpi-card" :data-tone="networkHealthy ? undefined : 'danger'">
          <div class="kpi-top">
            <span class="kpi-label-wrap">
              <span class="kpi-badge-icon" style="color: var(--vi-success)"><el-icon><Connection /></el-icon></span>
              <span>进程与网络</span>
            </span>
            <span class="kpi-pill" :class="networkHealthy ? 'ok' : 'danger'">{{ networkHealthy ? '链路通畅' : '链路异常' }}</span>
          </div>
          <div class="kpi-main">
            <div class="kpi-val-wrap">
              <strong>{{ bytesNum(performance.process?.rssBytes) }}</strong>
              <span class="kpi-unit">{{ bytesUnit(performance.process?.rssBytes) }}</span>
            </div>
            <Sparkline :values="netSeries" color="var(--vi-success)" :width="104" :height="32" label="网络下行趋势" />
          </div>
          <small>{{ performance.process?.goroutines ?? '—' }} 协程 · ↓ {{ rate(performance.host?.networkRxBps) }} · ↑ {{ rate(performance.host?.networkTxBps) }}</small>
        </article>
      </section>

      <!-- 第 3 层：三联监控行 -->
      <section class="telemetry-row" aria-label="近 5 小时活动与趋势">
        <article class="panel ribbon-panel">
          <ActivityRibbon
            title="审核活动时间线"
            :subtitle="`近 5 小时 · ${statsPoints.length} 样本`"
            :stats="activityStats"
            :slots="activitySlots"
            :states="ACTIVITY_STATES"
            :start-label="statsPoints[0]?.label || ''"
            :end-label="statsPoints.at(-1)?.label || ''"
            footnote="悬停色块查看该 5 分钟消息、处置与耗时明细"
            aria-label="近 5 小时审核活动时间线"
          />
        </article>

        <div class="trend-pair">
          <TimeSeriesChart
            title="消息与处置趋势"
            unit="条"
            :points="statsPoints"
            :series="trafficSeries"
            :show-mean="true"
            :extra-tooltip="trafficExtraTip"
            aria-label="近 5 小时消息、处置与 AI 复核趋势"
          />
          <TimeSeriesChart
            title="审核处理耗时"
            unit="ms"
            :points="statsPoints"
            :series="latencySeries"
            :show-mean="true"
            aria-label="近 5 小时审核平均与峰值耗时趋势"
          />
        </div>
      </section>

      <!-- 第 4 层：处置分布 + 识别链路 & 接口延迟 -->
      <section class="bottom-grid">
        <article class="panel metric-panel">
          <div class="panel-head">
            <div class="section-heading">
              <span class="section-icon"><el-icon><DataAnalysis /></el-icon></span>
              <div><span class="panel-kicker">Last 5 Hours</span><b>处置结构与分时段分布</b></div>
            </div>
            <el-select v-model="selectedGroup" size="small" class="group-select" @change="loadHistory">
              <el-option label="全部群组" value="all" />
              <el-option v-for="g in groupOptions" :key="g.id" :label="g.name" :value="String(g.id)" />
            </el-select>
          </div>

          <StateBlock v-if="historyLoading" state="loading" compact :rows="2" title="正在读取统计" />
          <StateBlock v-else-if="!historyBuckets.length" state="empty" compact title="暂无可用统计" text="最近 5 小时没有处置记录。" />
          <div v-else class="dist-visual">
            <DonutChart
              :segments="decisionSegments"
              :total="decisionTotal"
              center-label="5h 处置"
              :size="116"
              :thickness="13"
            />
            <div class="dist-bars">
              <StackedColumns :columns="stackedHistoryCols" :series="decisionSeries" :height="112" />
            </div>
          </div>
          <div class="dist-foot">
            <span><i class="ban"></i>封禁 {{ decisionPct(historyTotals.bans) }}</span>
            <span><i class="vote"></i>投票 {{ decisionPct(historyTotals.votes) }}</span>
            <span><i class="warn"></i>警告 {{ decisionPct(historyTotals.warns) }}</span>
            <small>{{ historySource }}</small>
          </div>
        </article>

        <article class="panel pipeline-api-panel">
          <div class="panel-head">
            <div class="section-heading">
              <span class="section-icon"><el-icon><Filter /></el-icon></span>
              <div><span class="panel-kicker">Pipeline &amp; Upstream</span><b>识别链路与接口延迟</b></div>
            </div>
            <button type="button" class="link-btn" @click="$router.push('/audit?tab=logs')">实时日志 <el-icon><ArrowRight /></el-icon></button>
          </div>

          <div class="pipeline-compact">
            <div v-for="(p, i) in pipelineNodes" :key="p.name" class="p-step" :class="p.tone">
              <span class="p-ico"><el-icon><component :is="p.icon" /></el-icon></span>
              <b>{{ p.name }}</b>
              <small>{{ p.desc }}</small>
              <em v-if="i < pipelineNodes.length - 1">›</em>
            </div>
          </div>

          <div v-if="tgApiStats.length" class="api-rows">
            <div v-for="item in tgApiStats" :key="item.name" class="api-row">
              <code>{{ item.name }}</code>
              <div class="api-bar-track" :title="`P50 ${item.p50}ms / P95 ${item.p95}ms · 成功率 ${item.rateText}`">
                <i class="api-p95" :style="{ width: `${item.p95Pct}%` }"></i>
                <i class="api-p50" :style="{ width: `${item.p50Pct}%` }"></i>
              </div>
              <span class="api-lat">{{ item.p50 }}/{{ item.p95 }}ms</span>
              <span class="api-rate" :class="item.rateTone">{{ item.rateShort }}</span>
            </div>
          </div>
          <StateBlock v-else state="empty" compact title="暂无接口遥测" text="产生上游调用后展示 P50/P95 延迟。" />
        </article>
      </section>
    </template>
  </div>
</template>

<script setup>
import { ref, computed } from 'vue'
import { ArrowRight, ChatDotRound, Collection, Connection, Cpu, DataAnalysis, Filter, MagicStick, Odometer, Warning } from '@element-plus/icons-vue'
import { api } from '../../api'
import { useConsoleStore } from '../../stores/console'
import { usePolling } from '../../composables/usePolling'
import { useRequestGuard } from '../../composables/useRequestGuard'
import { pushSample, seriesOf } from '../../composables/useSeriesBuffer'
import StateBlock from '../../components/StateBlock.vue'
import Sparkline from '../../components/viz/Sparkline.vue'
import DonutChart from '../../components/viz/DonutChart.vue'
import StackedColumns from '../../components/viz/StackedColumns.vue'
import ActivityRibbon from '../../components/viz/ActivityRibbon.vue'
import TimeSeriesChart from '../../components/viz/TimeSeriesChart.vue'

const consoleStore = useConsoleStore()
const overview = ref({})
const model = ref({})
const runtime = ref({ ok: false, metrics: null })
const performance = ref({})
const history = ref({ buckets: [], totals: {} })
const selectedGroup = ref('all')
const historyLoading = ref(false)
const loading = ref(false)
const error = ref('')

const historyRequest = useRequestGuard()
const overviewRequest = useRequestGuard()

const metrics = computed(() => runtime.value.metrics || consoleStore.metrics || {})
const groupOptions = computed(() => overview.value.groups || consoleStore.groups || [])
const hasData = computed(() => !!(overview.value.groupCount || metrics.value.messages || performance.value.generatedAt))
const historyBuckets = computed(() => Array.isArray(history.value.buckets) ? history.value.buckets : [])
const historyTotals = computed(() => ({ messages: 0, warns: 0, bans: 0, votes: 0, aiCalls: 0, total: 0, ...(history.value.totals || {}) }))
const historySource = computed(() => (history.value.source === 'decision_logs' ? '单群组处置统计' : '全部群组 5 分钟汇总'))
const statsPoints = computed(() => Array.isArray(history.value?.points) ? history.value.points : [])

const cpuSeries = computed(() => seriesOf('host_cpu'))
const memSeries = computed(() => seriesOf('host_mem'))
const netSeries = computed(() => seriesOf('net_rx'))
const msgSpark = computed(() => statsPoints.value.map(p => Number(p.messages || 0)))
const dispSpark = computed(() => statsPoints.value.map(p => Number(p.dispositions || 0)))
const latSpark = computed(() => statsPoints.value.map(p => Number(p.handlerAvgMs || 0)))
const msgPeak = computed(() => Math.max(0, ...msgSpark.value))

const ACTIVITY_STATES = [
  { key: 'idle', label: '空闲', color: 'var(--vi-border-strong)' },
  { key: 'msg', label: '正常消息', color: 'var(--vi-brand)' },
  { key: 'ai', label: 'AI 复核', color: 'var(--vi-violet)' },
  { key: 'disp', label: '触发处置', color: 'var(--vi-danger)' },
]
const activitySlots = computed(() => statsPoints.value.map((p, idx) => {
  const disp = Number(p.dispositions || 0)
  const ai = Number(p.aiCalls || 0)
  const msg = Number(p.messages || 0)
  const state = disp > 0 ? 'disp' : ai > 0 ? 'ai' : msg > 0 ? 'msg' : 'idle'
  return {
    key: `${p.label}-${idx}`,
    label: `${p.label} · 5 分钟窗口`,
    state,
    rows: [
      { label: '消息', value: `${msg} 条`, color: 'var(--vi-brand)' },
      { label: '处置', value: `${disp} 次`, color: 'var(--vi-danger)' },
      { label: 'AI 复核', value: `${ai} 次`, color: 'var(--vi-violet)' },
      { label: '平均耗时', value: `${Number(p.handlerAvgMs || 0).toFixed(0)} ms`, color: 'var(--vi-accent-2)' },
    ],
  }
}))
const activityStats = computed(() => {
  const pts = statsPoints.value
  const activeCount = pts.filter(p => (p.messages || 0) > 0 || (p.dispositions || 0) > 0).length
  const dispSlots = pts.filter(p => (p.dispositions || 0) > 0).length
  const aiSlots = pts.filter(p => (p.aiCalls || 0) > 0).length
  return [
    { label: '活跃占比', value: pts.length ? `${Math.round((activeCount / pts.length) * 100)}%` : '—' },
    { label: '处置窗口', value: `${dispSlots} 槽`, tone: dispSlots > 0 ? 'danger' : '' },
    { label: 'AI 窗口', value: `${aiSlots} 槽` },
  ]
})

const trafficSeries = [
  { key: 'messages', label: '消息', color: 'var(--vi-brand)', area: true },
  { key: 'dispositions', label: '处置', color: 'var(--vi-danger)' },
  { key: 'aiCalls', label: 'AI 复核', color: 'var(--vi-violet)', style: 'dashed' },
]
function trafficExtraTip(pt) {
  return [{ label: '明细', value: `封 ${pt.bans || 0} / 警 ${pt.warns || 0} / 投 ${pt.votes || 0}`, color: 'var(--vi-chart-vote)' }]
}
const latencySeries = [
  { key: 'handlerAvgMs', label: '平均耗时', color: 'var(--vi-accent-2)', area: true },
  { key: 'handlerMaxMs', label: '峰值耗时', color: 'var(--vi-warning)', style: 'dashed' },
]

const decisionTotal = computed(() => historyTotals.value.total || 0)
const decisionSegments = computed(() => [
  { key: 'bans', label: '封禁', value: Number(historyTotals.value.bans || 0), color: 'var(--vi-chart-ban)' },
  { key: 'votes', label: '投票', value: Number(historyTotals.value.votes || 0), color: 'var(--vi-chart-vote)' },
  { key: 'warns', label: '警告', value: Number(historyTotals.value.warns || 0), color: 'var(--vi-chart-warn)' },
])
const decisionSeries = [
  { key: 'bans', label: '封禁', color: 'var(--vi-chart-ban)' },
  { key: 'votes', label: '投票', color: 'var(--vi-chart-vote)' },
  { key: 'warns', label: '警告', color: 'var(--vi-chart-warn)' },
]
const stackedHistoryCols = computed(() => historyBuckets.value.map(item => ({
  key: item.at || item.label,
  label: item.label,
  sub: `${item.messages || 0} 条消息`,
  parts: { bans: Number(item.bans || 0), votes: Number(item.votes || 0), warns: Number(item.warns || 0) },
})))
function decisionPct(v) {
  return decisionTotal.value ? `${Math.round(((Number(v) || 0) / decisionTotal.value) * 100)}%` : '0%'
}

const pipelineNodes = [
  { name: '归一化', desc: '变体/零宽', icon: MagicStick, tone: 'blue' },
  { name: '本地规则', desc: 'AC/SimHash', icon: Filter, tone: 'green' },
  { name: '行为画像', desc: '跨群/重复', icon: Connection, tone: 'amber' },
  { name: 'AI 复核', desc: '主备模型', icon: Cpu, tone: 'violet' },
  { name: '风险处置', desc: '封禁/投票', icon: Warning, tone: 'red' },
]

const tgApiStats = computed(() => {
  const methods = runtime.value.operations?.telegram || performance.value.operations?.telegram || {}
  const list = Object.entries(methods)
    .map(([name, m]) => {
      const attempts = Number(m?.attempts || 0)
      const success = Number(m?.success || 0)
      const p50 = Math.round(Number(m?.p50Ms || 0))
      const p95 = Math.round(Number(m?.p95Ms || 0))
      const rate = attempts ? (success / attempts) * 100 : 100
      return { name, attempts, p50, p95, rate }
    })
    .filter(x => x.attempts >= 5)
    .sort((a, b) => b.attempts - a.attempts)
    .slice(0, 4)
  const maxMs = Math.max(1000, ...list.map(x => x.p95))
  return list.map(x => ({
    ...x,
    p50Pct: Math.min(100, Math.round((x.p50 / maxMs) * 100)),
    p95Pct: Math.min(100, Math.round((x.p95 / maxMs) * 100)),
    rateText: `${x.rate.toFixed(1)}% (${fmtNum(x.attempts)}次)`,
    rateShort: `${x.rate.toFixed(1)}%`,
    rateTone: x.rate < 90 ? 'is-danger' : x.rate < 97 ? 'is-warn' : 'is-ok',
  }))
})

const networkHealthy = computed(() => !!performance.value.connectivity?.telegram && !!performance.value.connectivity?.control)
// C28：仅统计真正的传输/上游故障（timeouts/eof/rateLimited/http5xx），
// 排除 403 Forbidden（用户拉黑机器人）与 400 Bad Request（消息已被提前删除）等正常业务拒绝，避免误报「需排查」。
const transportFailuresOf = item => Number(item?.timeouts || 0) + Number(item?.eof || 0) + Number(item?.rateLimited || 0) + Number(item?.http5xx || 0)
const reliabilityLabel = computed(() => {
  const op = performance.value.operations || {}
  const telegram = Object.values(op.telegram || {})
  const failures = telegram.reduce((sum, item) => sum + transportFailuresOf(item), 0)
  const attempts = telegram.reduce((sum, item) => sum + Number(item.attempts || 0), 0)
  if (performance.value.engine?.adminCache?.stale) return '需关注'
  const recentFailure = telegram.some(item => transportFailuresOf(item) > 0 && item.lastAt && Date.now() - Date.parse(item.lastAt) < 5 * 60 * 1000)
  if (recentFailure && failures / Math.max(1, attempts) > 0.1) return '异常'
  return '稳定'
})
const modelRuntimeLabel = computed(() => {
  const item = performance.value.model || {}
  if (Number(item.openCircuits || 0) > 0) return '熔断'
  if (Number(item.busyRejects || 0) > 0) return '有压力'
  return '稳定'
})
const engineTone = computed(() => ((!networkHealthy.value || reliabilityLabel.value === '异常') ? 'danger' : reliabilityLabel.value === '需关注' ? 'warn' : ''))
const aiCardTone = computed(() => ((metrics.value.degraded || modelRuntimeLabel.value === '熔断') ? 'danger' : modelRuntimeLabel.value === '有压力' ? 'warn' : ''))
const handlerAvgVal = computed(() => {
  const ms = Number(performance.value.engine?.window?.handlerAvgMs ?? metrics.value.handlerAvgMs)
  return Number.isFinite(ms) ? ms.toFixed(0) : '—'
})
const handlerMaxLabel = computed(() => {
  const ms = Number(performance.value.engine?.window?.handlerMaxMs || metrics.value.handlerMaxMs || 0)
  return ms > 0 ? `${ms.toFixed(0)}ms` : '—'
})
const freshness = computed(() => (performance.value.generatedAt ? `更新于 ${new Date(performance.value.generatedAt).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit' })}` : '等待采样'))
const cpuTone = computed(() => { const v = Number(performance.value.host?.cpuPercent); return v >= 90 ? 'danger' : v >= 75 ? 'warn' : undefined })
const memTone = computed(() => { const v = Number(performance.value.host?.memoryUsedPercent); return v >= 90 ? 'danger' : v >= 80 ? 'warn' : undefined })

function fmtNum(v) { const n = Number(v); return Number.isFinite(n) ? n.toLocaleString('zh-CN') : '—' }
function pctNum(v) { return Number.isFinite(Number(v)) ? Number(v).toFixed(1) : '—' }
function pct(v) { return Number.isFinite(Number(v)) ? `${Number(v).toFixed(1)}%` : '0%' }
function bytesSplit(v) { const n = Number(v); if (!Number.isFinite(n) || n < 0) return ['—', '']; const u = ['B', 'KB', 'MB', 'GB', 'TB']; let x = n, i = 0; while (x >= 1024 && i < u.length - 1) { x /= 1024; i++ } return [x.toFixed(i < 2 ? 0 : 1), u[i]] }
function bytes(v) { const [n, u] = bytesSplit(v); return u ? `${n} ${u}` : '—' }
function bytesNum(v) { return bytesSplit(v)[0] }
function bytesUnit(v) { return bytesSplit(v)[1] }
function rate(v) { const value = bytes(v); return value === '—' ? '—' : `${value}/s` }

async function loadHistory() {
  const selected = selectedGroup.value
  const request = historyRequest.begin()
  historyLoading.value = true
  try {
    const data = await api.runtimeHistory(selected === 'all' ? '' : selected)
    if (request.isCurrent() && selectedGroup.value === selected && data?.ok) history.value = data
  } finally {
    if (request.isCurrent()) historyLoading.value = false
  }
}

async function load() {
  const selected = selectedGroup.value
  const request = overviewRequest.begin()
  loading.value = true
  const [o, m, r, p, h] = await Promise.allSettled([
    api.overview(),
    api.model(),
    api.runtime(),
    api.performance(),
    api.runtimeHistory(selected === 'all' ? '' : selected),
  ])
  if (!request.isCurrent()) return
  if (o.status === 'fulfilled') overview.value = o.value
  if (m.status === 'fulfilled') model.value = m.value
  runtime.value = r.status === 'fulfilled' ? r.value : { ok: false, metrics: null }
  if (p.status === 'fulfilled') {
    performance.value = p.value || {}
    pushSample('host_cpu', p.value?.host?.cpuPercent)
    pushSample('host_mem', p.value?.host?.memoryUsedPercent)
    pushSample('net_rx', p.value?.host?.networkRxBps)
  }
  if (selectedGroup.value === selected && h.status === 'fulfilled' && h.value?.ok) history.value = h.value
  error.value = [o, r, p].every(x => x.status === 'rejected') ? '无法读取运行数据，请确认机器人 Control API 在线。' : ''
  loading.value = false
}

usePolling(load, 30000)
</script>

<style scoped>
.engine-strip { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
.engine-card {
  position: relative; overflow: hidden; display: flex; flex-direction: column; gap: 10px;
  padding: 12px 15px; border-radius: 11px; border: 1px solid var(--vi-border);
  background: var(--vi-surface-glass); backdrop-filter: blur(10px); box-shadow: var(--vi-shadow-1);
}
.engine-card::before { content: ""; position: absolute; inset: 0 0 auto 0; height: 2px; background: linear-gradient(90deg, transparent, var(--vi-brand), transparent); opacity: .4; }
.engine-card:nth-child(2)::before { background: linear-gradient(90deg, transparent, var(--vi-violet), transparent); }
.engine-card[data-tone="warn"] { border-color: var(--vi-warning-border); background: linear-gradient(160deg, var(--vi-surface) 0%, var(--vi-warning-bg) 100%); }
.engine-card[data-tone="danger"] { border-color: var(--vi-danger-border); background: linear-gradient(160deg, var(--vi-surface) 0%, var(--vi-danger-bg) 100%); }
.engine-head, .engine-foot { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; }
.engine-id { display: inline-flex; align-items: center; gap: 8px; min-width: 0; }
.engine-id b { font-size: 13.5px; font-weight: 650; color: var(--vi-text); white-space: nowrap; }
.engine-id code { font-family: var(--vi-font-mono); font-size: 11.5px; color: var(--vi-text-3); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.engine-icon { width: 24px; height: 24px; border-radius: 6px; display: inline-grid; place-items: center; flex: none; }
.engine-icon.is-brand { color: var(--vi-brand); background: var(--vi-brand-soft); border: 1px solid var(--vi-brand-soft-border); }
.engine-icon.is-violet { color: var(--vi-violet); background: var(--vi-violet-bg); border: 1px solid var(--vi-violet-border); }
.engine-meta { font-size: 11.5px; color: var(--vi-text-3); font-variant-numeric: tabular-nums; }
.engine-meta b { color: var(--vi-text-2); font-family: var(--vi-font-num); font-weight: 600; }
.engine-links { display: inline-flex; align-items: center; gap: 5px; }
.mini-nav {
  display: inline-flex; align-items: center; height: 26px; padding: 0 9px; border-radius: 6px;
  border: 1px solid var(--vi-border); background: var(--vi-surface); color: var(--vi-text-2);
  font-size: 11.5px; font-weight: 500; cursor: pointer;
  transition: var(--vi-transition-control), transform var(--vi-dur-instant) ease;
}
.mini-nav:hover { border-color: var(--vi-border-strong); background: var(--vi-surface-2); color: var(--vi-text); }
.mini-nav:active { transform: translateY(.5px); }
.mini-nav.is-accent { color: var(--vi-violet); border-color: var(--vi-violet-border); background: var(--vi-violet-bg); font-weight: 600; }
.mini-nav.is-accent:hover { border-color: var(--vi-violet); }

.section-bar { display: flex; align-items: center; justify-content: space-between; gap: 8px; margin: 2px 2px -2px; font-size: 11.5px; }
.section-bar-title { display: inline-flex; align-items: center; gap: 7px; font-weight: 600; color: var(--vi-text-2); }
.section-bar-title::before { content: ""; width: 3px; height: 11px; border-radius: 2px; background: linear-gradient(180deg, var(--vi-brand), var(--vi-accent-2)); }
.section-bar-hint { font-size: 11px; color: var(--vi-text-3); }

.studio-kpi-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; }
.studio-kpi-grid .kpi-card { min-height: 114px; }
.studio-kpi-grid .kpi-card.is-clickable { cursor: pointer; transition: var(--vi-transition-control), transform var(--vi-dur-fast) ease; }
.studio-kpi-grid .kpi-card.is-clickable:hover { border-color: var(--vi-brand-soft-border); box-shadow: var(--vi-shadow-2); transform: translateY(-1px); }
.kpi-main { display: flex; align-items: flex-end; justify-content: space-between; gap: 8px; min-height: 36px; margin: 10px 0 6px; min-width: 0; }
.kpi-val-wrap { display: inline-flex; align-items: baseline; gap: 4px; min-width: 0; }
.kpi-val-wrap strong { margin: 0; }
.kpi-unit { font-size: 12.5px; font-weight: 500; color: var(--vi-text-3); white-space: nowrap; }
.studio-kpi-grid .kpi-card small { margin-top: auto; }
.studio-kpi-grid .kpi-track { margin-top: auto; }

.telemetry-row { display: grid; grid-template-columns: minmax(272px, .9fr) minmax(0, 2.1fr); gap: 12px; align-items: stretch; }
.ribbon-panel { padding: 13px 16px 12px; }
.trend-pair { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }

.bottom-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; align-items: stretch; }
.metric-panel, .pipeline-api-panel { display: flex; flex-direction: column; }
.group-select { width: 128px; }
.dist-visual { flex: 1; display: flex; align-items: center; gap: 18px; padding: 14px 18px 10px; }
.dist-bars { flex: 1; min-width: 0; }
.dist-foot {
  display: flex; align-items: center; gap: 14px; flex-wrap: wrap;
  padding: 9px 18px; border-top: 1px solid var(--vi-border);
  font-size: 11px; color: var(--vi-text-3); font-variant-numeric: tabular-nums;
}
.dist-foot span { display: inline-flex; align-items: center; gap: 5px; }
.dist-foot i { width: 7px; height: 7px; border-radius: 2px; }
.dist-foot .ban { background: var(--vi-chart-ban); }
.dist-foot .vote { background: var(--vi-chart-vote); }
.dist-foot .warn { background: var(--vi-chart-warn); }
.dist-foot small { margin-left: auto; }

.pipeline-compact { display: flex; align-items: stretch; gap: 10px; padding: 12px 16px 10px; border-bottom: 1px solid var(--vi-border); }
.p-step {
  position: relative; flex: 1 1 0; min-width: 0; display: grid; justify-items: center; gap: 2px;
  padding: 8px 4px; border-radius: 8px; border: 1px solid var(--vi-border); background: var(--vi-surface-2); text-align: center;
}
.p-ico { width: 26px; height: 26px; border-radius: 6px; display: inline-grid; place-items: center; border: 1px solid var(--vi-border); margin-bottom: 2px; }
.p-step.blue .p-ico { color: var(--vi-info); background: var(--vi-info-bg); border-color: var(--vi-info-border); }
.p-step.green .p-ico { color: var(--vi-success); background: var(--vi-success-bg); border-color: var(--vi-success-border); }
.p-step.amber .p-ico { color: var(--vi-warning); background: var(--vi-warning-bg); border-color: var(--vi-warning-border); }
.p-step.violet .p-ico { color: var(--vi-violet); background: var(--vi-violet-bg); border-color: var(--vi-violet-border); }
.p-step.red .p-ico { color: var(--vi-danger); background: var(--vi-danger-bg); border-color: var(--vi-danger-border); }
.p-step b { font-size: 11.5px; font-weight: 600; color: var(--vi-text); }
.p-step small { font-size: 10px; color: var(--vi-text-3); }
.p-step em { position: absolute; right: -8px; top: 50%; transform: translateY(-50%); font-style: normal; font-size: 13px; color: var(--vi-text-3); pointer-events: none; z-index: 1; }

.api-rows { flex: 1; display: grid; align-content: center; gap: 9px; padding: 12px 16px 14px; }
.api-row { display: grid; grid-template-columns: 118px minmax(0, 1fr) 88px 44px; align-items: center; gap: 10px; }
.api-row code { font-family: var(--vi-font-mono); font-size: 11.5px; color: var(--vi-text); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.api-bar-track { position: relative; height: 7px; border-radius: 999px; background: var(--vi-track); overflow: hidden; }
.api-p95 { position: absolute; inset: 0 auto 0 0; border-radius: 999px; background: color-mix(in srgb, var(--vi-accent-2) 34%, transparent); }
.api-p50 { position: absolute; inset: 0 auto 0 0; border-radius: 999px; background: var(--vi-brand); }
.api-lat { text-align: right; font-family: var(--vi-font-num); font-size: 11px; color: var(--vi-text-3); white-space: nowrap; }
.api-rate { text-align: right; font-family: var(--vi-font-num); font-size: 11px; font-weight: 600; }
.api-rate.is-ok { color: var(--vi-success); }
.api-rate.is-warn { color: var(--vi-warning); }
.api-rate.is-danger { color: var(--vi-danger); }

@media (max-width: 1240px) { .telemetry-row { grid-template-columns: minmax(0, 1fr); } }
@media (max-width: 1000px) {
  .engine-strip, .studio-kpi-grid, .trend-pair, .bottom-grid { grid-template-columns: minmax(0, 1fr); }
  .dist-visual { flex-direction: column; align-items: stretch; }
  .pipeline-compact { flex-wrap: wrap; }
}
</style>
