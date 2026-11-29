<template>
  <div class="words-pane">
    <StateBlock
      v-if="loadError && !kws.length"
      state="error"
      :title="loadError"
      text="请确认机器人 Control API 在线后重试。未加载成功时不会覆盖当前编辑内容。"
      @retry="load"
    />

    <section v-else class="card words-card">
      <div class="card-head">
        <div class="sub-tabs" role="tablist" aria-label="词表分类">
          <button type="button" role="tab" :aria-selected="tab === 'kw'" :class="{ active: tab === 'kw' }" @click="tab = 'kw'">
            关键词 <em>{{ kws.length }}</em>
          </button>
          <button type="button" role="tab" :aria-selected="tab === 'short'" :class="{ active: tab === 'short' }" @click="tab = 'short'">
            短敏感词 <em>{{ shortSensitive.length }}</em>
          </button>
          <button type="button" role="tab" :aria-selected="tab === 'probe'" :class="{ active: tab === 'probe' }" @click="tab = 'probe'">
            试探词 <em>{{ probeCount }}</em>
          </button>
        </div>

        <div class="head-actions">
          <span class="sync-state" :class="{ dirty, failed: loadError }" role="status" aria-live="polite">
            <i></i>
            <span>{{ loadError ? '读取失败' : dirty ? '有未保存更改' : '已同步' }}</span>
            <small v-if="lastSyncedAt && !dirty">· {{ lastSyncedAt }}</small>
          </span>
          <span class="action-sep" aria-hidden="true"></span>
          <el-button size="small" text :loading="loading" @click="load"><el-icon><Refresh /></el-icon>刷新</el-button>
          <el-button size="small" type="primary" :loading="saving" :disabled="loading || !dirty" @click="save">
            <el-icon><Upload /></el-icon>{{ dirty ? '保存更改' : '已保存' }}
          </el-button>
        </div>
      </div>

      <StateBlock v-if="loading && !kws.length" state="loading" title="正在读取词表" :rows="5" />

      <div v-else-if="tab === 'kw'" class="pane-body">
        <div v-if="kws.length" class="words-viz-row">
          <div class="words-viz-card">
            <div class="viz-card-head">
              <b>分类与档位占比</b>
              <small>点击胶囊快速筛选</small>
            </div>
            <div class="words-donut-row">
              <DonutChart :segments="categorySegments" :total="kws.length" center-label="关键词" :size="92" :thickness="11" />
              <div class="words-donut-meta">
                <div class="quick-pills">
                  <button type="button" class="vi-chip" :aria-pressed="cat === 'ad'" @click="cat = cat === 'ad' ? '' : 'ad'">
                    <i class="swatch" style="background: var(--vi-brand)"></i>广告 / 引流 <b>{{ adCount }}</b>
                  </button>
                  <button type="button" class="vi-chip" :aria-pressed="cat === 'porn'" @click="cat = cat === 'porn' ? '' : 'porn'">
                    <i class="swatch" style="background: var(--vi-chart-violet)"></i>色情 / 招嫖 <b>{{ pornCount }}</b>
                  </button>
                </div>
                <SegmentBar :segments="tierSegments" :height="6" legend />
              </div>
            </div>
          </div>

          <div class="words-viz-card">
            <div class="viz-card-head">
              <b>置信度区间分布</b>
              <small>0.50 投票 · 0.85 直封</small>
            </div>
            <StackedColumns :columns="confidenceBins" :series="binSeries" :height="86" />
          </div>
        </div>

        <div class="keyword-toolbar">
          <div class="keyword-filters">
            <el-input v-model="search" class="search-input" placeholder="搜索关键词或模式" clearable>
              <template #prefix><el-icon><Search /></el-icon></template>
            </el-input>
            <el-select v-model="cat" class="filter-select" placeholder="全部分类" clearable>
              <el-option label="广告 / 引流" value="ad" />
              <el-option label="色情 / 招嫖" value="porn" />
            </el-select>
            <el-select v-model="tier" class="tier-select" placeholder="全部档位" clearable>
              <el-option label="直封 ≥ 0.85" value="ban" />
              <el-option label="投票 0.50 - 0.85" value="vote" />
              <el-option label="弱提示 < 0.50" value="weak" />
            </el-select>
            <el-checkbox v-model="groupSimilar" size="small">合并同类变体</el-checkbox>
          </div>
          <div class="toolbar-actions">
            <span class="filter-result">显示 {{ displayRows.length }} 项（原 {{ filtered.length }} / {{ kws.length }}）</span>
            <el-button type="primary" plain @click="add"><el-icon><Plus /></el-icon>新增关键词</el-button>
          </div>
        </div>

        <div v-if="filtered.length" class="vi-table-scroll desktop-table-shell keyword-table-wrap">
          <el-table v-loading="loading" class="vi-table keyword-table" :data="pagedKeywords" size="small">
            <el-table-column label="关键词 / 模式" min-width="260">
              <template #default="{ row }">
                <div v-if="row._variants && row._variants.length > 1" class="family-cell">
                  <div class="family-head">
                    <b class="vi-mono">{{ row._familyLabel }}</b>
                    <el-tag size="small" type="info" effect="plain">同类 ×{{ row._variants.length }}</el-tag>
                  </div>
                  <small class="family-variants">{{ row._variants.map(v => v.pattern).join(' · ') }}</small>
                </div>
                <input
                  v-else
                  v-model="row.pattern"
                  type="text"
                  class="vi-inline-input"
                  :class="{ 'is-empty': !String(row.pattern || '').trim() }"
                  placeholder="输入关键词或匹配模式…"
                  @blur="trimPattern(row)"
                />
              </template>
            </el-table-column>
            <el-table-column label="分类" width="150">
              <template #default="{ row }">
                <button
                  type="button"
                  class="cat-pill"
                  :class="row.category === 'porn' ? 'is-porn' : 'is-ad'"
                  title="点击切换分类"
                  @click="toggleCategory(row)"
                >
                  <i class="cat-dot" aria-hidden="true"></i>
                  <span>{{ row.category === 'porn' ? '色情 / 招嫖' : '广告 / 引流' }}</span>
                </button>
              </template>
            </el-table-column>
            <el-table-column label="置信度" width="215">
              <template #default="{ row }">
                <div class="confidence-cell">
                  <div class="conf-bar" aria-hidden="true">
                    <span class="conf-fill" :class="tierClass(row.confidence)" :style="{ width: toPercent(row.confidence) }"></span>
                  </div>
                  <div class="conf-stepper">
                    <button type="button" class="step-btn" title="降低 0.05" aria-label="降低置信度" :disabled="Number(row.confidence) <= 0" @click="stepConfidence(row, -0.05)">−</button>
                    <input
                      type="number"
                      class="conf-input"
                      min="0"
                      max="1"
                      step="0.05"
                      :value="formatConf(row.confidence)"
                      aria-label="置信度数值"
                      @change="updateConfidence(row, $event)"
                    />
                    <button type="button" class="step-btn" title="提高 0.05" aria-label="提高置信度" :disabled="Number(row.confidence) >= 1" @click="stepConfidence(row, 0.05)">+</button>
                  </div>
                </div>
              </template>
            </el-table-column>
            <el-table-column label="处置档位" width="96" align="center">
              <template #default="{ row }">
                <span class="vi-status-pill" :class="tierPillTone(row.confidence)">
                  <i aria-hidden="true"></i>{{ tierLabel(row.confidence) }}
                </span>
              </template>
            </el-table-column>
            <el-table-column label="操作" width="64" align="center">
              <template #default="{ row }">
                <button type="button" class="vi-icon-danger-btn" title="删除此关键词" aria-label="删除关键词" @click="remove(row)">
                  <el-icon><Delete /></el-icon>
                </button>
              </template>
            </el-table-column>
          </el-table>
        </div>

        <div v-if="filtered.length" class="mobile-cards">
          <article v-for="row in pagedKeywords" :key="row.pattern" class="mobile-data-card">
            <div class="mobile-card-head">
              <b>关键词规则</b>
              <el-tag :type="tierType(row.confidence)" size="small" effect="light">{{ tierLabel(row.confidence) }}</el-tag>
            </div>
            <el-input v-model="row.pattern" placeholder="输入关键词或匹配模式" @blur="trimPattern(row)" />
            <div class="form-two">
              <el-select v-model="row.category"><el-option label="广告 / 引流" value="ad" /><el-option label="色情 / 招嫖" value="porn" /></el-select>
              <el-input-number v-model="row.confidence" :min="0" :max="1" :step="0.05" :precision="2" controls-position="right" style="width:100%" />
            </div>
            <el-button size="small" type="danger" text @click="remove(row)"><el-icon><Delete /></el-icon>删除</el-button>
          </article>
        </div>

        <StateBlock v-else-if="!loading" state="empty" :title="hasFilters ? '没有匹配的关键词' : '还没有关键词规则'" :text="hasFilters ? '调整筛选条件或清空筛选。' : '新增关键词后约 30 秒热加载。'">
          <el-button v-if="hasFilters" size="small" @click="clearFilters">清空筛选</el-button>
          <el-button v-else type="primary" size="small" plain @click="add">新增第一条</el-button>
        </StateBlock>

        <div v-if="filtered.length" class="table-footer">
          <span>第 {{ pageStart }} - {{ pageEnd }} 条，共 {{ filtered.length }} 条</span>
          <el-pagination v-model:current-page="page" v-model:page-size="pageSize" :total="filtered.length" layout="total, prev, pager, next" background size="small" />
        </div>
      </div>

      <div v-else-if="tab === 'short'" class="pane-body">
        <div class="editor-box">
          <div class="editor-head">
            <div><b>短敏感词集合</b><small>用于识别高风险短消息，命中后删除并警告，重复会升级处置。</small></div>
            <el-tag type="warning" effect="light" size="small">{{ shortSensitive.length }} 条</el-tag>
          </div>
          <TagEditor v-model="shortSensitive" placeholder="输入短词，回车添加" />
        </div>
      </div>

      <div v-else class="pane-body">
        <div class="form-two">
          <div class="editor-box">
            <div class="editor-head">
              <div><b>转发试探词</b><small>命中单条即可直接封禁，用于转发内容的高信号拦截。</small></div>
              <el-tag type="danger" effect="light" size="small">{{ fwdProbe.length }} 条</el-tag>
            </div>
            <TagEditor v-model="fwdProbe" placeholder="如：洗米 / 好做 / 在岗" danger />
          </div>
          <div class="editor-box">
            <div class="editor-head">
              <div><b>已知试探词</b><small>结合重复度、昵称和上下文评分作为补充信号。</small></div>
              <el-tag type="info" effect="light" size="small">{{ knownProbe.length }} 条</el-tag>
            </div>
            <TagEditor v-model="knownProbe" placeholder="如：在渡 / 稳定 / 点点" />
          </div>
        </div>
      </div>

      <div class="vi-note"><el-icon><InfoFilled /></el-icon><span>所有词表为全局系统规则，保存后约 30 秒自动热加载。</span></div>
    </section>
  </div>
