<template>
  <div class="logs-pane">
    <section v-if="all.length && !logError" class="panel log-pulse-card" aria-label="日志分钟级密度">
      <div class="log-pulse-head">
        <div class="log-viz-title">
          <b>分钟级事件脉冲</b>
          <small>{{ minuteSpanLabel }}</small>
        </div>
        <div class="log-filter-chips" role="group" aria-label="快捷类型筛选">
          <button type="button" class="vi-chip" :aria-pressed="kind === 'all'" @click="kind = 'all'"><i class="sw sw-norm"></i>全部 <b>{{ all.length }}</b></button>
          <button type="button" class="vi-chip" :aria-pressed="kind === 'action'" @click="toggleKind('action')"><i class="sw sw-act"></i>处置 <b>{{ logSummary.actions }}</b></button>
          <button type="button" class="vi-chip" :aria-pressed="kind === 'network'" @click="toggleKind('network')"><i class="sw sw-err"></i>异常 <b>{{ logSummary.errors }}</b></button>
          <button type="button" class="vi-chip" :aria-pressed="kind === 'decision'" @click="toggleKind('decision')"><i class="sw sw-dec"></i>审核 <b>{{ logSummary.decisions }}</b></button>
        </div>
      </div>
      <StackedColumns v-if="minuteColumns.length" :columns="minuteColumns" :series="minuteSeries" :height="72" />
    </section>

    <section class="card logs-card">
      <div class="filter-row">
        <el-input v-model="filter" class="filter-input" placeholder="过滤关键词，如 投票、封禁、简介" clearable>
          <template #prefix><el-icon><Search /></el-icon></template>
        </el-input>
        <el-select v-model="kind" class="kind-select">
          <el-option label="全部类型" value="all" />
          <el-option label="网络调用" value="network" />
          <el-option label="删除失败" value="delete" />
          <el-option label="处置动作" value="action" />
          <el-option label="审核决策" value="decision" />
          <el-option label="学习周期" value="learning" />
        </el-select>
        <el-radio-group v-model="lines" @change="load">
          <el-radio-button :value="100">100 行</el-radio-button>
          <el-radio-button :value="300">300 行</el-radio-button>
          <el-radio-button :value="800">800 行</el-radio-button>
        </el-radio-group>
        <div class="view-mode-pills" role="group" aria-label="日志展示模式">
          <button type="button" :aria-pressed="viewMode === 'structured'" @click="viewMode = 'structured'">结构化</button>
          <button type="button" :aria-pressed="viewMode === 'raw'" @click="viewMode = 'raw'">原始</button>
        </div>
        <div class="right-tools">
          <label class="vi-toggle-pill"><el-checkbox v-model="auto" size="small">自动</el-checkbox></label>
          <el-button :loading="loading" aria-label="刷新日志" @click="load"><el-icon><Refresh /></el-icon>刷新</el-button>
          <el-button :disabled="!filtered.length" @click="copyLogs">{{ copied ? '已复制' : '复制' }}</el-button>
          <span class="count"><b>{{ filtered.length }}</b>/{{ all.length }}</span>
        </div>
      </div>

      <StateBlock v-if="loading && !all.length" state="loading" title="正在读取运行日志" :rows="5" />
      <StateBlock v-else-if="logError" state="error" :text="logError" @retry="load" />
      <StateBlock v-else-if="!filtered.length" state="empty" :title="all.length ? '没有匹配的日志行' : '暂无日志输出'" :text="all.length ? '调整关键词或类型筛选后重试。' : '服务产生事件后将显示在这里。'">
        <el-button v-if="all.length" size="small" @click="filter = ''; kind = 'all'">清空筛选</el-button>
      </StateBlock>

      <div v-else-if="viewMode === 'structured'" class="log-structured" role="log" aria-label="结构化运行日志">
        <div v-for="(item, idx) in structuredLogs" :key="idx" class="log-row" :class="`tone-${item.tone}`">
          <span class="log-dot"></span>
          <time class="log-time">{{ item.time }}</time>
          <span class="log-tag" :class="`tone-${item.tone}`">{{ item.tag }}</span>
          <div class="log-content">
            <template v-if="item.chips.length">
              <span v-for="(c, ci) in item.chips" :key="ci" class="log-chip" :class="c.tone ? `is-${c.tone}` : ''">
                <em v-if="c.k">{{ c.k }}</em>{{ c.v }}
              </span>
            </template>
            <span v-if="item.text" class="log-msg">{{ item.text }}</span>
          </div>
        </div>
      </div>

      <pre v-else class="log-pre">{{ filtered.join('\n') }}</pre>

      <el-collapse v-if="logError && logErrorDetail" class="error-detail">
        <el-collapse-item title="技术详情（已脱敏）" name="detail">
          <p class="error-detail-text">{{ logErrorDetail }}</p>
        </el-collapse-item>
      </el-collapse>
    </section>
  </div>
