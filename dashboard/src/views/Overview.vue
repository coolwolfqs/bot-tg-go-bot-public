<template>
  <div class="overview-page">
    <section class="overview-intro card module-hero module-hero--compact">
      <div class="module-hero-main"><span class="module-icon"><FluentIcon name="dashboard" :size="24" /></span><div><span class="module-kicker">OPERATIONS OVERVIEW</span><h2>机器人运行概览</h2><p>识别链路、模型运行、服务状态和最近处置统一查看。</p></div></div>
      <el-tag effect="plain"><el-icon><Refresh /></el-icon>实时采样</el-tag>
    </section>
    <section class="kpi-grid">
      <article v-for="s in statList" :key="s.label" class="kpi-card">
        <div class="kpi-top"><span>{{ s.label }}</span><el-icon :style="{ color: s.color }"><component :is="s.icon" /></el-icon></div>
        <strong>{{ s.value }}</strong><small>{{ s.note }}</small>
      </article>
    </section>

    <section class="performance-grid">
      <article class="performance-card"><div><span>HOST CPU</span><strong>{{ pct(performance.host?.cpuPercent) }}</strong></div><div class="meter"><i :style="{width: pct(performance.host?.cpuPercent)}"></i></div><small>Linux 主机利用率 · {{ freshness }}</small></article>
      <article class="performance-card"><div><span>HOST MEMORY</span><strong>{{ pct(performance.host?.memoryUsedPercent) }}</strong></div><div class="meter"><i :style="{width: pct(performance.host?.memoryUsedPercent)}"></i></div><small>{{ bytes(performance.host?.memoryUsedBytes) }} / {{ bytes(performance.host?.memoryTotalBytes) }}</small></article>
      <article class="performance-card"><div><span>NETWORK</span><strong>{{ networkHealthy ? '通畅' : '异常' }}</strong></div><div class="network-rate"><b>↓ {{ rate(performance.host?.networkRxBps) }}</b><b>↑ {{ rate(performance.host?.networkTxBps) }}</b></div><small>Telegram {{ online(performance.connectivity?.telegram) }} · AI {{ online(performance.connectivity?.ai) }}</small></article>
      <article class="performance-card"><div><span>BOT PROCESS</span><strong>{{ bytes(performance.process?.rssBytes) }}</strong></div><div class="network-rate"><b>{{ performance.process?.goroutines ?? '—' }} goroutines</b><b>AI {{ performance.engine?.aiQueueDepth ?? '—' }}/{{ performance.engine?.aiQueueCapacity ?? '—' }}</b></div><small>投票 {{ performance.engine?.voteActionDepth ?? '—' }}/{{ performance.engine?.voteActionCapacity ?? '—' }} · 删除待处理 {{ performance.engine?.deletePending ?? '—' }} · 失败 {{ performance.engine?.deleteFailures ?? '—' }}</small></article>
      <article class="performance-card"><div><span>RELIABILITY</span><strong>{{ reliabilityLabel }}</strong></div><div class="network-rate"><b>动作 {{ performance.engine?.actionPending ?? 0 }}</b><b>失败 {{ performance.engine?.actionFailures ?? 0 }}</b></div><small>审核 max {{ Number(performance.engine?.window?.handlerMaxMs || 0).toFixed(0) }}ms · 管理员缓存 {{ performance.engine?.adminCache?.stale ? '需刷新' : '正常' }}</small></article>
      <article class="performance-card"><div><span>MODEL RUNTIME</span><strong>{{ modelRuntimeLabel }}</strong></div><div class="network-rate"><b>并发 {{ performance.model?.inFlight ?? 0 }}/{{ performance.model?.concurrency ?? '—' }}</b><b>排队 {{ performance.model?.queueDepth ?? 0 }}/{{ performance.model?.queueCapacity ?? '—' }}</b></div><small>回退 {{ performance.model?.fallbacks ?? 0 }} · 格式异常 {{ performance.model?.invalidResponses ?? 0 }} · 过载 {{ performance.model?.busyRejects ?? 0 }}</small></article>
    </section>

    <section class="main-grid">
      <article class="panel pipeline-panel">
        <div class="panel-head"><div><span class="panel-kicker">DECISION ENGINE</span><h2>识别流水线</h2></div><span class="healthy"><i></i>运行健康</span></div>
        <div class="pipeline-visual">
          <div v-for="(p, i) in pipeline" :key="p.name" class="pipeline-node" :class="p.tone">
            <div class="node-icon"><el-icon><component :is="p.icon" /></el-icon></div><b>{{ p.name }}</b><span>{{ p.desc }}</span>
            <em v-if="i < pipeline.length - 1">›</em>
          </div>
        </div>
        <div class="engine-footer"><span>本地规则优先，AI 异步复核</span><span>队列 {{ metrics.queueDepth ?? '—' }} / 512</span></div>
      </article>

      <article class="panel model-panel">
        <div class="panel-head"><div><span class="panel-kicker">ACTIVE MODEL</span><h2>模型与网关</h2></div><el-button text type="primary" @click="$router.push('/model')">配置</el-button></div>
        <div class="model-main"><div class="model-status-dot"></div><div><strong>{{ model.AI_MODEL || '—' }}</strong><span>主审核模型</span></div></div>
        <div class="model-lines"><div><span>备用模型</span><b>{{ model.AI_MODEL_FALLBACK || '—' }}</b></div><div><span>网关地址</span><b class="mono">{{ model.API_BASE || '—' }}</b></div></div>
        <div class="model-health"><span>AI 调用失败率</span><strong>{{ metrics.aiFailRate || '0.0%' }}</strong><div class="health-bar"><i :style="{ width: failWidth }"></i></div></div>
      </article>
    </section>

    <section class="metric-grid">
      <article class="panel metric-panel"><div class="panel-head"><div><span class="panel-kicker">LAST 5 HOURS</span><h2>处置概览</h2></div><div class="metric-tools"><el-select v-model="selectedGroup" size="small" class="group-select" @change="loadHistory"><el-option label="全部群组" value="all" /><el-option v-for="g in groupOptions" :key="g.id" :label="g.name" :value="String(g.id)" /></el-select><span class="metric-time">实时统计</span></div></div><div class="decision-chart"><div class="donut" :style="donutStyle"><span>{{ decisionTotal }}</span><small>处置</small></div><div class="legend"><div><i class="ban"></i><span>封禁</span><b>{{ historyTotals.bans }}</b></div><div><i class="vote"></i><span>投票</span><b>{{ historyTotals.votes }}</b></div><div><i class="warn"></i><span>警告</span><b>{{ historyTotals.warns }}</b></div></div></div><div class="history-timeline"><div class="timeline-head"><span>最近 5 小时</span><span>处置量</span></div><div v-if="historyLoading" class="empty timeline-empty">正在读取实时统计…</div><div v-else-if="!historyBuckets.length" class="empty timeline-empty">暂无可用统计数据</div><div v-for="item in historyBuckets" v-else :key="item.at" class="timeline-row"><div class="timeline-label"><time>{{ item.label }}</time><small>{{ item.messages }} 条消息</small></div><div class="timeline-track"><i :style="{ width: barWidth(item.bans) }" class="ban"></i><i :style="{ width: barWidth(item.votes) }" class="vote"></i><i :style="{ width: barWidth(item.warns) }" class="warn"></i></div><b>{{ item.total }}</b></div><div class="timeline-legend"><span><i class="ban"></i>封禁</span><span><i class="vote"></i>投票</span><span><i class="warn"></i>警告</span><small>{{ historySource }}</small></div></div></article>
      <article class="panel activity-panel"><div class="panel-head"><div><span class="panel-kicker">LIVE EVENT STREAM</span><h2>实时动态</h2></div><button class="link-btn" @click="$router.push('/logs')">查看全部 <el-icon><ArrowRight /></el-icon></button></div><div class="event-list"><div v-for="(l, i) in recent.slice(-12).reverse()" :key="l + i" class="event"><i :class="eventTone(l)"></i><time>{{ timeOf(l) }}</time><span>{{ textOf(l) }}</span></div><div v-if="!recent.length" class="empty">暂无实时动态</div></div></article>
    </section>

    <section class="service-strip"><div class="service-title"><span class="panel-kicker">SERVICE STATUS</span><h2>服务状态</h2></div><div class="service-item"><i></i><div><b>Telegram Bot</b><span>tg-bot-go · 审核服务</span></div><strong>运行中</strong></div><div class="service-item"><i></i><div><b>Admin Dashboard</b><span>tg-bot-admin · :8099</span></div><strong>运行中</strong></div><div class="service-item"><i></i><div><b>AI Gateway</b><span>{{ model.API_BASE || '未配置' }}</span></div><strong>{{ model.API_BASE ? '已连接' : '待配置' }}</strong></div></section>
  </div>