</template>

<script setup>
import { ref, computed, nextTick, onMounted, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Delete, InfoFilled, Plus, Refresh, Search, Upload } from '@element-plus/icons-vue'
import { api } from '../../api'
import TagEditor from '../../components/TagEditor.vue'
import StateBlock from '../../components/StateBlock.vue'
import DonutChart from '../../components/viz/DonutChart.vue'
import SegmentBar from '../../components/viz/SegmentBar.vue'
import StackedColumns from '../../components/viz/StackedColumns.vue'
import { useRequestGuard } from '../../composables/useRequestGuard'

const tab = ref('kw')
const kws = ref([])
const shortSensitive = ref([])
const fwdProbe = ref([])
const knownProbe = ref([])
const search = ref('')
const cat = ref('')
const tier = ref('')
const groupSimilar = ref(true)
const page = ref(1)
const pageSize = ref(15)
const loading = ref(false)
const saving = ref(false)
const loadError = ref('')
const lastSyncedAt = ref('')
const savedSnapshot = ref('')
const wordlistRequest = useRequestGuard()

const payload = computed(() => ({
  keyword_patterns: kws.value.map(({ pattern, category, confidence }) => ({ pattern, category, confidence })),
  short_sensitive: shortSensitive.value,
  fwd_probe_words: fwdProbe.value,
  known_probe_words: knownProbe.value,
}))
const serializedPayload = computed(() => JSON.stringify(payload.value))
const dirty = computed(() => !!savedSnapshot.value && serializedPayload.value !== savedSnapshot.value)
const probeCount = computed(() => fwdProbe.value.length + knownProbe.value.length)
const hasFilters = computed(() => !!search.value.trim() || !!cat.value || !!tier.value)