</template>

<script setup>
import { ref, computed, onMounted } from 'vue'
import { Refresh, Search } from '@element-plus/icons-vue'
import { api } from '../../api'
import { usePolling } from '../../composables/usePolling'
import { useRequestGuard } from '../../composables/useRequestGuard'
import StateBlock from '../../components/StateBlock.vue'
import StackedColumns from '../../components/viz/StackedColumns.vue'

const lines = ref(300)
const all = ref([])
const filter = ref('')
const kind = ref('all')
const viewMode = ref('structured')
const auto = ref(false)
const loading = ref(false)
const copied = ref(false)
const logError = ref('')
const logErrorDetail = ref('')
const logRequest = useRequestGuard()
let copyTimer

function toggleKind(target) { kind.value = kind.value === target ? 'all' : target }

async function copyLogs() {
  try {
    await navigator.clipboard.writeText(filtered.value.join('\n'))
    copied.value = true
    clearTimeout(copyTimer)
    copyTimer = setTimeout(() => { copied.value = false }, 1800)
  } catch { /* ignore */ }
}

function sanitizeErrorDetail(raw) {
  return String(raw || '')
    .replace(/\bBearer\s+[^\s,;]+/ig, 'Bearer [已隐藏]')
    .replace(/(token|api[_-]?key|password|secret)\s*[:=]\s*[^\s,;]+/ig, '$1=[已隐藏]')
    .replace(/(?:\/[\w.@+-]+){3,}/g, '[路径已省略]')
    .replace(/\s+/g, ' ').trim().slice(0, 240)
}

function matchesKind(line) {
  if (kind.value === 'all') return true
  if (kind.value === 'network') return /(EOF|timeout|deadline|TLS|回调应答|网络|request failed|Forbidden|failed)/i.test(line)
  if (kind.value === 'delete') return /删除|delete|清理/i.test(line)
  if (kind.value === 'action') return /动作队列|动作|restrict|ban|unban|unrestrict/i.test(line)
  if (kind.value === 'decision') return /审核|投票|封禁|警告|敏感词|AI判定|运行事件/i.test(line)
  if (kind.value === 'learning') return /学习|规则|ChangeSet|关键词|分析周期/i.test(line)
  return true
}

const filtered = computed(() => all.value.filter(l => (!filter.value || l.includes(filter.value)) && matchesKind(l)))

const TYPE_MAP = { action: '执行', decision: '判定', scoring: '评分', appeal: '申诉', captcha: '验证' }
const ACT_MAP = { ban: '封禁', restrict: '禁言', unrestrict: '解禁言', unban: '解封', warn: '警告', vote: '投票', delete: '删除', final: '终判', allow: '放行' }
const ERR_RE = /(EOF|timeout|deadline|Forbidden|failed|circuit open|error|失败|异常)/i
const ACT_RE = /("action":"(?:ban|restrict|unrestrict|unban|warn|vote)"|封禁|禁言|跨群同步)/i
const BAN_RE = /("action":"ban"|封禁)/i