</template>

<script setup>
import { ref, computed, onMounted, onBeforeUnmount } from 'vue'
import { api } from '../api'
import FluentIcon from '../components/FluentIcon.vue'

const overview = ref({}), model = ref({}), recent = ref([]), runtime = ref({ ok: false, metrics: null }), performance = ref({}), history = ref({ buckets: [], totals: {} }), selectedGroup = ref('all'), historyLoading = ref(false)
let timer = null
const metrics = computed(() => runtime.value.metrics || {})
const groupOptions = computed(() => overview.value.groups || [])
const historyBuckets = computed(() => Array.isArray(history.value.buckets) ? history.value.buckets : [])
const historyTotals = computed(() => ({ messages: 0, warns: 0, bans: 0, votes: 0, aiCalls: 0, total: 0, ...(history.value.totals || {}) }))
const historyMax = computed(() => Math.max(1, ...historyBuckets.value.map(item => item.total || 0)))
const historySource = computed(() => history.value.source === 'decision_logs' ? '单群组按处置日志统计' : '全部群组按 5 分钟统计日志汇总')
const statList = computed(() => [
  { label: '托管群组', value: overview.value.groupCount ?? '—', note: '当前监控群组', icon: 'OfficeBuilding', color: 'var(--brand-1)' },
  { label: '审核词库', value: overview.value.kwTotal ?? '—', note: `短敏感词 ${overview.value.shortSensitive ?? '—'}`, icon: 'Collection', color: 'var(--brand-3)' },
  { label: '近期消息', value: metrics.value.messages ?? '—', note: `缓存命中 ${metrics.value.cacheHits ?? '—'}`, icon: 'ChatDotRound', color: 'var(--brand-4)' },
  { label: 'AI 状态', value: metrics.value.degraded ? '降级' : '正常', note: `失败率 ${metrics.value.aiFailRate || '0.0%'}`, icon: 'Cpu', color: metrics.value.degraded ? 'var(--red)' : 'var(--accent)' },
])
const pipeline = [
  { name: '归一化', desc: '变体 / 零宽', icon: 'MagicStick', tone: 'blue' },
  { name: '本地规则', desc: 'AC / SimHash', icon: 'Filter', tone: 'green' },
  { name: '行为画像', desc: '跨群 / 重复', icon: 'Connection', tone: 'amber' },
  { name: 'AI 复核', desc: '主备模型', icon: 'Cpu', tone: 'violet' },
  { name: '风险处置', desc: '封禁 / 投票', icon: 'Warning', tone: 'red' },
]
const decisionTotal = computed(() => historyTotals.value.total || 0)
const donutStyle = computed(() => `conic-gradient(var(--overview-red) 0 ${ratio(historyTotals.value.bans)}%, var(--overview-amber) ${ratio(historyTotals.value.bans)}% ${ratio(historyTotals.value.bans + historyTotals.value.votes)}%, var(--overview-blue) ${ratio(historyTotals.value.bans + historyTotals.value.votes)}% 100%)`)
const failWidth = computed(() => `${Math.min(100, parseFloat(metrics.value.aiFailRate) || 0)}%`)
const networkHealthy = computed(() => !!performance.value.connectivity?.telegram && !!performance.value.connectivity?.control)
const reliabilityLabel = computed(() => {
  const op = performance.value.operations || {}
  const telegram = Object.values(op.telegram || {})
  const failures = telegram.reduce((sum, item) => sum + Number(item.failures || 0), 0)
  const attempts = telegram.reduce((sum, item) => sum + Number(item.attempts || 0), 0)
  if (performance.value.engine?.adminCache?.stale) return '需关注'
  const recentFailure = telegram.some(item => item.lastAt && Date.now() - Date.parse(item.lastAt) < 5 * 60 * 1000)
  if (recentFailure && failures / Math.max(1, attempts) > .1) return '异常'
  return '稳定'
})
const modelRuntimeLabel = computed(() => {
  const item = performance.value.model || {}
  if (Number(item.openCircuits || 0) > 0) return '熔断'
  if (Number(item.busyRejects || 0) > 0) return '有压力'
  return '稳定'
})
const freshness = computed(() => performance.value.generatedAt ? `更新于 ${new Date(performance.value.generatedAt).toLocaleTimeString('zh-CN',{hour:'2-digit',minute:'2-digit',second:'2-digit'})}` : '等待采样')
function pct(v) { return Number.isFinite(Number(v)) ? `${Number(v).toFixed(1)}%` : '—' }
function bytes(v) { const n=Number(v); if(!Number.isFinite(n)||n<0)return '—'; const units=['B','KB','MB','GB','TB']; let x=n,i=0; while(x>=1024&&i<units.length-1){x/=1024;i++} return `${x.toFixed(i<2?0:1)} ${units[i]}` }
function rate(v) { const value=bytes(v); return value==='—'?'—':`${value}/s` }
function online(v) { return v===true?'通畅':v===false?'异常':'—' }
function ratio(n) { return decisionTotal.value ? (n / decisionTotal.value) * 100 : 0 }
function barWidth(n) { return `${Math.min(100, ((Number(n) || 0) / historyMax.value) * 100)}%` }
function timeOf(line) { const m = line.match(/\d{2}:\d{2}:\d{2}/); return m ? m[0] : '--:--:--' }
function textOf(line) { const m = line.match(/\d{2}:\d{2}:\d+\.\d+\s+(\[[^\]]*\].*)$/); return (m ? m[1] : line).slice(0, 100) }
function eventTone(line) { return line.includes('封禁') ? 'danger' : line.includes('投票') || line.includes('警告') ? 'warn' : 'normal' }
async function loadHistory() { historyLoading.value = true; try { const chatId = selectedGroup.value === 'all' ? '' : selectedGroup.value; const data = await api.runtimeHistory(chatId); if (data?.ok) history.value = data } finally { historyLoading.value = false } }
async function load() { const [o,m,l,r,p,h] = await Promise.allSettled([api.overview(),api.model(),api.logs(30),api.runtime(),api.performance(),api.runtimeHistory(selectedGroup.value === 'all' ? '' : selectedGroup.value)]); if(o.status==='fulfilled')overview.value=o.value; if(m.status==='fulfilled')model.value=m.value; if(l.status==='fulfilled' && l.value.lines?.length)recent.value=l.value.lines; if(r.status==='fulfilled'){runtime.value=r.value; if(!recent.value.length)recent.value=r.value.recent||[]} else runtime.value={ok:false,metrics:null}; if(p.status==='fulfilled')performance.value=p.value||{}; if(h.status==='fulfilled' && h.value?.ok)history.value=h.value }
onMounted(() => { load(); timer = setInterval(load, 30000) })
onBeforeUnmount(() => clearInterval(timer))
</script>