const filtered = computed(() => {
  const term = search.value.trim().toLowerCase()
  let list = kws.value
  if (term) list = list.filter(k => String(k.pattern || '').toLowerCase().includes(term))
  if (cat.value) list = list.filter(k => k.category === cat.value)
  if (tier.value === 'ban') list = list.filter(k => Number(k.confidence) >= 0.85)
  if (tier.value === 'vote') list = list.filter(k => Number(k.confidence) >= 0.5 && Number(k.confidence) < 0.85)
  if (tier.value === 'weak') list = list.filter(k => Number(k.confidence) < 0.5)
  return list
})

function patternFamilyKey(pattern) {
  const s = String(pattern || '').trim().toLowerCase()
  if (!s) return ''
  return s.replace(/[.\s_\-·]+/g, '').replace(/\d+/g, '#')
}

const displayRows = computed(() => {
  if (!groupSimilar.value) return filtered.value
  const map = new Map()
  const out = []
  for (const item of filtered.value) {
    const fkey = patternFamilyKey(item.pattern)
    const key = fkey ? `${item.category}:${fkey}` : `__raw_${out.length}`
    let grp = map.get(key)
    if (!grp) {
      grp = { rep: item, fkey, items: [item] }
      map.set(key, grp)
      out.push(grp)
    } else {
      grp.items.push(item)
    }
  }
  return out.map(g => (g.items.length > 1
    ? Object.assign(g.rep, { _variants: g.items, _familyLabel: g.fkey })
    : (delete g.rep._variants, delete g.rep._familyLabel, g.rep)))
})

