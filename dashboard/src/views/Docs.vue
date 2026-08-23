<template>
  <div class="docs-page">
    <section class="docs-intro card module-hero module-hero--compact">
      <div class="module-hero-main"><span class="module-icon"><FluentIcon name="docs" :size="24" /></span><div><span class="module-kicker">REFERENCE CENTER</span><h2>规则文档</h2><p>把审核规则、能力边界和处理路径放在同一处，方便配置前复核。</p></div></div>
      <el-tag effect="plain">只读参考</el-tag>
    </section>
    <div class="card">
    <el-tabs v-model="tab" class="tabs">
      <el-tab-pane label="规则文档" name="rules">
        <div class="doc-toolbar">
          <el-radio-group v-model="doc" size="small" @change="loadDoc">
            <el-radio-button value="MODERATION_RULES">审核规则</el-radio-button>
            <el-radio-button value="MECE_TAXONOMY">MECE 词库</el-radio-button>
            <el-radio-button value="ARCHITECTURE">架构</el-radio-button>
            <el-radio-button value="OPEN_SOURCE_OPERATIONS">开源规范</el-radio-button>
          </el-radio-group>
        </div>
        <div class="md" v-html="html"></div>
      </el-tab-pane>

      <el-tab-pane label="管理模块" name="modules">
        <div class="desktop-table-shell">
          <el-table :data="modules" size="small" stripe>
            <el-table-column prop="name" label="模块" width="130" />
            <el-table-column prop="scope" label="范围" width="90" />
            <el-table-column prop="risk" label="风险" width="90" />
            <el-table-column prop="reload" label="生效方式" width="100" />
            <el-table-column label="可配置字段" min-width="260">
              <template #default="{ row }">
                <span v-if="row.fields?.length" class="cmds">
                  <code v-for="field in row.fields" :key="field.id">{{ field.label || field.id }}</code>
                </span>
                <span v-else class="muted">自动</span>
              </template>
            </el-table-column>
            <el-table-column prop="health" label="状态" width="90" />
          </el-table>
        </div>
        <div v-if="modules.length" class="mobile-cards docs-mobile-list">
          <article v-for="row in modules" :key="row.id || row.name" class="mobile-data-card docs-mobile-card">
            <div class="mobile-card-head"><b>{{ row.name }}</b><el-tag size="small" effect="light">{{ row.health || '自动' }}</el-tag></div>
            <div class="mobile-field"><span>范围</span><small>{{ row.scope || '—' }}</small></div>
            <div class="mobile-field"><span>风险</span><small>{{ row.risk || '—' }}</small></div>
            <div class="mobile-field"><span>生效方式</span><small>{{ row.reload || '—' }}</small></div>
            <div class="mobile-field mobile-field-column"><span>可配置字段</span><span v-if="row.fields?.length" class="cmds"><code v-for="field in row.fields" :key="field.id">{{ field.label || field.id }}</code></span><small v-else class="muted">自动</small></div>
          </article>
        </div>
      </el-tab-pane>

      <el-tab-pane label="处理路径" name="pipeline">
        <div class="desktop-table-shell">
          <el-table :data="pipeline" size="small" stripe max-height="560">
            <el-table-column label="#" width="46" align="center">
              <template #default="{ row }">{{ row.n }}</template>
            </el-table-column>
            <el-table-column prop="name" label="判定层" width="180" />
            <el-table-column prop="desc" label="证据" min-width="320" />
            <el-table-column label="动作" width="160" align="center">
              <template #default="{ row }">
                <el-tag :type="actType(row.act)" size="small" effect="light">{{ row.act }}</el-tag>
              </template>
            </el-table-column>
          </el-table>
        </div>
        <div class="mobile-cards docs-mobile-list">
          <article v-for="row in pipeline" :key="row.n || row.name" class="mobile-data-card docs-mobile-card">
            <div class="mobile-card-head"><b>{{ row.n }} · {{ row.name }}</b><el-tag :type="actType(row.act)" size="small" effect="light">{{ row.act }}</el-tag></div>
            <div class="mobile-field mobile-field-column"><span>证据</span><small class="mobile-wrap-text">{{ row.desc }}</small></div>
          </article>
        </div>
        <el-divider />
        <b style="font-size:calc(13px * var(--ui-font-scale, 1))">关键阈值</b>
        <div class="desktop-table-shell">
          <el-table :data="thresholds" size="small" stripe style="margin-top: 8px">
            <el-table-column prop="group" label="模块" width="110" />
            <el-table-column prop="key" label="规则" width="200" />
            <el-table-column prop="value" label="说明" min-width="240" />
          </el-table>
        </div>
        <div class="mobile-cards docs-mobile-list docs-threshold-mobile-list">
          <article v-for="row in thresholds" :key="`${row.group}-${row.key}`" class="mobile-data-card docs-mobile-card">
            <div class="mobile-card-head"><b>{{ row.group }}</b></div>
            <div class="mobile-field mobile-field-column"><span>规则</span><small class="mobile-wrap-text">{{ row.key }}</small></div>
            <div class="mobile-field mobile-field-column"><span>说明</span><small class="mobile-wrap-text">{{ row.value }}</small></div>
          </article>
        </div>
      </el-tab-pane>
    </el-tabs>
    </div>
  </div>
