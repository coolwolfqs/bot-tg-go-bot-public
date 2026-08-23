<template>
  <section class="card logs-card">
    <header class="logs-header module-hero module-hero--compact">
      <div class="log-heading module-hero-main">
        <span class="log-icon module-icon"><FluentIcon name="logs" :size="24" /></span>
        <div class="log-title">
          <span class="module-kicker">LIVE SERVICE LOG</span>
          <h2>运行日志</h2>
          <small>机器人审核服务 · tg-bot-go.service</small>
        </div>
      </div>
      <div class="log-actions">
        <div class="line-control">
          <span class="toolbar-label">最近</span>
          <el-radio-group v-model="lines" class="line-group" size="small" @change="load">
            <el-radio-button :value="100">100 行</el-radio-button>
            <el-radio-button :value="300">300 行</el-radio-button>
            <el-radio-button :value="800">800 行</el-radio-button>
          </el-radio-group>
        </div>
        <el-button class="refresh-button" size="small" @click="load"><el-icon><Refresh /></el-icon>刷新</el-button>
        <el-checkbox v-model="auto" class="auto-check" size="small">自动刷新</el-checkbox>
      </div>
    </header>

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
      <span class="count"><b>{{ filtered.length }}</b><i>/</i>{{ all.length }} 条</span>
    </div>
    <pre class="log-pre">{{ filtered.join('\n') }}</pre>
  </section>
</template>

<script setup>
import { ref, computed, onMounted, onBeforeUnmount } from 'vue'
import { api } from '../api'
import FluentIcon from '../components/FluentIcon.vue'

const lines = ref(300)
const all = ref([])
const filter = ref('')
const kind = ref('all')
const auto = ref(false)
let timer = null

function matchesKind(line) {
  if (kind.value === 'all') return true
  if (kind.value === 'network') return /(EOF|timeout|deadline|TLS|回调应答|网络|request failed)/i.test(line)
  if (kind.value === 'delete') return /删除|delete|清理/i.test(line)
  if (kind.value === 'action') return /动作队列|动作|restrict|ban|unban|unrestrict/i.test(line)
  if (kind.value === 'decision') return /审核|投票|封禁|警告|敏感词|AI判定|运行事件/i.test(line)
  if (kind.value === 'learning') return /学习|规则|ChangeSet|关键词|分析周期/i.test(line)
  return true
}

const filtered = computed(() => all.value.filter(l => (!filter.value || l.includes(filter.value)) && matchesKind(l)))

async function load() {
  try {
    const d = await api.logs(lines.value)
    all.value = d.lines || []
  } catch { }
}

onMounted(() => {
  load()
  timer = setInterval(() => { if (auto.value) load() }, 10000)
})
onBeforeUnmount(() => clearInterval(timer))
</script>

<style scoped>
.logs-card{overflow:hidden}
.logs-header{display:flex;align-items:center;justify-content:space-between;gap:24px;padding:22px 22px 20px;border-bottom:1px solid var(--border)}
.log-heading{display:flex;align-items:center;gap:11px;min-width:0}
.log-icon{display:inline-flex;align-items:center;justify-content:center;flex:0 0 36px;width:36px;height:36px;border-radius:10px;background:var(--accent-soft);color:var(--accent);font-size:calc(17px * var(--ui-font-scale, 1))}
.log-title span,.log-title h2,.log-title small{display:block}
.log-title h2{font-size:calc(18px * var(--ui-font-scale, 1));line-height:1.25;margin:5px 0 5px;letter-spacing:-.2px}
.log-title small{font-size:calc(11px * var(--ui-font-scale, 1));color:var(--text-3);line-height:1.4}
.log-actions{display:flex;align-items:center;justify-content:flex-end;gap:12px;flex-wrap:wrap}
.line-control{display:flex;align-items:center;gap:8px;padding:5px 6px 5px 11px;border:1px solid var(--border);border-radius:9px;background:var(--surface-2)}
.toolbar-label{font-size:calc(11px * var(--ui-font-scale, 1));color:var(--text-3);white-space:nowrap}
.line-group :deep(.el-radio-button__inner){padding:7px 11px;font-size:calc(11px * var(--ui-font-scale, 1));color:var(--text-2);background:var(--surface);border-color:var(--border-strong);box-shadow:none}
.line-group :deep(.el-radio-button__original-radio:checked + .el-radio-button__inner){color:#fff;background:var(--accent);border-color:var(--accent);box-shadow:-1px 0 0 0 var(--accent)}
.refresh-button{display:inline-flex;align-items:center;gap:5px;height:34px;padding:0 12px!important;font-size:calc(11px * var(--ui-font-scale, 1))!important}
.auto-check{margin-left:0;padding:7px 9px;border:1px solid var(--border);border-radius:8px;background:var(--surface-2)}
.filter-row{display:flex;align-items:center;gap:10px;padding:16px 22px 14px}
.filter-input{width:min(340px,100%)}
.filter-input :deep(.el-input__inner){font-size:calc(11px * var(--ui-font-scale, 1))}
.filter-input :deep(.el-input__prefix){color:var(--text-3)}
.kind-select{width:140px}
.count{display:inline-flex;align-items:center;gap:5px;margin-left:auto;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1));white-space:nowrap}
.count b{color:var(--text-2);font-size:calc(12px * var(--ui-font-scale, 1))}
.count i{font-style:normal;color:var(--border-strong)}
.log-pre{margin:0 22px 22px;background:#0b1220;color:#b9c8df;border:1px solid #22304a;border-radius:10px;padding:18px 20px;line-height:1.78;font-size:calc(12.5px * var(--ui-font-scale, 1));max-height:650px;overflow:auto;white-space:pre-wrap;word-break:break-word;box-shadow:inset 0 1px 8px rgba(0,0,0,.2)}
@media(max-width:900px){.logs-header{align-items:flex-start;flex-direction:column}.log-actions{width:100%;justify-content:flex-start}}
@media(max-width:600px){.logs-header{padding:18px 16px 16px}.log-actions{display:grid;grid-template-columns:1fr auto;width:100%;gap:9px}.line-control{grid-column:1/-1;padding:5px 6px 5px 9px}.line-group{flex:1}.line-group :deep(.el-radio-button){flex:1}.line-group :deep(.el-radio-button__inner){width:100%;padding-left:5px;padding-right:5px}.auto-check{justify-self:end}.filter-row{align-items:stretch;flex-wrap:wrap;padding:13px 16px 11px}.filter-input{width:100%}.kind-select{width:calc(100% - 56px)}.count{margin-left:auto;align-self:center}.log-pre{margin:0 16px 16px;padding:14px;font-size:calc(11.5px * var(--ui-font-scale, 1));line-height:1.7}}
</style>
<style scoped>
@media (max-width: 800px) {
  .log-pre {
    overflow-x: hidden;
    overflow-y: auto;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    word-break: break-word;
  }
}
</style>