const totalPages = computed(() => Math.max(1, Math.ceil(displayRows.value.length / pageSize.value)))
const pagedKeywords = computed(() => displayRows.value.slice((page.value - 1) * pageSize.value, page.value * pageSize.value))
const pageStart = computed(() => (displayRows.value.length ? (page.value - 1) * pageSize.value + 1 : 0))
const pageEnd = computed(() => Math.min(page.value * pageSize.value, displayRows.value.length))

const banCount = computed(() => kws.value.filter(k => Number(k.confidence) >= 0.85).length)
const voteCount = computed(() => kws.value.filter(k => Number(k.confidence) >= 0.5 && Number(k.confidence) < 0.85).length)
const weakCount = computed(() => kws.value.filter(k => Number(k.confidence) < 0.5).length)
const adCount = computed(() => kws.value.filter(k => k.category === 'ad').length)
const pornCount = computed(() => kws.value.filter(k => k.category === 'porn').length)

const categorySegments = computed(() => [
  { key: 'ad', label: '广告 / 引流', value: adCount.value, color: 'var(--vi-brand)' },
  { key: 'porn', label: '色情 / 招嫖', value: pornCount.value, color: 'var(--vi-chart-violet)' },
])
const tierSegments = computed(() => [
  { key: 'ban', label: '直封', value: banCount.value, color: 'var(--vi-chart-ban)' },
  { key: 'vote', label: '投票', value: voteCount.value, color: 'var(--vi-chart-vote)' },
  { key: 'weak', label: '弱提示', value: weakCount.value, color: 'var(--vi-chart-neutral)' },
])
const binSeries = [
  { key: 'ad', label: '广告 / 引流', color: 'var(--vi-brand)' },
  { key: 'porn', label: '色情 / 招嫖', color: 'var(--vi-chart-violet)' },
]
const confidenceBins = computed(() => {
  const defs = [
    { key: 'b0', label: '<0.50', sub: '弱提示', test: c => c < 0.5 },
    { key: 'b1', label: '0.50-0.69', sub: '投票低档', test: c => c >= 0.5 && c < 0.7 },
    { key: 'b2', label: '0.70-0.84', sub: '投票高档', test: c => c >= 0.7 && c < 0.85 },
    { key: 'b3', label: '0.85-0.94', sub: '直封常规', test: c => c >= 0.85 && c < 0.95 },
    { key: 'b4', label: '≥0.95', sub: '直封高确信', test: c => c >= 0.95 },
  ]
  return defs.map(d => {
    let ad = 0, porn = 0
    for (const k of kws.value) {
      if (!d.test(Number(k.confidence || 0))) continue
      if (k.category === 'porn') porn++
      else ad++
    }
    return { key: d.key, label: d.label, sub: d.sub, parts: { ad, porn } }
  })
})