function parseLogLine(line) {
  const tm = line.match(/(\d{2}:\d{2}:\d{2})/)
  const time = tm ? tm[1] : '--:--:--'
  const jsonIdx = line.indexOf('[运行事件] {')
  if (jsonIdx >= 0) {
    try {
      const obj = JSON.parse(line.slice(jsonIdx + '[运行事件] '.length))
      const tag = TYPE_MAP[obj.type] || obj.type || '事件'
      const act = ACT_MAP[obj.action] || obj.action || ''
      const out = ACT_MAP[obj.outcome] || obj.outcome || ''
      const isErr = obj.outcome === 'failed' || ERR_RE.test(String(obj.detail || ''))
      const isBan = obj.action === 'ban' || obj.outcome === 'ban'
      const isWarn = isErr || obj.action === 'restrict' || obj.action === 'warn' || obj.action === 'vote'
      const tone = isBan || isErr ? 'danger' : isWarn ? 'warn' : 'ok'
      const chips = []
      if (act) chips.push({ k: '', v: out && out !== act ? `${act} → ${out}` : act, tone })
      if (obj.userId) chips.push({ k: '用户', v: String(obj.userId) })
      if (obj.chatId) chips.push({ k: '群', v: String(obj.chatId) })
      if (obj.durationMs != null) chips.push({ k: '耗时', v: `${obj.durationMs}ms` })
      return { time, tag, tone, chips, text: obj.detail ? String(obj.detail) : '' }
    } catch { /* fallback */ }
  }
  const statIdx = line.indexOf('[运行统计] {')
  if (statIdx >= 0) {
    try {
      const s = JSON.parse(line.slice(statIdx + '[运行统计] '.length))
      const chips = [
        { k: '消息', v: String(s.messages ?? 0) },
        { k: '封禁', v: String(s.bans ?? 0), tone: (s.bans || 0) > 0 ? 'danger' : '' },
        { k: '警告', v: String(s.warns ?? 0), tone: (s.warns || 0) > 0 ? 'warn' : '' },
        { k: 'AI', v: String(s.aiCalls ?? 0) },
        { k: '平均', v: `${Math.round(Number(s.handlerAvgMs || 0))}ms` },
        { k: '峰值', v: `${Math.round(Number(s.handlerMaxMs || 0))}ms` },
      ]
      return { time, tag: '运行统计', tone: s.degraded ? 'danger' : 'info', chips, text: `队列 ${s.queueDepth ?? 0} · 失败率 ${s.aiFailRate || '0.0%'}` }
    } catch { /* fallback */ }
  }
  const bodyMatch = line.match(/\d{2}:\d{2}:\d+\.\d+\s+(\[[^\]]*\])?\s*(.*)$/)
  const rawTag = bodyMatch?.[1]?.slice(1, -1) || ''
  const text = (bodyMatch?.[2] || line).trim()
  const isErr = ERR_RE.test(line), isBan = BAN_RE.test(line), isAct = ACT_RE.test(line)
  const tone = isErr || isBan ? 'danger' : isAct ? 'warn' : /验证码|欢迎/.test(rawTag) ? 'info' : 'neutral'
  return { time, tag: rawTag || (isErr ? '异常' : '日志'), tone, chips: [], text }
}

const logSummary = computed(() => {
  let actions = 0, errors = 0, decisions = 0
  for (const line of all.value) {
    if (ACT_RE.test(line)) actions++
    if (ERR_RE.test(line)) errors++
    if (/评分|判定|审核|AI/.test(line)) decisions++
  }
  return { actions, errors, decisions }
})

