<template>
  <div class="words-page">
    <section class="card words-card">
      <div class="words-head module-hero module-hero--compact">
        <div class="words-title module-hero-main">
          <span class="words-icon module-icon"><FluentIcon name="words" :size="24" /></span>
          <div>
            <span class="module-kicker">RULE STRATEGY</span>
            <h2>审核词表</h2>
            <p>{{ activeDescription }}</p>
          </div>
        </div>

        <div class="head-actions">
          <div class="sync-state" :class="{ dirty, failed: loadError }">
            <i></i>
            <span>{{ loadError ? '读取失败' : dirty ? '有未保存更改' : '已与机器人同步' }}</span>
            <small v-if="lastSyncedAt && !dirty">· {{ lastSyncedAt }}</small>
          </div>
          <el-button text :loading="loading" @click="load">
            <el-icon><Refresh /></el-icon>刷新
          </el-button>
          <el-button type="primary" :loading="saving" :disabled="loading || !dirty" @click="save">
            <el-icon><Upload /></el-icon>{{ dirty ? '保存更改' : '已保存' }}
          </el-button>
        </div>
      </div>

      <el-alert
        v-if="loadError"
        class="load-alert"
        type="error"
        :title="loadError"
        description="请确认机器人 Control API 在线后重试。未加载成功时不会覆盖当前编辑内容。"
        show-icon
        :closable="false"
      />

      <div class="words-tabs">
        <el-tabs v-model="tab">
          <el-tab-pane name="kw">
            <template #label>
              <span class="tab-label"><span>关键词</span><em>{{ kws.length }}</em></span>
            </template>

            <div class="tab-panel">
              <div class="panel-intro">
                <div>
                  <h3>关键词规则</h3>
                  <p>命中后按置信度进入直封或投票，是审核链路的第一层快速识别。</p>
                </div>
                <div class="rule-stats">
                  <span><b>{{ kws.length }}</b> 条规则</span>
                  <span class="stat-danger"><i></i><b>{{ banCount }}</b> 直封</span>
                  <span class="stat-warning"><i></i><b>{{ voteCount }}</b> 投票</span>
                  <span class="stat-muted"><i></i><b>{{ weakCount }}</b> 弱提示</span>
                </div>
              </div>

              <div class="keyword-toolbar">
                <div class="keyword-filters">
                  <el-input v-model="search" class="search-input" placeholder="搜索关键词或模式" clearable>
                    <template #prefix><el-icon><Search /></el-icon></template>
                  </el-input>
                  <el-select v-model="cat" class="filter-select category-select" placeholder="全部分类" clearable>
                    <el-option label="广告 / 引流" value="ad" />
                    <el-option label="色情 / 招嫖" value="porn" />
                  </el-select>
                  <el-select v-model="tier" class="filter-select tier-select" placeholder="全部档位" clearable>
                    <el-option label="直封 ≥ 0.85" value="ban" />
                    <el-option label="投票 0.50 - 0.85" value="vote" />
                    <el-option label="弱提示 < 0.50" value="weak" />
                  </el-select>
                </div>
                <div class="toolbar-actions">
                  <span class="filter-result">显示 {{ filtered.length }} / {{ kws.length }}</span>
                  <el-button type="primary" plain @click="add">
                    <el-icon><Plus /></el-icon>新增关键词
                  </el-button>
                </div>
              </div>
              <div class="table-hint"><el-icon><InfoFilled /></el-icon><span>窄屏已切换为卡片布局，向下浏览即可编辑。</span></div>

              <div v-if="filtered.length" class="keyword-table-wrap desktop-table-shell">
                <el-table v-loading="loading" class="keyword-table" :data="pagedKeywords" size="small" stripe>
                  <el-table-column label="关键词 / 模式" min-width="240">
                    <template #default="{ row }">
                      <el-input v-model="row.pattern" class="pattern-input" placeholder="输入关键词或匹配模式" @blur="trimPattern(row)" />
                    </template>
                  </el-table-column>
                  <el-table-column label="分类" width="165">
                    <template #default="{ row }">
                      <el-select v-model="row.category" class="category-input">
                        <el-option label="广告 / 引流" value="ad" />
                        <el-option label="色情 / 招嫖" value="porn" />
                      </el-select>
                    </template>
                  </el-table-column>
                  <el-table-column label="置信度" width="180">
                    <template #default="{ row }">
                      <div class="confidence-cell">
                        <el-input-number v-model="row.confidence" :min="0" :max="1" :step="0.05" :precision="2" controls-position="right" />
                        <span>{{ toPercent(row.confidence) }}</span>
                      </div>
                    </template>
                  </el-table-column>
                  <el-table-column label="处置档位" width="105" align="center">
                    <template #default="{ row }">
                      <el-tag :type="tierType(row.confidence)" size="small" effect="light">{{ tierLabel(row.confidence) }}</el-tag>
                    </template>
                  </el-table-column>
                  <el-table-column label="操作" width="82" align="center">
                    <template #default="{ row }">
                      <el-button class="delete-button" size="small" type="danger" text @click="remove(row)">
                        <el-icon><Delete /></el-icon>删除
                      </el-button>
                    </template>
                  </el-table-column>
                </el-table>
              </div>

              <div v-if="filtered.length" class="mobile-cards keyword-mobile-list">
                <article v-for="row in pagedKeywords" :key="row.pattern" class="mobile-data-card keyword-mobile-card">
                  <div class="mobile-card-head">
                    <span class="mobile-card-index">关键词规则</span>
                    <el-tag :type="tierType(row.confidence)" size="small" effect="light">{{ tierLabel(row.confidence) }}</el-tag>
                  </div>
                  <label class="mobile-field mobile-field-column"><span>关键词 / 模式</span><el-input v-model="row.pattern" class="pattern-input" placeholder="输入关键词或匹配模式" @blur="trimPattern(row)" /></label>
                  <label class="mobile-field mobile-field-column"><span>分类</span><el-select v-model="row.category" class="category-input"><el-option label="广告 / 引流" value="ad" /><el-option label="色情 / 招嫖" value="porn" /></el-select></label>
                  <label class="mobile-field mobile-field-column"><span>置信度</span><div class="confidence-cell"><el-input-number v-model="row.confidence" :min="0" :max="1" :step="0.05" :precision="2" controls-position="right" /><span>{{ toPercent(row.confidence) }}</span></div></label>
                  <el-button class="mobile-card-danger" size="small" type="danger" text @click="remove(row)"><el-icon><Delete /></el-icon>删除这条规则</el-button>
                </article>
              </div>

              <el-empty v-else-if="!loading" class="table-empty" description="没有匹配的关键词" :image-size="72">
                <el-button v-if="hasFilters" size="small" @click="clearFilters">清空筛选</el-button>
                <el-button v-else type="primary" size="small" plain @click="add">新增第一条关键词</el-button>
              </el-empty>

              <div v-if="filtered.length" class="table-footer">
                <span>第 {{ pageStart }} - {{ pageEnd }} 条，共 {{ filtered.length }} 条</span>
                <el-pagination
                  v-model:current-page="page"
                  v-model:page-size="pageSize"
                  :page-sizes="[15, 30, 50]"
                  :total="filtered.length"
                  layout="total, prev, pager, next"
                  background
                  small
                />
              </div>
            </div>
          </el-tab-pane>

          <el-tab-pane name="short">
            <template #label>
              <span class="tab-label"><span>短敏感词</span><em>{{ shortSensitive.length }}</em></span>
            </template>

            <div class="tab-panel">
              <div class="panel-intro">
                <div>
                  <h3>短敏感词</h3>
                  <p>用于处理过短但具有明显风险的试探性消息，避免短消息绕过关键词和 AI 判断。</p>
                </div>
                <span class="count-badge"><b>{{ shortSensitive.length }}</b> 条</span>
              </div>
              <div class="editor-card short-editor">
                <div class="editor-head">
                  <div><b>短词集合</b><small>命中后按规则删除并警告；重复或高风险场景会升级处置。</small></div>
                  <el-tag type="warning" effect="light" size="small">短消息专用</el-tag>
                </div>
                <TagEditor v-model="shortSensitive" placeholder="输入短词，回车添加" />
              </div>
              <div class="hint-line"><el-icon><InfoFilled /></el-icon><span>建议只放入无法独立组成正常语义、但在群内反复用于试探的短词，常用词不要直接加入。</span></div>
            </div>
          </el-tab-pane>

          <el-tab-pane name="probe">
            <template #label>
              <span class="tab-label"><span>试探词</span><em>{{ probeCount }}</em></span>
            </template>

            <div class="tab-panel">
              <div class="panel-intro">
                <div>
                  <h3>试探词表</h3>
                  <p>识别垃圾账号用于测试群规、轮换账号或转发引流的高信号词。</p>
                </div>
                <span class="count-badge"><b>{{ probeCount }}</b> 条</span>
              </div>
              <div class="editor-grid">
                <div class="editor-card danger-editor">
                  <div class="editor-head">
                    <div><b>转发试探</b><small>命中单条即可直接封禁，优先用于转发内容中的高风险信号。</small></div>
                    <el-tag type="danger" effect="light" size="small">高风险</el-tag>
                  </div>
                  <TagEditor v-model="fwdProbe" placeholder="如：洗米 / 好做 / 在岗" danger />
                </div>
                <div class="editor-card known-editor">
                  <div class="editor-head">
                    <div><b>已知试探</b><small>结合重复、昵称和上下文评分，作为识别链的补充信号。</small></div>
                    <el-tag type="info" effect="light" size="small">辅助识别</el-tag>
                  </div>
                  <TagEditor v-model="knownProbe" placeholder="如：在渡 / 稳定 / 点点" />
                </div>
              </div>
              <div class="hint-line"><el-icon><InfoFilled /></el-icon><span>试探词与关键词共用同一份系统级词表，保存后机器人会在约 30 秒内热加载。</span></div>
            </div>
          </el-tab-pane>
        </el-tabs>
      </div>

      <div class="words-foot"><el-icon><InfoFilled /></el-icon><span>保存后约 30 秒热加载生效；编辑中的内容只保留在当前页面，看到“有未保存更改”后再提交。</span></div>
    </section>
  </div>