watch([search, cat, tier, pageSize], () => { page.value = 1 })
watch(() => filtered.value.length, () => { if (page.value > totalPages.value) page.value = totalPages.value })

function clampConfidence(value) {
  const num = Number(value)
  if (!Number.isFinite(num)) return 0
  return Math.round(Math.min(1, Math.max(0, num)) * 100) / 100
}
function formatConf(value) { return clampConfidence(value).toFixed(2) }
function toPercent(value) { return `${Math.round(clampConfidence(value) * 100)}%` }
function tierLabel(value) { const c = Number(value); return c >= 0.85 ? '直封' : c >= 0.5 ? '投票' : '弱提示' }
function tierType(value) { const c = Number(value); return c >= 0.85 ? 'danger' : c >= 0.5 ? 'warning' : 'info' }
function tierClass(value) { const c = Number(value); return c >= 0.85 ? 'is-ban' : c >= 0.5 ? 'is-vote' : 'is-weak' }
function tierPillTone(value) { const c = Number(value); return c >= 0.85 ? 'is-danger' : c >= 0.5 ? 'is-warning' : '' }
function toggleCategory(row) {
  const next = row.category === 'porn' ? 'ad' : 'porn'
  for (const it of (row._variants || [row])) it.category = next
}
function stepConfidence(row, delta) {
  const next = clampConfidence(Number(row.confidence || 0) + delta)
  for (const it of (row._variants || [row])) it.confidence = next
}
function updateConfidence(row, event) {
  const next = clampConfidence(event.target.value)
  for (const it of (row._variants || [row])) it.confidence = next
  event.target.value = next.toFixed(2)
}
function trimPattern(row) { if (typeof row.pattern === 'string') row.pattern = row.pattern.trim() }
function clearFilters() { search.value = ''; cat.value = ''; tier.value = '' }
function add() {
  tab.value = 'kw'
  clearFilters()
  kws.value.unshift({ pattern: '', category: 'ad', confidence: 0.6 })
  page.value = 1
  nextTick(() => {
    document.querySelector('.keyword-table .vi-inline-input.is-empty')?.focus()
  })
}
function remove(row) { const i = kws.value.indexOf(row); if (i >= 0) kws.value.splice(i, 1) }
function nowTime() { return new Date().toLocaleTimeString('zh-CN', { hour12: false }) }
function duplicateValues(list) {
  const seen = new Set(), dup = new Set()
  for (const v of list) { const n = String(v || '').trim(); if (!n) continue; if (seen.has(n)) dup.add(n); seen.add(n) }
  return [...dup]
}