const minuteSeries = [
  { key: 'norm', label: '常规', color: 'var(--vi-brand)' },
  { key: 'act', label: '处置', color: 'var(--vi-chart-ban)' },
  { key: 'err', label: '异常', color: 'var(--vi-warning)' },
]
const minuteColumns = computed(() => {
  const buckets = new Map()
  for (const line of all.value) {
    const m = line.match(/(\d{2}:\d{2}):\d{2}/)
    if (!m) continue
    const key = m[1]
    if (!buckets.has(key)) buckets.set(key, { key, label: key, parts: { norm: 0, act: 0, err: 0 } })
    const b = buckets.get(key)
    if (ERR_RE.test(line)) b.parts.err++
    else if (ACT_RE.test(line)) b.parts.act++
    else b.parts.norm++
  }
  return [...buckets.values()].slice(-14)
})
const minuteSpanLabel = computed(() => (minuteColumns.value.length ? `${minuteColumns.value[0].label} → ${minuteColumns.value.at(-1).label} · 最近 ${minuteColumns.value.length} 分钟` : '等待日志时间戳'))
const structuredLogs = computed(() => [...filtered.value].reverse().map(parseLogLine))

async function load() {
  const requestedLines = lines.value
  const request = logRequest.begin()
  loading.value = true
  try {
    const d = await api.logs(requestedLines)
    if (!request.isCurrent() || lines.value !== requestedLines) return
    if (d?.error) {
      all.value = []
      logError.value = '运行日志读取失败，请确认机器人服务在线。'
      logErrorDetail.value = sanitizeErrorDetail(d.error)
      return
    }
    all.value = Array.isArray(d?.lines) ? d.lines : []
    logError.value = ''
    logErrorDetail.value = ''
  } catch (e) {
    if (!request.isCurrent() || lines.value !== requestedLines) return
    all.value = []
    logError.value = e.response?.data?.error ? '运行日志读取失败，请确认机器人服务在线。' : '无法连接管理服务，请检查网络或登录状态。'
    logErrorDetail.value = sanitizeErrorDetail(e.response?.data?.error || e.message)
  } finally {
    if (request.isCurrent() && lines.value === requestedLines) loading.value = false
  }
}

onMounted(load)
usePolling(() => (auto.value ? load() : Promise.resolve()), 10000, { immediate: false })
</script>

<style scoped>
.logs-pane { display: grid; gap: 12px; }
.log-pulse-card { padding: 12px 16px 10px; display: grid; gap: 10px; }
.log-pulse-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; }
.log-viz-title { display: flex; align-items: baseline; gap: 8px; }
.log-viz-title b { font-size: 13px; font-weight: 650; color: var(--vi-text); }
.log-viz-title small { font-size: 11px; color: var(--vi-text-3); font-family: var(--vi-font-num); }
.log-filter-chips { display: inline-flex; flex-wrap: wrap; gap: 6px; }
.sw { width: 7px; height: 7px; border-radius: 2px; flex: none; }
.sw-norm { background: var(--vi-brand); }
.sw-act { background: var(--vi-chart-ban); }
.sw-err { background: var(--vi-warning); }
.sw-dec { background: var(--vi-chart-violet); }

.logs-card { overflow: hidden; }
.filter-row {
  display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
  padding: 11px 14px; border-bottom: 1px solid var(--vi-border); background: var(--vi-surface-2);
}
.filter-input { width: min(250px, 100%); }
.kind-select { width: 124px; }
.right-tools { margin-left: auto; display: inline-flex; align-items: center; gap: 8px; }
.count { font-family: var(--vi-font-num); font-size: 11.5px; color: var(--vi-text-3); padding-left: 2px; }
.count b { color: var(--vi-text); }

.view-mode-pills {
  display: inline-flex; align-items: center; height: var(--vi-control-h); padding: 2px; gap: 2px;
  border-radius: var(--vi-radius-md); background: var(--vi-seg-bg); border: 1px solid var(--vi-border);
}
.view-mode-pills button {
  height: 100%; padding: 0 10px; border: 1px solid transparent; border-radius: 6px; background: transparent;
  color: var(--vi-text-3); font-size: 11.5px; font-weight: 500; cursor: pointer;
  transition: var(--vi-transition-control);
}
.view-mode-pills button:hover { color: var(--vi-text); }
.view-mode-pills button[aria-pressed="true"] {
  background: var(--vi-surface); border-color: var(--vi-border-strong); color: var(--vi-text);
  font-weight: 600; box-shadow: 0 1px 3px rgba(15, 23, 42, .08);
}

