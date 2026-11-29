<template>
  <div class="vi-page decision-engine-page">
    <section class="card engine-banner">
      <div class="engine-banner-copy">
        <span class="module-kicker">DECISION POLICY</span>
        <h1>决策引擎与策略</h1>
        <p>统一配置评分阈值、投票证据门槛、AI 置信度与投票处置护栏，校验后发布立即生效。</p>
      </div>
      <div class="engine-banner-actions">
        <el-button size="small" :loading="loading" @click="load"><el-icon><Refresh /></el-icon>刷新</el-button>
      </div>
    </section>

    <StateBlock v-if="loading && !form" state="loading" title="正在读取决策引擎配置" :rows="4" />
    <StateBlock v-else-if="loadError" state="error" :text="loadError" @retry="load" />
    <template v-else-if="form">
      <el-alert v-if="errors.length" type="error" :closable="false" show-icon title="配置未通过校验">
        <p v-for="e in errors" :key="e">{{ e }}</p>
      </el-alert>

      <section class="card engine-summary">
        <div class="section-heading"><h2>评分阈值</h2><small>代码策略（只读）</small></div>
        <div class="threshold-grid">
          <div class="threshold"><b>{{ scoring.warnAt ?? '—' }}</b><span>警告 warn</span></div>
          <div class="threshold"><b>{{ scoring.reviewAt ?? '—' }}</b><span>复核 review</span></div>
          <div class="threshold"><b>{{ scoring.restrictAt ?? '—' }}</b><span>限制 restrict</span></div>
          <div class="threshold"><b>{{ scoring.maxScore ?? '—' }}</b><span>满分</span></div>
        </div>
        <p class="engine-hint">评分由本地规则、行为信号、Bayes 与 AI 分类共同构成；达到复核阈值后，是否开票还受下方证据门槛约束。</p>
      </section>

      <section class="card">
        <div class="section-heading"><h2>投票证据门槛</h2><small>防弱证据误伤</small></div>
        <div class="number-grid">
          <label class="number-field"><span>最低证据分（总分或单信号）</span><el-input-number v-model="form.punishment.vote_evidence_floor" :min="50" :max="100" :step="1" /></label>
        </div>
        <p class="engine-hint">默认 80。降低会放大社区裁决量，提高会减少投票；未达门槛的复核降级为删除 + 警告。</p>
      </section>

      <section class="card">
        <div class="section-heading"><h2>AI 决策置信度</h2><small>模型判定边界</small></div>
        <div class="number-grid">
          <label class="number-field"><span>投票置信度</span><el-input-number v-model="form.ai.vote_confidence" :min="0.3" :max="0.95" :step="0.01" :precision="2" /></label>
          <label class="number-field"><span>自动处置置信度</span><el-input-number v-model="form.ai.auto_ban_confidence" :min="0.5" :max="1" :step="0.01" :precision="2" /></label>
          <label class="number-field"><span>失败降级阈值</span><el-input-number v-model="form.ai.failure_threshold" :min="1" :max="100" :step="1" /></label>
        </div>
      </section>

      <section class="card">
        <div class="section-heading"><h2>投票与处置护栏</h2><small>防刷票与超时分级</small></div>
        <div class="number-grid">
          <label class="number-field"><span>投票票数</span><el-input-number v-model="form.punishment.vote_limit" :min="2" :max="10" :step="1" /></label>
          <label class="number-field"><span>投票超时（分钟）</span><el-input-number v-model="form.punishment.vote_timeout_minutes" :min="1" :max="60" :step="1" /></label>
          <label class="number-field"><span>投票人入群天数</span><el-input-number v-model="form.punishment.vote_min_member_days" :min="1" :max="90" :step="1" /></label>
          <label class="number-field"><span>同一投票人冷却（秒）</span><el-input-number v-model="form.punishment.vote_user_cooldown_seconds" :min="1" :max="3600" :step="1" /></label>
          <label class="number-field"><span>单群突发票数上限</span><el-input-number v-model="form.punishment.vote_group_burst_limit" :min="1" :max="100" :step="1" /></label>
          <label class="number-field"><span>突发窗口（秒）</span><el-input-number v-model="form.punishment.vote_group_burst_window_seconds" :min="30" :max="3600" :step="1" /></label>
          <label class="number-field"><span>警告升级次数</span><el-input-number v-model="form.punishment.warn_ban_threshold" :min="1" :max="20" :step="1" /></label>
        </div>
        <p class="engine-hint">投票超时按票况分级：零票或偏正常自动释放临时禁言，偏垃圾维持 60 分钟部分禁言。</p>
      </section>

      <section class="card">
        <div class="section-heading"><h2>判定管线</h2><small>多层协同审核</small></div>
        <ol class="pipeline">
          <li v-for="stage in stages" :key="stage.id">
            <div><b>{{ stage.name }}</b><small>{{ stage.detail }}</small></div>
            <el-tag :type="stage.enabled ? 'success' : 'info'" size="small">{{ stage.enabled ? '启用' : '关闭' }}</el-tag>
          </li>
        </ol>
      </section>

      <section class="card publish-bar">
        <el-input v-model="changeNote" placeholder="变更说明（例如：调整投票证据门槛到 75 观察一周）" maxlength="100" />
        <el-button @click="validate" :loading="validating">校验</el-button>
        <el-button type="primary" @click="publish" :loading="publishing">发布系统配置</el-button>
      </section>
    </template>
  </div>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Refresh } from '@element-plus/icons-vue'
import { api } from '../../api'
import StateBlock from '../../components/StateBlock.vue'
import { useRequestGuard } from '../../composables/useRequestGuard'

