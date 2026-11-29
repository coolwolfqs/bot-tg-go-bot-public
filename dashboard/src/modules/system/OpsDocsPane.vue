<template>
  <div class="ops-pane">
    <!-- 运行就绪自检与配置备份 -->
    <section class="card checklist-card">
      <div class="card-head">
        <div class="section-heading">
          <span class="section-icon"><el-icon><CircleCheck /></el-icon></span>
          <div>
            <b>系统自检与配置备份</b>
            <small>检查运行前置条件，或导出完整配置 JSON 备份。</small>
          </div>
        </div>
        <div class="head-actions">
          <el-button size="small" @click="downloadBackup"><el-icon><Download /></el-icon>导出备份</el-button>
          <el-button size="small" text :loading="loading" @click="loadChecks"><el-icon><Refresh /></el-icon>重新检查</el-button>
        </div>
      </div>

      <StateBlock v-if="loading && !status.checks.length" state="loading" compact title="正在执行就绪检查" :rows="3" />
      <StateBlock v-else-if="checkError" state="error" compact :text="checkError" @retry="loadChecks" />
      <template v-else-if="status.checks.length">
        <div class="readiness-band">
          <RingGauge :value="readyPct" :tone="blockingCount ? 'danger' : readyPct === 100 ? 'ok' : 'warn'" :size="44" :stroke-width="5" label="就绪进度" />
          <div class="readiness-meta">
            <div class="readiness-head">
              <b>已通过 {{ passedCount }} / {{ status.checks.length }} 项检查</b>
              <span class="kpi-pill" :class="blockingCount ? 'danger' : readyPct === 100 ? 'ok' : 'warn'">
                {{ blockingCount ? `${blockingCount} 项阻塞` : readyPct === 100 ? '全部就绪' : `${advisoryCount} 项建议` }}
              </span>
            </div>
            <SegmentBar :segments="checkSegments" :height="5" />
          </div>
        </div>
        <div class="check-grid">
          <div v-for="item in status.checks" :key="item.key" class="check-item">
            <span class="check-ico" :class="{ ok: item.ok }"><el-icon><CircleCheckFilled v-if="item.ok" /><WarningFilled v-else /></el-icon></span>
            <div><b>{{ item.label }}</b><small>{{ item.ok ? '已满足' : (item.blocking ? '阻塞运行' : '建议完成') }}</small></div>
            <el-tag size="small" :type="item.ok ? 'success' : item.blocking ? 'danger' : 'warning'" effect="plain">
              {{ item.ok ? '通过' : item.blocking ? '必需' : '建议' }}
            </el-tag>
          </div>
        </div>
      </template>
    </section>

    <!-- 规则文档与能力参考 -->
    <section class="card docs-card">
      <div class="card-head">
        <div class="sub-tabs" role="tablist">
          <button type="button" role="tab" :aria-selected="docTab === 'rules'" :class="{ active: docTab === 'rules' }" @click="docTab = 'rules'">规则与架构文档</button>
          <button type="button" role="tab" :aria-selected="docTab === 'pipeline'" :class="{ active: docTab === 'pipeline' }" @click="docTab = 'pipeline'">判定处理路径</button>
          <button type="button" role="tab" :aria-selected="docTab === 'modules'" :class="{ active: docTab === 'modules' }" @click="docTab = 'modules'">能力清单 <em>{{ modules.length }}</em></button>
        </div>
        <el-radio-group v-if="docTab === 'rules'" v-model="docName" size="small" @change="loadDoc">
          <el-radio-button value="MODERATION_RULES">审核规则</el-radio-button>
          <el-radio-button value="ARCHITECTURE">系统架构</el-radio-button>
          <el-radio-button value="MECE_TAXONOMY">词库监测</el-radio-button>
          <el-radio-button value="OPEN_SOURCE_OPERATIONS">运维发布</el-radio-button>
        </el-radio-group>
      </div>

      <div v-if="docTab === 'rules'" class="card-body">
        <StateBlock v-if="docLoading" state="loading" title="正在读取文档" :rows="5" />
        <StateBlock v-else-if="docError" state="error" :text="docError" @retry="loadDoc" />
        <div v-else class="md" v-html="html"></div>
      </div>

      <div v-else-if="docTab === 'pipeline'" class="card-body">
        <div class="vi-table-scroll desktop-table-shell">
          <el-table class="vi-table" :data="pipeline" size="small" stripe>
            <el-table-column label="#" width="46" align="center"><template #default="{ row }"><span class="vi-mono muted">{{ row.n }}</span></template></el-table-column>
            <el-table-column prop="name" label="判定层" width="170" />
            <el-table-column prop="desc" label="证据" min-width="280" />
            <el-table-column label="动作" width="150" align="center"><template #default="{ row }"><el-tag :type="actType(row.act)" size="small" effect="light">{{ row.act }}</el-tag></template></el-table-column>
          </el-table>
        </div>
        <div class="mobile-cards">
          <article v-for="row in pipeline" :key="row.n || row.name" class="mobile-data-card">
            <div class="mobile-card-head"><b>{{ row.n }} · {{ row.name }}</b><el-tag :type="actType(row.act)" size="small" effect="light">{{ row.act }}</el-tag></div>
            <small class="muted">{{ row.desc }}</small>
          </article>
        </div>
      </div>

      <div v-else class="card-body">
        <StateBlock v-if="!modules.length" state="empty" compact title="暂无已公布模块" />
        <div v-else class="cap-grid">
          <article v-for="item in modules" :key="item.id || item.name" class="cap-tile">
            <div class="cap-head"><b>{{ item.name }}</b><el-tag size="small" effect="plain">{{ item.scope }}</el-tag></div>
            <div class="cap-tags"><span>风险 {{ item.risk }}</span><span>{{ item.reload }}</span></div>
          </article>
        </div>
      </div>
    </section>
  </div>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { CircleCheck, CircleCheckFilled, Download, Refresh, WarningFilled } from '@element-plus/icons-vue'