.log-structured { max-height: 620px; overflow-y: auto; font-size: 12px; }
.log-row { display: grid; grid-template-columns: 8px 64px 82px minmax(0, 1fr); align-items: start; gap: 8px; padding: 7px 14px; border-bottom: 1px solid var(--vi-border-subtle); }
.log-row:hover { background: var(--vi-surface-2); }
.log-row.tone-danger { background: color-mix(in srgb, var(--vi-danger-bg) 42%, transparent); }
.log-dot { width: 6px; height: 6px; border-radius: 50%; background: var(--vi-dot-idle); margin-top: 7px; }
.log-row.tone-danger .log-dot { background: var(--vi-dot-error); }
.log-row.tone-warn .log-dot { background: var(--vi-dot-warn); }
.log-row.tone-ok .log-dot { background: var(--vi-dot-ok); }
.log-row.tone-info .log-dot { background: var(--vi-dot-live); }
.log-time { font-family: var(--vi-font-num); font-size: 11.5px; line-height: 20px; color: var(--vi-text-3); }
.log-tag {
  display: inline-block; text-align: center; font-size: 10.5px; font-weight: 600; line-height: 18px;
  padding: 0 6px; border-radius: 4px; background: var(--vi-neutral-bg); color: var(--vi-neutral);
  border: 1px solid var(--vi-neutral-border); overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
}
.log-tag.tone-danger { background: var(--vi-danger-bg); color: var(--vi-danger); border-color: var(--vi-danger-border); }
.log-tag.tone-warn { background: var(--vi-warning-bg); color: var(--vi-warning); border-color: var(--vi-warning-border); }
.log-tag.tone-ok { background: var(--vi-success-bg); color: var(--vi-success); border-color: var(--vi-success-border); }
.log-tag.tone-info { background: var(--vi-info-bg); color: var(--vi-info); border-color: var(--vi-info-border); }
.log-content { display: flex; align-items: baseline; flex-wrap: wrap; gap: 5px; min-width: 0; }
.log-chip {
  display: inline-flex; align-items: baseline; gap: 4px; padding: 1px 6px; border-radius: 4px;
  font-family: var(--vi-font-mono); font-size: 11px; background: var(--vi-surface-2); color: var(--vi-text-2); border: 1px solid var(--vi-border);
}
.log-chip em { font-style: normal; color: var(--vi-text-3); font-family: var(--vi-font-sans); }
.log-chip.is-danger { background: var(--vi-danger-bg); color: var(--vi-danger); border-color: var(--vi-danger-border); font-weight: 600; }
.log-chip.is-warn { background: var(--vi-warning-bg); color: var(--vi-warning); border-color: var(--vi-warning-border); font-weight: 600; }
.log-chip.is-ok { background: var(--vi-success-bg); color: var(--vi-success); border-color: var(--vi-success-border); font-weight: 600; }
.log-msg { color: var(--vi-text-2); overflow-wrap: anywhere; line-height: 1.5; }

.log-pre {
  max-height: 620px; overflow: auto; padding: 14px 16px;
  background: var(--vi-code-bg); color: var(--vi-code-text);
  font-family: var(--vi-font-mono); font-size: 11.5px; line-height: 1.65; white-space: pre-wrap; word-break: break-all;
}
.error-detail { margin: 0 16px 14px; }
.error-detail-text { font-family: var(--vi-font-mono); font-size: 11px; color: var(--vi-text-3); overflow-wrap: anywhere; }

@media (max-width: 720px) {
  .right-tools { margin-left: 0; width: 100%; justify-content: flex-end; }
  .log-row { grid-template-columns: 8px 60px minmax(0, 1fr); }
  .log-tag { grid-column: 3; justify-self: start; }
  .log-content { grid-column: 2 / -1; }
}
</style>