const loading = ref(false)
const loadError = ref('')
const errors = ref([])
const validating = ref(false)
const publishing = ref(false)
const changeNote = ref('')
const settings = ref(null)
const form = ref(null)
const version = ref(1)
const scoring = ref({})
const guard = useRequestGuard()

const stages = computed(() => {
  const m = form.value?.moderation || {}
  const b = form.value?.behavior || {}
  return [
    { id: 'keyword', name: '本地关键词 / 上下文评分', detail: '词表 + 规范化反规避 + 组合上下文', enabled: m.keywords !== false },
    { id: 'bayes', name: 'Bayes 统计证据', detail: '学习样本 + 判定缓存', enabled: m.bayes !== false },
    { id: 'bio', name: '账号简介风险', detail: '仅在不确定时按需拉取', enabled: m.bio !== false },
    { id: 'behavior', name: '行为与试探信号', detail: `新人窗口 ${b.newcomer_days ?? '—'} 天；跨用户 ${b.cross_user_ban_count ?? '—'} 次`, enabled: true },
    { id: 'ai', name: 'AI 两阶段语义审核', detail: '主路由 + 备用模型链 + 审核并发池隔离', enabled: m.ai !== false },
    { id: 'vote', name: '证据门槛与社区投票', detail: `证据门槛 ${form.value?.punishment?.vote_evidence_floor ?? 80}；超时按票况分级处置`, enabled: true },
  ]
})

async function load() {
  const req = guard.begin()
  loading.value = true
  loadError.value = ''
  try {
    const [effective, caps] = await Promise.all([api.effectiveSettings(), api.capabilities()])
    if (!req.isCurrent()) return
    settings.value = effective.settings
    form.value = structuredClone(effective.settings)
    if (!form.value.punishment.vote_evidence_floor) form.value.punishment.vote_evidence_floor = 80
    version.value = effective.settings?.version || 1
    scoring.value = caps?.data?.scoring || caps?.scoring || {}
  } catch (error) {
    if (req.isCurrent()) loadError.value = error.response?.data?.error || '决策引擎配置读取失败'
  } finally {
    if (req.isCurrent()) loading.value = false
  }
}

function payload() {
  const next = structuredClone(settings.value || {})
  next.ai = form.value.ai
  next.punishment = form.value.punishment
  return next
}

async function validate() {
  validating.value = true
  try {
    await api.validateSettings(payload())
    errors.value = []
    ElMessage.success('配置校验通过')
  } catch (error) {
    errors.value = error.response?.data?.errors || [error.response?.data?.error || error.message]
  } finally {
    validating.value = false
  }
}

async function publish() {
  try {
    await ElMessageBox.confirm('发布到系统设置并立即生效？', '确认发布', { type: 'warning' })
  } catch {
    return
  }
  publishing.value = true
  try {
    const out = await api.publishSettings({ settings: payload(), expected_version: version.value, change_note: changeNote.value || '更新决策策略配置' })
    ElMessage.success(`已发布 v${out.version}（立即生效）`)
    changeNote.value = ''
    await load()
  } catch (error) {
    errors.value = error.response?.data?.errors || [error.response?.data?.error || error.message]
  } finally {
    publishing.value = false
  }
}

onMounted(load)
</script>

<style scoped>
.decision-engine-page .card { padding: var(--vi-space-4) var(--vi-space-5); }
.engine-banner { display: flex; align-items: flex-start; justify-content: space-between; gap: var(--vi-space-4); }
.engine-banner-copy { display: flex; flex-direction: column; gap: 4px; }
.engine-banner-copy h1 { margin: 0; font-size: 18px; font-weight: 600; color: var(--vi-text); }
.engine-banner-copy p { margin: 0; font-size: var(--vi-fs-xs, 12px); color: var(--vi-text-3); }
.engine-banner-actions { flex-shrink: 0; }
.decision-engine-page .section-heading { display: flex; align-items: baseline; justify-content: space-between; gap: var(--vi-space-3); margin-bottom: var(--vi-space-3); }
.decision-engine-page .section-heading h2 { margin: 0; font-size: var(--vi-fs-md, 15px); font-weight: 600; color: var(--vi-text); }
.decision-engine-page .section-heading small { color: var(--vi-text-3); font-size: var(--vi-fs-xs, 12px); }
.engine-summary .threshold-grid { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: var(--vi-space-3); }
.threshold { display: flex; flex-direction: column; gap: 4px; padding: 12px 14px; border-radius: var(--vi-radius-md); border: var(--vi-stroke) solid var(--vi-border); background: var(--vi-surface-2); }
.threshold b { font-size: 22px; font-family: var(--vi-font-mono); color: var(--vi-text); }
.threshold span { color: var(--vi-text-3); font-size: var(--vi-fs-xs, 12px); }
.engine-hint { margin: 10px 0 0; color: var(--vi-text-3); font-size: var(--vi-fs-xs, 12px); }
.number-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: var(--vi-space-4); }
.number-field { display: flex; flex-direction: column; gap: 6px; }
.number-field span { font-size: var(--vi-fs-xs, 12px); color: var(--vi-text-2); }
.pipeline { margin: 0; padding-left: 20px; display: grid; gap: 8px; }
.pipeline li { display: flex; justify-content: space-between; align-items: center; gap: 12px; }
.pipeline li div { display: flex; flex-direction: column; gap: 2px; }
.pipeline small { color: var(--vi-text-3); }
.publish-bar { display: flex; gap: var(--vi-space-3); align-items: center; }
.publish-bar .el-input { flex: 1; }
@media (max-width: 900px) {
  .engine-summary .threshold-grid, .number-grid { grid-template-columns: minmax(0, 1fr); }
  .publish-bar { flex-wrap: wrap; }
}
</style>