import { api } from '../../api'
import { pipeline as fallbackPipeline } from '../../data/pipeline'
import StateBlock from '../../components/StateBlock.vue'
import RingGauge from '../../components/viz/RingGauge.vue'
import SegmentBar from '../../components/viz/SegmentBar.vue'
import { renderSafeMarkdown } from '../../utils/markdown'
import { useRequestGuard } from '../../composables/useRequestGuard'

const status = ref({ ready: false, checks: [] })
const modules = ref([])
const pipeline = ref(fallbackPipeline)
const loading = ref(false)
const checkError = ref('')
const docTab = ref('rules')
const docName = ref('MODERATION_RULES')
const html = ref('')
const docLoading = ref(false)
const docError = ref('')

const checkGuard = useRequestGuard()
const docGuard = useRequestGuard()

const passedCount = computed(() => status.value.checks.filter(c => c.ok).length)
const blockingCount = computed(() => status.value.checks.filter(c => !c.ok && c.blocking).length)
const advisoryCount = computed(() => status.value.checks.filter(c => !c.ok && !c.blocking).length)
const readyPct = computed(() => (status.value.checks.length ? Math.round((passedCount.value / status.value.checks.length) * 100) : 0))
const checkSegments = computed(() => [
  { key: 'ok', label: '通过', value: passedCount.value, color: 'var(--vi-success)' },
  { key: 'block', label: '阻塞', value: blockingCount.value, color: 'var(--vi-danger)' },
  { key: 'adv', label: '建议', value: advisoryCount.value, color: 'var(--vi-warning)' },
])

function actType(act) {
  if (!act || act === '-') return 'info'
  const s = act.toLowerCase()
  if (act.includes('封禁') || s.includes('ban')) return 'danger'
  if (act.includes('投票') || act.includes('警告') || s.includes('vote') || s.includes('warn')) return 'warning'
  if (act.includes('跳过') || act.includes('放行') || s.includes('allow')) return 'success'
  return 'info'
}

async function loadChecks() {
  const req = checkGuard.begin()
  loading.value = true
  try {
    const [ready, cap] = await Promise.all([api.setupStatus(), api.capabilities()])
    if (!req.isCurrent()) return
    status.value = ready || { ready: false, checks: [] }
    modules.value = cap.data?.modules || []
    const rules = cap.data?.rules
    pipeline.value = Array.isArray(rules) && rules.length
      ? rules.map(r => ({ n: r.order, name: r.name || r.id, desc: r.evidence, act: (r.actions || []).join(' / ') }))
      : fallbackPipeline
    checkError.value = ''
  } catch (e) {
    if (req.isCurrent()) checkError.value = e.response?.data?.error || '自检读取失败'
  } finally {
    if (req.isCurrent()) loading.value = false
  }
}

async function loadDoc() {
  const target = docName.value
  const req = docGuard.begin()
  docLoading.value = true
  docError.value = ''
  try {
    const d = await api.doc(target)
    if (req.isCurrent() && docName.value === target) html.value = renderSafeMarkdown(d.text || '', { breaks: false })
  } catch (e) {
    if (req.isCurrent() && docName.value === target) { html.value = ''; docError.value = e.response?.data?.error || '文档读取失败' }
  } finally {
    if (req.isCurrent() && docName.value === target) docLoading.value = false
  }
}

async function downloadBackup() {
  const data = await api.setupBackup()
  const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' })
  const a = document.createElement('a')
  a.href = URL.createObjectURL(blob)
  a.download = `tg-go-bot-backup-v${data.version || 0}.json`
  a.click()
  URL.revokeObjectURL(a.href)
}

onMounted(() => { loadChecks(); loadDoc() })
</script>

<style scoped>
.ops-pane { display: grid; gap: 14px; }
.checklist-card, .docs-card { overflow: hidden; }
.readiness-band { display: flex; align-items: center; gap: 14px; padding: 12px 16px; border-bottom: 1px solid var(--vi-border); background: var(--vi-surface-2); }
.readiness-meta { flex: 1; display: grid; gap: 8px; min-width: 0; }
.readiness-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.readiness-head b { font-size: 13px; color: var(--vi-text); }

.check-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(260px, 1fr)); gap: 8px; padding: 12px 16px 14px; }
.check-item { display: flex; align-items: center; gap: 10px; padding: 9px 11px; border-radius: 9px; border: 1px solid var(--vi-border); background: var(--vi-surface-2); }
.check-item > div { flex: 1 1 auto; min-width: 0; }
.check-item b { display: block; font-size: 12.5px; color: var(--vi-text); }
.check-item small { font-size: 11px; color: var(--vi-text-3); }
.check-ico { font-size: 16px; color: var(--vi-warning); display: inline-flex; }
.check-ico.ok { color: var(--vi-success); }

.cap-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(210px, 1fr)); gap: 10px; }
.cap-tile { padding: 10px 12px; border-radius: 9px; border: 1px solid var(--vi-border); background: var(--vi-surface-2); display: grid; gap: 6px; }
.cap-head { display: flex; align-items: center; justify-content: space-between; gap: 6px; }
.cap-head b { font-size: 12.5px; color: var(--vi-text); }
.cap-tags { display: flex; gap: 6px; font-size: 11px; color: var(--vi-text-3); font-family: var(--vi-font-mono); }
</style>