async function load() {
  const req = wordlistRequest.begin()
  loading.value = true
  loadError.value = ''
  try {
    const w = await api.wordlists()
    if (!req.isCurrent()) return
    kws.value = Array.isArray(w.keyword_patterns) ? w.keyword_patterns : []
    shortSensitive.value = Array.isArray(w.short_sensitive) ? w.short_sensitive : []
    fwdProbe.value = Array.isArray(w.fwd_probe_words) ? w.fwd_probe_words : []
    knownProbe.value = Array.isArray(w.known_probe_words) ? w.known_probe_words : []
    savedSnapshot.value = serializedPayload.value
    lastSyncedAt.value = nowTime()
    page.value = 1
  } catch (e) {
    if (req.isCurrent()) { loadError.value = e.response?.data?.error || '词表读取失败'; ElMessage.error(loadError.value) }
  } finally {
    if (req.isCurrent()) loading.value = false
  }
}

async function save() {
  const normalized = kws.value.map(r => ({ ...r, pattern: typeof r.pattern === 'string' ? r.pattern.trim() : r.pattern }))
  const empty = normalized.filter(k => !String(k.pattern || '').trim())
  if (empty.length) return ElMessage.warning(`有 ${empty.length} 条空关键词，请先填写或删除`)
  const duplicates = duplicateValues([...normalized.map(k => k.pattern), ...shortSensitive.value, ...fwdProbe.value, ...knownProbe.value])
  if (duplicates.length) return ElMessage.warning(`存在重复词：${duplicates.slice(0, 3).join('、')}${duplicates.length > 3 ? '等' : ''}`)
  kws.value = normalized
  try {
    await ElMessageBox.confirm(`关键词 ${kws.value.length} 条 · 短敏感词 ${shortSensitive.value.length} 条 · 试探词 ${probeCount.value} 条，保存后约 30 秒生效。`, '保存审核词表', { type: 'warning', confirmButtonText: '保存并热加载', cancelButtonText: '取消' })
  } catch { return }
  saving.value = true
  try {
    await api.saveWordlists(payload.value)
    savedSnapshot.value = serializedPayload.value
    lastSyncedAt.value = nowTime()
    ElMessage.success('词表已保存，机器人将在约 30 秒内热加载')
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '词表保存失败')
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<style scoped>
.words-card { overflow: hidden; }
.pane-body { padding: 14px 16px 16px; display: grid; gap: 12px; }
.words-viz-row { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1.15fr); gap: 12px; align-items: stretch; }
.words-viz-card { padding: 12px 14px; border-radius: 10px; border: 1px solid var(--vi-border); background: var(--vi-surface-2); display: flex; flex-direction: column; gap: 10px; min-width: 0; }
.viz-card-head { display: flex; align-items: baseline; justify-content: space-between; gap: 8px; }
.viz-card-head b { font-size: 12.5px; font-weight: 650; color: var(--vi-text); }
.viz-card-head small { font-size: 11px; color: var(--vi-text-3); }
.words-donut-row { flex: 1; display: flex; align-items: center; gap: 16px; }
.words-donut-meta { flex: 1; display: grid; gap: 10px; min-width: 0; }
.quick-pills { display: flex; flex-wrap: wrap; gap: 6px; }
.swatch { width: 7px; height: 7px; border-radius: 2px; flex: none; }

.keyword-toolbar {
  display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
  padding: 10px 12px; border: 1px solid var(--vi-border); border-radius: 10px; background: var(--vi-surface-2);
}
.keyword-filters { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; flex: 1 1 auto; }
.search-input { width: 240px; }
.filter-select { width: 145px; }
.tier-select { width: 155px; }
.toolbar-actions { display: inline-flex; align-items: center; gap: 10px; }
.filter-result { font-size: 12px; color: var(--vi-text-3); font-family: var(--vi-font-num); }
.keyword-table-wrap { border: 1px solid var(--vi-border); border-radius: 10px; overflow: hidden; background: var(--vi-surface); }
.keyword-table :deep(.el-table__body td.el-table__cell) { padding: 5px 0; }