</template>

<script setup>
import { ref, onMounted } from 'vue'
import { marked } from 'marked'
import { api } from '../api'
import { pipeline as fallbackPipeline, thresholds } from '../data/pipeline'
import FluentIcon from '../components/FluentIcon.vue'

const tab = ref('rules')
const doc = ref('MODERATION_RULES')
const html = ref('<p class="muted">加载中…</p>')
const modules = ref([])
const pipeline = ref(fallbackPipeline)

function actType(act) {
  if (!act || act === '-' || act === '信号') return 'info'
  const normalized = act.toLowerCase()
  if (act.includes('封禁') || normalized.includes('ban')) return 'danger'
  if (act.includes('投票') || act.includes('警告') || normalized.includes('vote') || normalized.includes('warn')) return 'warning'
  if (act.includes('跳过') || act.includes('放行') || normalized.includes('allow')) return 'success'
  return 'info'
}

async function loadDoc() {
  html.value = '<p class="muted">加载中…</p>'
  try {
    const d = await api.doc(doc.value)
    html.value = marked.parse(d.text || '')
  } catch {
    html.value = '<p class="muted">文档加载失败</p>'
  }
}

async function loadCapabilities() {
  try {
    const payload = await api.capabilities()
    modules.value = payload.data?.modules || []
    const rules = payload.data?.rules
    pipeline.value = Array.isArray(rules) && rules.length
      ? rules.map(rule => ({ n: rule.order, name: rule.id, desc: rule.evidence, act: (rule.actions || []).join(' / ') }))
      : fallbackPipeline
  } catch { modules.value = []; pipeline.value = fallbackPipeline }
}

onMounted(() => { loadDoc(); loadCapabilities() })
</script>

<style scoped>
.tabs { padding: 0 18px 18px; }
.doc-toolbar { margin-bottom: 12px; }
.md { font-size:calc(13.5px * var(--ui-font-scale, 1)); line-height: 1.75; color: var(--text); }
.md :deep(h1) { font-size:calc(20px * var(--ui-font-scale, 1)); border-bottom: 1px solid var(--border); padding-bottom: 8px; margin: 16px 0; }
.md :deep(h2) { font-size:calc(16px * var(--ui-font-scale, 1)); margin: 16px 0 8px; }
.md :deep(h3) { font-size:calc(14px * var(--ui-font-scale, 1)); margin: 12px 0 6px; }
.md :deep(code) { background: var(--surface-2); color: var(--text); border: 1px solid var(--border); padding: 1px 5px; border-radius: 4px; font-size:calc(12.5px * var(--ui-font-scale, 1)); }
.md :deep(pre) { background: #0f172a; color: #e2e8f0; padding: 12px; border-radius: 6px; overflow: visible; white-space: pre-wrap; overflow-wrap: anywhere; word-break: break-word; }
.md :deep(table) { border-collapse: collapse; margin: 10px 0; width: 100%; max-width: 100%; table-layout: fixed; }
.md :deep(th), .md :deep(td) { border: 1px solid var(--border); padding: 5px 9px; font-size:calc(12.5px * var(--ui-font-scale, 1)); overflow-wrap: anywhere; word-break: break-word; }
.md :deep(th) { background: var(--surface-2); color: var(--text); }
.md :deep(td) { color: var(--text-2); }
.cmds { display: flex; flex-wrap: wrap; gap: 4px; }
.cmds code, .file { background: var(--surface-2); border: 1px solid var(--border); padding: 1px 5px; border-radius: 4px; font-size:calc(11.5px * var(--ui-font-scale, 1)); color: var(--text-2); }
.muted { color: var(--text-3); font-size:calc(12px * var(--ui-font-scale, 1)); }
.doc-toolbar{padding:10px 0}.md{max-width:1100px;padding:4px 8px 30px}.md :deep(h1){font-size:calc(24px * var(--ui-font-scale, 1));letter-spacing:-.3px}.md :deep(h2){color:var(--accent);margin-top:24px}.md :deep(blockquote){border-left:3px solid var(--accent);background:var(--accent-soft);padding:10px 14px;margin:12px 0;color:var(--text-2)}
@media (max-width: 800px) {
  .tabs { padding: 0 12px 14px; }
  .doc-toolbar { width: 100%; }
  .doc-toolbar :deep(.el-radio-group) { display: grid; grid-template-columns: 1fr 1fr; width: 100%; }
  .doc-toolbar :deep(.el-radio-button), .doc-toolbar :deep(.el-radio-button__inner) { width: 100%; }
  .md { padding: 4px 0 24px; }
  .md :deep(pre) { overflow-x: hidden; }
  .md :deep(table) { display: block; overflow: visible; }
}
</style>