</template>

<script setup>
import { ref, computed, onMounted, onUnmounted, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { api } from '../api'
import TagEditor from '../components/TagEditor.vue'
import FluentIcon from '../components/FluentIcon.vue'

const tab = ref('kw')
const kws = ref([])
const shortSensitive = ref([])
const fwdProbe = ref([])
const knownProbe = ref([])
const search = ref('')
const cat = ref('')
const tier = ref('')
const page = ref(1)
const pageSize = ref(15)
const loading = ref(false)
const saving = ref(false)
const loadError = ref('')
const lastSyncedAt = ref('')
const savedSnapshot = ref('')

const activeDescription = computed(() => ({
  kw: '维护关键词规则，并按置信度查看直封、投票和弱提示档位。',
  short: '维护短消息专用敏感词，降低试探性垃圾信息的漏检。',
  probe: '维护转发试探与已知试探词，识别高信号垃圾账号。',
}[tab.value]))

const payload = computed(() => ({
  keyword_patterns: kws.value,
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

const totalPages = computed(() => Math.max(1, Math.ceil(filtered.value.length / pageSize.value)))
const pagedKeywords = computed(() => {
  const start = (page.value - 1) * pageSize.value
  return filtered.value.slice(start, start + pageSize.value)
})
const pageStart = computed(() => filtered.value.length ? (page.value - 1) * pageSize.value + 1 : 0)
const pageEnd = computed(() => Math.min(page.value * pageSize.value, filtered.value.length))
const banCount = computed(() => kws.value.filter(k => Number(k.confidence) >= 0.85).length)
const voteCount = computed(() => kws.value.filter(k => Number(k.confidence) >= 0.5 && Number(k.confidence) < 0.85).length)
const weakCount = computed(() => kws.value.filter(k => Number(k.confidence) < 0.5).length)

watch([search, cat, tier, pageSize], () => { page.value = 1 })
watch(() => filtered.value.length, () => { if (page.value > totalPages.value) page.value = totalPages.value })

function toPercent(value) { return `${Math.round(Number(value || 0) * 100)}%` }
function tierLabel(value) {
  const confidence = Number(value)
  return confidence >= 0.85 ? '直封' : confidence >= 0.5 ? '投票' : '弱提示'
}
function tierType(value) {
  const confidence = Number(value)
  return confidence >= 0.85 ? 'danger' : confidence >= 0.5 ? 'warning' : 'info'
}
function trimPattern(row) {
  if (typeof row.pattern === 'string') row.pattern = row.pattern.trim()
}
function clearFilters() {
  search.value = ''
  cat.value = ''
  tier.value = ''
}
function add() {
  tab.value = 'kw'
  clearFilters()
  kws.value.unshift({ pattern: '', category: 'ad', confidence: 0.6 })
  page.value = 1
}
function remove(row) {
  const index = kws.value.indexOf(row)
  if (index >= 0) kws.value.splice(index, 1)
}

function nowTime() {
  return new Date().toLocaleTimeString('zh-CN', { hour12: false })
}
function duplicateValues(list) {
  const seen = new Set(), duplicates = new Set()
  for (const value of list) {
    const normalized = String(value || '').trim()
    if (!normalized) continue
    if (seen.has(normalized)) duplicates.add(normalized)
    seen.add(normalized)
  }
  return [...duplicates]
}

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    const w = await api.wordlists()
    kws.value = Array.isArray(w.keyword_patterns) ? w.keyword_patterns : []
    shortSensitive.value = Array.isArray(w.short_sensitive) ? w.short_sensitive : []
    fwdProbe.value = Array.isArray(w.fwd_probe_words) ? w.fwd_probe_words : []
    knownProbe.value = Array.isArray(w.known_probe_words) ? w.known_probe_words : []
    savedSnapshot.value = serializedPayload.value
    lastSyncedAt.value = nowTime()
    page.value = 1
  } catch (error) {
    loadError.value = error.response?.data?.error || '词表读取失败'
    ElMessage.error(loadError.value)
  } finally {
    loading.value = false
  }
}

async function save() {
  const normalizedKeywords = kws.value.map(row => ({ ...row, pattern: typeof row.pattern === 'string' ? row.pattern.trim() : row.pattern }))
  const empty = normalizedKeywords.filter(k => !String(k.pattern || '').trim())
  if (empty.length) return ElMessage.warning(`有 ${empty.length} 条空关键词，请先填写或删除`)

  const duplicates = duplicateValues([
    ...normalizedKeywords.map(k => k.pattern),
    ...shortSensitive.value,
    ...fwdProbe.value,
    ...knownProbe.value,
  ])
  if (duplicates.length) return ElMessage.warning(`存在重复词：${duplicates.slice(0, 3).join('、')}${duplicates.length > 3 ? '等' : ''}`)

  kws.value = normalizedKeywords
  await ElMessageBox.confirm(
    `关键词 ${kws.value.length} 条 · 短敏感词 ${shortSensitive.value.length} 条 · 试探词 ${probeCount.value} 条，保存后约 30 秒生效。`,
    '保存审核词表',
    { type: 'warning', confirmButtonText: '保存并热加载', cancelButtonText: '取消' },
  )

  saving.value = true
  try {
    await api.saveWordlists(payload.value)
    savedSnapshot.value = serializedPayload.value
    lastSyncedAt.value = nowTime()
    ElMessage.success('词表已保存，机器人将在约 30 秒内热加载')
  } catch (error) {
    ElMessage.error(error.response?.data?.error || '词表保存失败')
  } finally {
    saving.value = false
  }
}

onMounted(() => {
  load()
  window.addEventListener('dashboard-refresh', load)
})
onUnmounted(() => window.removeEventListener('dashboard-refresh', load))
</script>

<style scoped>
.words-page { display: grid; gap: 16px; }
.words-card { overflow: hidden; }
.words-head { display: flex; align-items: center; justify-content: space-between; gap: 18px; padding: 17px 20px; border-bottom: 1px solid var(--border); }
.words-title { display: flex; align-items: center; gap: 11px; min-width: 0; }
.words-icon { display: inline-flex; align-items: center; justify-content: center; flex: 0 0 36px; width: 36px; height: 36px; border-radius: 10px; background: var(--accent-soft); color: var(--accent); font-size:calc(17px * var(--ui-font-scale, 1)); }
.overline { display: block; margin-bottom: 4px; color: var(--accent); font-size:calc(9px * var(--ui-font-scale, 1)); font-weight: 700; letter-spacing: 1.3px; }
.words-title h2 { margin: 0 0 3px; color: var(--text); font-size:calc(15px * var(--ui-font-scale, 1)); line-height: 1.25; }
.words-title p { margin: 0; color: var(--text-3); font-size:calc(10px * var(--ui-font-scale, 1)); line-height: 1.4; }
.head-actions { display: flex; align-items: center; justify-content: flex-end; gap: 8px; flex-wrap: wrap; }
.sync-state { display: inline-flex; align-items: center; gap: 6px; color: var(--green); font-size:calc(11px * var(--ui-font-scale, 1)); white-space: nowrap; }
.sync-state i { width: 6px; height: 6px; border-radius: 50%; background: currentColor; box-shadow: 0 0 0 3px color-mix(in srgb, currentColor 12%, transparent); }
.sync-state small { color: var(--text-3); font-size:calc(10px * var(--ui-font-scale, 1)); }
.sync-state.dirty { color: var(--amber); }
.sync-state.failed { color: var(--red); }
.load-alert { margin: 14px 18px 0; }
.words-tabs { padding: 0 18px 12px; }
.words-tabs :deep(.el-tabs__header) { margin: 0; }
.words-tabs :deep(.el-tabs__nav-wrap::after) { background: var(--border); }
.tab-label { display: inline-flex; align-items: center; gap: 7px; }
.tab-label em { display: inline-flex; align-items: center; justify-content: center; min-width: 20px; height: 18px; padding: 0 5px; border-radius: 9px; background: var(--surface-2); color: var(--text-3); font-size:calc(10px * var(--ui-font-scale, 1)); font-style: normal; line-height: 1; }
.words-tabs :deep(.el-tabs__item.is-active) .tab-label em { background: var(--accent-soft); color: var(--accent); }
.tab-panel { padding-top: 18px; }
.panel-intro { display: flex; align-items: flex-start; justify-content: space-between; gap: 18px; margin-bottom: 14px; }
.panel-intro h3 { margin: 0 0 4px; color: var(--text); font-size:calc(14px * var(--ui-font-scale, 1)); }
.panel-intro p { max-width: 620px; margin: 0; color: var(--text-3); font-size:calc(11px * var(--ui-font-scale, 1)); line-height: 1.55; }
.rule-stats { display: flex; align-items: center; justify-content: flex-end; gap: 12px; flex-wrap: wrap; color: var(--text-3); font-size:calc(10px * var(--ui-font-scale, 1)); white-space: nowrap; }
.rule-stats span { display: inline-flex; align-items: center; gap: 5px; }
.rule-stats b, .count-badge b { color: var(--text-2); font-size:calc(12px * var(--ui-font-scale, 1)); }
.rule-stats i { width: 6px; height: 6px; border-radius: 50%; background: var(--text-3); }
.rule-stats .stat-danger i { background: var(--red); }
.rule-stats .stat-warning i { background: var(--amber); }
.rule-stats .stat-muted i { background: var(--text-3); }
.keyword-toolbar { display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 11px; border: 1px solid var(--border); border-radius: 10px; background: var(--surface-2); }
.keyword-filters, .toolbar-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.search-input { width: 250px; }
.filter-select { width: 145px; }
.tier-select { width: 155px; }
.keyword-toolbar :deep(.el-input__wrapper), .keyword-toolbar :deep(.el-select__wrapper) { background: var(--surface) !important; }
.filter-result { color: var(--text-3); font-size:calc(11px * var(--ui-font-scale, 1)); white-space: nowrap; }
.table-hint { display: none; align-items: center; gap: 6px; margin: 9px 2px 0; color: var(--text-3); font-size:calc(10px * var(--ui-font-scale, 1)); }
.table-hint .el-icon { color: var(--accent); font-size:calc(13px * var(--ui-font-scale, 1)); }
.keyword-table-wrap { margin-top: 12px; border: 1px solid var(--border); border-radius: 9px; overflow: hidden; }
.keyword-table { width: 100%; }
.keyword-table :deep(.el-table__inner-wrapper::before) { display: none; }
.keyword-table :deep(.el-table__header-wrapper th.el-table__cell) { height: 40px; background: var(--surface-2); color: var(--text-3); font-size:calc(10px * var(--ui-font-scale, 1)); font-weight: 650; letter-spacing: .35px; }
.keyword-table :deep(.el-table__body-wrapper td.el-table__cell) { padding: 7px 0; }
.keyword-table :deep(.el-table__row:hover > td.el-table__cell) { background: var(--accent-soft); }
.pattern-input, .category-input { width: 100%; }
.pattern-input :deep(.el-input__wrapper), .category-input :deep(.el-select__wrapper) { border-radius: 6px !important; }
.confidence-cell { display: flex; align-items: center; gap: 8px; }
.confidence-cell :deep(.el-input-number) { width: 126px; }
.confidence-cell > span { min-width: 34px; color: var(--text-3); font-size: calc(10px * var(--ui-font-scale, 1)); font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
.delete-button { font-size:calc(11px * var(--ui-font-scale, 1)) !important; }
.delete-button .el-icon { margin-right: 2px; }
.table-empty { padding: 38px 0; }
.table-footer { display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 13px 2px 0; color: var(--text-3); font-size:calc(10px * var(--ui-font-scale, 1)); }
.table-footer :deep(.el-pagination) { margin-left: auto; }
.table-footer :deep(.el-pagination.is-background .btn-prev), .table-footer :deep(.el-pagination.is-background .btn-next), .table-footer :deep(.el-pagination.is-background .el-pager li) { background: var(--surface-2); color: var(--text-2); }
.table-footer :deep(.el-pagination.is-background .el-pager li.is-active) { background: var(--accent); color: #fff; }
.count-badge { display: inline-flex; align-items: baseline; gap: 4px; padding: 6px 10px; border: 1px solid var(--border); border-radius: 8px; background: var(--surface-2); color: var(--text-3); font-size:calc(10px * var(--ui-font-scale, 1)); white-space: nowrap; }
.editor-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 14px; }
.editor-card { min-height: 180px; padding: 15px; border: 1px solid var(--border); border-radius: 10px; background: var(--surface-2); }
.editor-card.danger-editor { border-color: color-mix(in srgb, var(--red) 32%, var(--border)); }
.editor-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; margin-bottom: 14px; }
.editor-head b, .editor-head small { display: block; }
.editor-head b { color: var(--text); font-size:calc(13px * var(--ui-font-scale, 1)); }
.editor-head small { margin-top: 5px; color: var(--text-3); font-size:calc(10px * var(--ui-font-scale, 1)); line-height: 1.45; }
.editor-card :deep(.tag-editor) { min-height: 92px; align-content: flex-start; padding: 11px; border: 1px dashed var(--border-strong); border-radius: 8px; background: var(--surface); }
.editor-card :deep(.tag-editor .el-tag) { margin: 0; }
.editor-card :deep(.tag-editor .el-input) { max-width: 250px; }
.hint-line { display: flex; align-items: flex-start; gap: 7px; margin-top: 12px; color: var(--text-3); font-size:calc(10px * var(--ui-font-scale, 1)); line-height: 1.5; }
.hint-line .el-icon, .words-foot .el-icon { flex: 0 0 auto; color: var(--accent); font-size:calc(13px * var(--ui-font-scale, 1)); }
.words-foot { display: flex; align-items: center; gap: 7px; padding: 11px 18px; border-top: 1px solid var(--border); background: var(--surface-2); color: var(--text-3); font-size:calc(10px * var(--ui-font-scale, 1)); line-height: 1.45; }
@media (max-width: 900px) {
  .words-head { align-items: flex-start; flex-direction: column; }
  .head-actions { width: 100%; justify-content: space-between; }
  .keyword-toolbar { align-items: stretch; flex-direction: column; }
  .keyword-filters, .toolbar-actions { width: 100%; }
  .toolbar-actions { justify-content: space-between; }
  .search-input { flex: 1 1 220px; }
}
@media (max-width: 700px) {
  .words-head { padding: 16px; }
  .words-tabs { padding: 0 14px 10px; }
  .panel-intro { flex-direction: column; gap: 10px; }
  .rule-stats { justify-content: flex-start; }
  .editor-grid { grid-template-columns: 1fr; }
  .table-hint { display: flex; }
  .keyword-table-wrap { overflow: visible; }
  .keyword-table { min-width: 770px; }
  .table-footer { align-items: flex-start; flex-direction: column; }
  .table-footer :deep(.el-pagination) { margin-left: 0; }
  .words-foot { align-items: flex-start; padding: 11px 14px; }
}
@media (max-width: 520px) {
  .head-actions { align-items: flex-start; }
  .sync-state { width: 100%; }
  .keyword-filters > * { width: 100% !important; }
  .toolbar-actions .el-button { flex: 1; }
  .toolbar-actions .filter-result { order: 2; }
  .editor-card { padding: 12px; }
}
</style>