.cat-pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 26px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid transparent;
  font-size: 12px;
  font-weight: 550;
  cursor: pointer;
  white-space: nowrap;
  transition: var(--vi-transition-control);
}
.cat-pill .cat-dot { width: 6px; height: 6px; border-radius: 50%; flex: none; }
.cat-pill.is-ad {
  background: var(--vi-brand-soft);
  border-color: var(--vi-brand-soft-border);
  color: var(--vi-brand-text);
}
.cat-pill.is-ad .cat-dot { background: var(--vi-brand); }
.cat-pill.is-porn {
  background: var(--vi-violet-bg);
  border-color: var(--vi-violet-border);
  color: var(--vi-violet);
}
.cat-pill.is-porn .cat-dot { background: var(--vi-chart-violet); }
.cat-pill:hover { filter: brightness(0.97); transform: translateY(-0.5px); }
.cat-pill:focus-visible { outline: var(--vi-focus-outline); outline-offset: 1px; }

.confidence-cell { display: flex; align-items: center; gap: 10px; }
.conf-bar {
  width: 68px;
  height: 5px;
  border-radius: 999px;
  background: var(--vi-track);
  overflow: hidden;
  flex: none;
}
.conf-fill { display: block; height: 100%; border-radius: inherit; transition: width var(--vi-dur-fast) ease; }
.conf-fill.is-ban { background: var(--vi-chart-ban); }
.conf-fill.is-vote { background: var(--vi-chart-vote); }
.conf-fill.is-weak { background: var(--vi-chart-neutral); }

.conf-stepper {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 1px;
  border-radius: 6px;
  border: 1px solid transparent;
  transition: var(--vi-transition-control);
}
.keyword-table :deep(.el-table__row:hover) .conf-stepper,
.conf-stepper:focus-within {
  background: var(--vi-surface);
  border-color: var(--vi-border);
}
.conf-stepper:focus-within {
  border-color: var(--vi-brand);
  box-shadow: var(--vi-focus-ring);
}
.step-btn {
  width: 22px;
  height: 22px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: var(--vi-text-3);
  font-size: 13px;
  line-height: 1;
  cursor: pointer;
  display: inline-grid;
  place-items: center;
  opacity: 0;
  transition: var(--vi-transition-control), opacity var(--vi-dur-fast) ease;
}
.keyword-table :deep(.el-table__row:hover) .step-btn,
.conf-stepper:focus-within .step-btn { opacity: 1; }
.step-btn:hover:not(:disabled) { background: var(--vi-surface-2); color: var(--vi-text); }
.step-btn:disabled { opacity: 0.25; cursor: not-allowed; }

.conf-input {
  width: 44px;
  height: 24px;
  border: none;
  background: transparent;
  text-align: center;
  font-family: var(--vi-font-num);
  font-size: 12.5px;
  font-weight: 600;
  color: var(--vi-text);
  outline: none;
  -moz-appearance: textfield;
}
.conf-input::-webkit-outer-spin-button,
.conf-input::-webkit-inner-spin-button { -webkit-appearance: none; margin: 0; }

.editor-box { padding: 14px; border-radius: 10px; border: 1px solid var(--vi-border); background: var(--vi-surface-2); display: grid; gap: 10px; }
.editor-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 10px; }
.editor-head b { display: block; font-size: 13px; color: var(--vi-text); }
.editor-head small { font-size: 11.5px; color: var(--vi-text-3); }
.editor-box :deep(.tag-editor) { min-height: 92px; align-content: flex-start; padding: 12px; border: 1px dashed var(--vi-border-strong); border-radius: 8px; background: var(--vi-surface); }

@media (max-width: 1000px) { .words-viz-row { grid-template-columns: minmax(0, 1fr); } }
@media (max-width: 640px) {
  .words-donut-row { flex-direction: column; align-items: flex-start; }
  .search-input, .filter-select, .tier-select { width: 100%; }
}
.family-cell { display: flex; flex-direction: column; gap: 3px; }
.family-head { display: flex; align-items: center; gap: 6px; }
.family-variants { color: var(--vi-text-2); font-size: 11.5px; line-height: 1.4; word-break: break-all; }
</style>