<style scoped>
.overview-page { max-width: 1440px; margin: 0 auto; }
.performance-grid{display:grid;grid-template-columns:repeat(4,1fr);gap:14px;margin:0 0 16px}.performance-card{background:var(--surface);border:1px solid var(--border);border-radius:12px;padding:15px 17px;box-shadow:var(--shadow)}.performance-card>div:first-child{display:flex;align-items:center;justify-content:space-between}.performance-card span{font-size:calc(10px * var(--ui-font-scale, 1));letter-spacing:1.2px;color:var(--text-3);font-weight:700}.performance-card strong{font-size:calc(20px * var(--ui-font-scale, 1))}.performance-card small{display:block;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1));margin-top:9px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}.meter{height:6px;background:var(--surface-2);border-radius:5px;overflow:hidden;margin-top:13px}.meter i{display:block;height:100%;max-width:100%;background:linear-gradient(90deg,#20b486,#4f8cff);border-radius:5px}.network-rate{display:flex;justify-content:space-between;gap:8px;margin-top:13px;color:var(--text-2);font-size:calc(11px * var(--ui-font-scale, 1))}.network-rate b{font-weight:600}
.hero-panel { min-height: 148px; padding: 26px 30px; border-radius: 16px; display:flex; justify-content:space-between; align-items:center; color:#fff; background: radial-gradient(circle at 78% 0%, rgba(90,130,255,.45), transparent 34%), linear-gradient(115deg,#172541,#223b70 55%,#315aa5); box-shadow:0 12px 30px rgba(30,64,120,.18); }
.eyebrow,.panel-kicker { font-size:calc(10px * var(--ui-font-scale, 1)); letter-spacing:1.5px; font-weight:700; opacity:.7; }
.eyebrow i { display:inline-block; width:6px; height:6px; border-radius:50%; background:#68e3b5; margin-right:7px; box-shadow:0 0 0 4px rgba(104,227,181,.12); }
.hero-panel h1 { font-size:calc(28px * var(--ui-font-scale, 1)); letter-spacing:-.5px; margin:10px 0 7px; }.hero-panel p { color:#b9c9e8; font-size:calc(13px * var(--ui-font-scale, 1)); }.hero-actions{display:flex;align-items:center;gap:12px}.live-pill{padding:8px 12px;border:1px solid rgba(255,255,255,.2);border-radius:20px;font-size:calc(12px * var(--ui-font-scale, 1));color:#d8e7ff}.live-pill span{display:inline-block;width:7px;height:7px;border-radius:50%;background:#64e5ad;margin-right:6px}.refresh-btn{border:0;background:#fff;color:#234274;border-radius:8px;padding:9px 13px;font-size:calc(12px * var(--ui-font-scale, 1));cursor:pointer}.kpi-grid{display:grid;grid-template-columns:repeat(4,1fr);gap:14px;margin:16px 0}.kpi-card{background:#fff;border:1px solid #e8edf5;border-radius:12px;padding:17px 18px;box-shadow:0 4px 12px rgba(31,49,80,.035)}.kpi-top{display:flex;justify-content:space-between;color:#78869b;font-size:calc(12px * var(--ui-font-scale, 1))}.kpi-card strong{display:block;font-size:calc(26px * var(--ui-font-scale, 1));letter-spacing:-.5px;margin:9px 0 3px}.kpi-card small{color:#9aa6b7;font-size:calc(11px * var(--ui-font-scale, 1))}.main-grid,.metric-grid{display:grid;grid-template-columns:1.45fr 1fr;gap:14px;margin-bottom:14px}.metric-grid{grid-template-columns:.86fr 1.6fr}.panel{background:#fff;border:1px solid #e8edf5;border-radius:12px;box-shadow:0 4px 12px rgba(31,49,80,.035);overflow:hidden}.panel-head{display:flex;justify-content:space-between;align-items:flex-start;padding:18px 20px 14px}.panel-kicker{color:#9aa7ba}.panel h2{font-size:calc(15px * var(--ui-font-scale, 1));margin-top:5px}.healthy{font-size:calc(11px * var(--ui-font-scale, 1));color:#17a673}.healthy i{display:inline-block;width:6px;height:6px;border-radius:50%;background:#20c997;margin-right:5px}.pipeline-visual{display:flex;align-items:flex-start;padding:22px 20px 17px;gap:4px}.pipeline-node{position:relative;flex:1;text-align:center;min-width:0}.node-icon{width:38px;height:38px;border-radius:11px;display:grid;place-items:center;margin:0 auto 9px}.pipeline-node b{display:block;font-size:calc(12px * var(--ui-font-scale, 1))}.pipeline-node span{display:block;color:#98a4b6;font-size:calc(10px * var(--ui-font-scale, 1));margin-top:4px}.pipeline-node em{position:absolute;right:-6px;top:13px;font-style:normal;font-size:calc(23px * var(--ui-font-scale, 1));color:#cbd4e1}.pipeline-node.blue .node-icon{background:#eaf1ff;color:#4f8cff}.pipeline-node.green .node-icon{background:#e5faf3;color:#20b486}.pipeline-node.amber .node-icon{background:#fff4dc;color:#e5a01a}.pipeline-node.violet .node-icon{background:#efedff;color:#7c83ff}.pipeline-node.red .node-icon{background:#ffebed;color:#ef6b73}.engine-footer{display:flex;justify-content:space-between;border-top:1px solid #f0f3f7;padding:11px 20px;color:#9aa6b7;font-size:calc(11px * var(--ui-font-scale, 1))}.model-main{display:flex;align-items:center;gap:11px;margin:6px 20px 18px}.model-status-dot{width:10px;height:10px;border-radius:50%;background:#20c997;box-shadow:0 0 0 5px #e5faf3}.model-main strong{display:block;font-size:calc(14px * var(--ui-font-scale, 1))}.model-main span{display:block;color:#9aa6b7;font-size:calc(11px * var(--ui-font-scale, 1));margin-top:4px}.model-lines{border-top:1px solid #f0f3f7;border-bottom:1px solid #f0f3f7;padding:8px 20px}.model-lines div{display:flex;justify-content:space-between;gap:10px;padding:6px 0;font-size:calc(11px * var(--ui-font-scale, 1))}.model-lines span{color:#9aa6b7}.model-lines b{font-size:calc(11px * var(--ui-font-scale, 1));max-width:65%;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}.mono{font-family:ui-monospace,monospace;font-weight:400}.model-health{padding:15px 20px;font-size:calc(11px * var(--ui-font-scale, 1));color:#8d9aad}.model-health strong{float:right;color:#43536d}.health-bar{height:5px;background:#eef1f5;border-radius:4px;margin-top:10px;overflow:hidden}.health-bar i{display:block;height:100%;background:#20c997;border-radius:4px}.metric-time{font-size:calc(11px * var(--ui-font-scale, 1));color:#9aa6b7}.decision-chart{display:flex;align-items:center;gap:25px;padding:15px 25px 24px}.donut{width:112px;height:112px;border-radius:50%;display:grid;place-content:center;text-align:center;position:relative;flex:none}.donut:after{content:'';position:absolute;inset:13px;border-radius:50%;background:#fff}.donut span,.donut small{position:relative;z-index:1}.donut span{font-size:calc(24px * var(--ui-font-scale, 1));font-weight:700}.donut small{font-size:calc(10px * var(--ui-font-scale, 1));color:#9aa6b7}.legend{flex:1}.legend div{display:flex;align-items:center;padding:7px 0;font-size:calc(12px * var(--ui-font-scale, 1))}.legend i{width:8px;height:8px;border-radius:3px;margin-right:8px}.legend .ban{background:#ef6b73}.legend .vote{background:#f5a524}.legend .warn{background:#4f8cff}.legend span{color:#8d9aad}.legend b{margin-left:auto}.link-btn{border:0;background:none;color:#4f8cff;font-size:calc(11px * var(--ui-font-scale, 1));cursor:pointer}.event-list{padding:0 20px 15px;max-height:198px;overflow:auto}.event{display:flex;align-items:center;gap:9px;padding:7px 0;border-bottom:1px solid #f2f4f7;font-size:calc(11px * var(--ui-font-scale, 1))}.event i{width:6px;height:6px;border-radius:50%;background:#69a0ff;flex:none}.event i.danger{background:#ef6b73}.event i.warn{background:#f5a524}.event time{color:#a4afbf;font-family:ui-monospace,monospace}.event span{overflow:hidden;text-overflow:ellipsis;white-space:nowrap;color:#56657b}.empty{text-align:center;color:#9aa6b7;padding:30px}.service-strip{display:grid;grid-template-columns:1.2fr repeat(3,1fr);gap:0;align-items:center;background:#fff;border:1px solid #e8edf5;border-radius:12px;margin-bottom:15px}.service-title,.service-item{padding:16px 18px}.service-title{border-right:1px solid #edf0f5}.service-item{display:flex;align-items:center;gap:9px;border-right:1px solid #edf0f5}.service-item:last-child{border:0}.service-item>i{width:7px;height:7px;background:#20c997;border-radius:50%;box-shadow:0 0 0 4px #e5faf3}.service-item b,.service-item span{display:block}.service-item b{font-size:calc(12px * var(--ui-font-scale, 1))}.service-item span{font-size:calc(10px * var(--ui-font-scale, 1));color:#9aa6b7;margin-top:3px;max-width:130px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}.service-item strong{margin-left:auto;color:#17a673;font-size:calc(10px * var(--ui-font-scale, 1));font-weight:500}.service-item strong:last-child{color:#17a673}@media(max-width:950px){.kpi-grid{grid-template-columns:repeat(2,1fr)}.main-grid,.metric-grid{grid-template-columns:1fr}.service-strip{grid-template-columns:1fr 1fr}.service-title{grid-column:1/-1;border-right:0;border-bottom:1px solid #edf0f5}}@media(max-width:600px){.hero-panel{padding:22px;align-items:flex-start;gap:18px;flex-direction:column}.hero-panel h1{font-size:calc(23px * var(--ui-font-scale, 1))}.hero-actions{width:100%;justify-content:space-between}.kpi-grid{grid-template-columns:1fr 1fr}.pipeline-visual{overflow:auto}.pipeline-node{min-width:92px}.service-strip{grid-template-columns:1fr}.service-title{grid-column:auto}.service-item{border-right:0;border-bottom:1px solid #edf0f5}.service-item:last-child{border:0}}
.metric-tools{display:flex;align-items:center;gap:10px}.group-select{width:142px}.metric-grid{align-items:stretch}.metric-panel,.activity-panel{height:100%;box-sizing:border-box}.activity-panel{display:flex;flex-direction:column}.activity-panel .panel-head{flex:none}.activity-panel .event-list{display:flex;flex:1;flex-direction:column;justify-content:space-between;max-height:none;min-height:0}.activity-panel .event{flex:1;min-height:28px}.kpi-grid{margin-top:0}.kpi-card,.panel,.service-strip{background:var(--surface);border-color:var(--border);box-shadow:var(--shadow)}
.kpi-top,.model-main span,.model-lines span,.model-health,.metric-time,.event time,.service-item span{color:var(--text-3)}
.engine-footer,.model-lines,.event,.service-title,.service-item{border-color:var(--border)}
.model-lines b,.model-health strong,.event span{color:var(--text-2)}
.donut:after{background:var(--surface)}.health-bar{background:var(--surface-2)}
.history-timeline{border-top:1px solid var(--border);padding:14px 20px 16px}.timeline-head,.timeline-row{display:grid;grid-template-columns:94px 1fr 34px;align-items:center;gap:10px}.timeline-head{color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1));margin-bottom:8px}.timeline-head span:last-child{text-align:right}.timeline-row{min-height:29px;border-top:1px solid color-mix(in srgb,var(--border) 65%,transparent);font-size:calc(11px * var(--ui-font-scale, 1))}.timeline-label{display:flex;align-items:baseline;gap:6px;min-width:0}.timeline-label time{color:var(--text-2);font-family:ui-monospace,monospace}.timeline-label small{color:var(--text-3);white-space:nowrap}.timeline-track{height:8px;background:var(--surface-2);border-radius:5px;overflow:hidden;display:flex;gap:2px}.timeline-track i{display:block;height:100%;border-radius:5px;min-width:0;transition:width .25s ease}.timeline-track .ban{background:#ef6b73}.timeline-track .vote{background:#f5a524}.timeline-track .warn{background:#4f8cff}.timeline-row>b{text-align:right;color:var(--text-2)}.timeline-legend{display:flex;align-items:center;gap:12px;padding-top:10px;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1))}.timeline-legend span{display:flex;align-items:center;gap:5px}.timeline-legend i{width:7px;height:7px;border-radius:3px}.timeline-legend .ban{background:#ef6b73}.timeline-legend .vote{background:#f5a524}.timeline-legend .warn{background:#4f8cff}.timeline-legend small{margin-left:auto;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}.timeline-empty{padding:18px 0}.el-select{--el-border-color:#dce4f0;--el-border-color-hover:#9ab8ed}@media(max-width:1000px){.performance-grid{grid-template-columns:repeat(2,1fr)}}@media(max-width:600px){.performance-grid{grid-template-columns:1fr}.metric-tools{align-items:flex-end;flex-direction:column;gap:6px}.group-select{width:128px}.timeline-head,.timeline-row{grid-template-columns:84px 1fr 26px}.timeline-label{display:block}.timeline-label small{display:block;margin-top:2px}.timeline-legend small{display:none}}
/* Overview's original visual treatment uses a few intentional light-mode
   literals. Override those surfaces/texts with the shared tokens in dark mode
   so no black-on-dark labels remain. */
.dark .overview-page .kpi-card,.dark .overview-page .panel,.dark .overview-page .service-strip{background:var(--surface);border-color:var(--border);box-shadow:var(--shadow)}
.dark .overview-page .kpi-top,.dark .overview-page .panel-kicker,.dark .overview-page .pipeline-node span,.dark .overview-page .engine-footer,.dark .overview-page .model-main span,.dark .overview-page .model-lines span,.dark .overview-page .model-health,.dark .overview-page .metric-time,.dark .overview-page .event time,.dark .overview-page .empty,.dark .overview-page .service-item span{color:var(--text-3)}
.dark .overview-page .kpi-card strong,.dark .overview-page .panel h2,.dark .overview-page .pipeline-node b,.dark .overview-page .model-main strong,.dark .overview-page .model-lines b,.dark .overview-page .service-item b,.dark .overview-page .timeline-row>b{color:var(--text)}
.dark .overview-page .kpi-card small,.dark .overview-page .event span,.dark .overview-page .legend span,.dark .overview-page .donut small{color:var(--text-2)}
.dark .overview-page .pipeline-node em{color:var(--border-strong)}
.dark .overview-page .pipeline-node.blue .node-icon{background:#1b3156}.dark .overview-page .pipeline-node.green .node-icon{background:#123b35}.dark .overview-page .pipeline-node.amber .node-icon{background:#42351d}.dark .overview-page .pipeline-node.violet .node-icon{background:#30295b}.dark .overview-page .pipeline-node.red .node-icon{background:#4c2732}
.dark .overview-page .model-status-dot{box-shadow:0 0 0 5px #173c36}.dark .overview-page .health-bar{background:var(--surface-2)}.dark .overview-page .donut:after{background:var(--surface)}
.dark .overview-page .service-title,.dark .overview-page .service-item{border-color:var(--border)}.dark .overview-page .service-item>i{box-shadow:0 0 0 4px #173c36}
.dark .overview-page .refresh-btn{background:#e7edf7;color:#172541}.dark .overview-page .event{border-color:var(--border)}
.dark .overview-page .el-select{--el-border-color:var(--border-strong);--el-border-color-hover:var(--accent)}
.performance-grid{grid-template-columns:repeat(3,1fr)}@media(max-width:1000px){.performance-grid{grid-template-columns:repeat(2,1fr)}}@media(max-width:600px){.performance-grid{grid-template-columns:1fr}}
</style>
<style scoped>
@media (max-width: 800px) {
  .pipeline-visual {
    display: grid;
    gap: 0;
    padding: 14px 16px 8px;
    overflow: visible;
  }

  .pipeline-node {
    display: grid;
    grid-template-columns: 38px minmax(0, 1fr);
    grid-template-rows: auto auto;
    column-gap: 11px;
    align-items: center;
    min-width: 0;
    padding: 8px 0 14px;
    text-align: left;
  }

  .pipeline-node .node-icon {
    grid-row: 1 / span 2;
    margin: 0;
  }

  .pipeline-node b,
  .pipeline-node span {
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .pipeline-node b {
    align-self: end;
  }

  .pipeline-node span {
    align-self: start;
    margin-top: 3px;
  }

  .pipeline-node em {
    right: auto;
    left: 14px;
    top: auto;
    bottom: -3px;
    transform: rotate(90deg);
    font-size: 18px;
  }
}
</style>
