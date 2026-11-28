<template>
  <div class="policy-pane">
    <StateBlock v-if="loading && !form" state="loading" title="正在读取本群审核策略" :rows="3" />
    <StateBlock v-else-if="errors.length && !form" state="error" :text="errors.join('；')" @retry="loadGroup" />
    <template v-else-if="form">
      <div class="template-bar">
        <div class="template-left">
          <span class="bar-label">策略模板</span>
          <el-select v-model="template" size="small" class="tpl-select" @change="applyTemplate">
            <el-option v-for="(v, k) in templates" :key="k" :label="templateNames[k] || k" :value="k" />
          </el-select>
          <span class="inherit-badge" :class="{ modified: overrideCount > 0 }">
            {{ overrideCount ? `已微调 ${overrideCount} 项` : '完全跟随模板' }}
          </span>
        </div>
        <div class="template-right">
          <span class="ver-pill">v{{ currentVersion }}</span>
          <el-button size="small" text @click="resetInheritance">恢复模板默认</el-button>
        </div>
      </div>

      <el-alert v-if="errors.length" type="error" :closable="false" show-icon>{{ errors.join('；') }}</el-alert>

      <section class="policy-grid">
        <article v-for="m in cards" :key="m.id" class="policy-card card" :class="m.tone">
          <div class="policy-top">
            <div class="policy-id">
              <div class="policy-icon"><el-icon><component :is="m.icon" /></el-icon></div>
              <div>
                <span class="policy-kicker">{{ m.kicker }}</span>
                <h3>{{ m.name }}</h3>
              </div>
            </div>
            <el-tag size="small" :type="m.statusType" effect="light">{{ m.status }}</el-tag>
          </div>

          <div class="policy-viz">
            <div v-if="m.switches?.length" class="mod-pills">
              <span v-for="sw in m.switches" :key="sw.label" class="mod-pill" :class="{ on: sw.on }">
                <i></i>{{ sw.label }}
              </span>
            </div>

            <div v-if="m.band" class="band-wrap">
              <div class="band-labels">
                <span>放行</span>
                <span>投票 ≥ {{ m.band.vote }}</span>
                <span>直封 ≥ {{ m.band.ban }}</span>
              </div>
              <div class="band-track" role="img" :aria-label="`AI 置信度阈值：投票 ${m.band.vote}，直封 ${m.band.ban}`">
                <i class="band-safe" :style="{ width: `${m.band.votePct}%` }"></i>
                <i class="band-vote" :style="{ width: `${Math.max(2, m.band.banPct - m.band.votePct)}%` }"></i>
                <i class="band-ban" :style="{ width: `${Math.max(2, 100 - m.band.banPct)}%` }"></i>
              </div>
            </div>

            <div v-if="m.metrics?.length" class="policy-metrics">
              <div v-for="mt in m.metrics" :key="mt.label" class="policy-metric">
                <span>{{ mt.label }}</span>
                <b>{{ mt.value }}</b>
              </div>
            </div>
          </div>

          <div class="policy-foot">
            <small>{{ m.summary }}</small>
            <el-button text type="primary" size="small" @click="advanced = { open: true, module: m.id }">
              调整 <el-icon><ArrowRight /></el-icon>
            </el-button>
          </div>
        </article>
      </section>

      <div class="publish-bar card">
        <el-input v-model="changeNote" placeholder="变更说明（可选，例如：降低本群广告误报）" maxlength="100" />
        <el-button :loading="validating" @click="validate"><el-icon><CircleCheck /></el-icon>校验</el-button>
        <el-button type="primary" :loading="publishing" @click="publish"><el-icon><Upload /></el-icon>发布策略</el-button>
      </div>
    </template>

    <el-dialog v-model="advanced.open" :title="`${groupName} · ${advancedTitle}`" width="min(680px, calc(100vw - 30px))" destroy-on-close>
      <div v-if="form" class="advanced-pane">
        <template v-if="advanced.module === 'moderation'">
          <SettingSwitch v-model="form.moderation.keywords" title="关键词识别" desc="本地规则匹配常见广告与违规词" />
          <SettingSwitch v-model="form.moderation.bayes" title="智能识别" desc="统计特征辅助评分" />
          <SettingSwitch v-model="form.moderation.ai" title="AI 复核" desc="不确定样本交由上游模型复核" />
          <SettingSwitch v-model="form.moderation.bio" title="用户简介识别" desc="仅在消息不确定时检查简介" />
          <SettingSwitch v-model="form.moderation.garbage" title="垃圾内容识别" desc="乱码与无意义刷屏消息" />
          <div class="number-grid">
            <NumberField v-model="form.moderation.bayes_warn_score" title="警告阈值" :min="0" :max="9.99" :step="0.1" />
            <NumberField v-model="form.moderation.bayes_ban_score" title="封禁阈值" :min="0.3" :max="10" :step="0.1" />
            <NumberField v-model="form.moderation.bayes_min_evidence" title="最小证据数" :min="1" :max="20" />
          </div>
        </template>

        <template v-else-if="advanced.module === 'behavior'">
          <div class="number-grid">
            <NumberField v-model="form.behavior.newcomer_days" title="新人观察窗口（天）" :min="1" :max="30" />
            <NumberField v-model="form.behavior.probe_ban_count" title="试探升级次数" :min="2" :max="10" />
            <NumberField v-model="form.behavior.cross_user_ban_count" title="同文案账号数" :min="2" :max="10" />
          </div>
        </template>

        <template v-else-if="advanced.module === 'ai'">
          <div class="number-grid">
            <NumberField v-model="form.ai.vote_confidence" title="进入投票置信度" :min="0.3" :max="0.95" :step="0.01" />
            <NumberField v-model="form.ai.auto_ban_confidence" title="自动封禁置信度" :min="0.5" :max="1" :step="0.01" />
            <NumberField v-model="form.ai.failure_threshold" title="连续失败熔断" :min="3" :max="50" />
          </div>
        </template>

        <template v-else-if="advanced.module === 'punishment'">
          <SettingSwitch v-model="form.punishment.cross_group_ban" title="跨群同步封禁" desc="高风险动作，会在关联群同步封禁违规账号" danger />
          <div class="number-grid">
            <NumberField v-model="form.punishment.vote_limit" title="投票票数" :min="2" :max="10" />
            <NumberField v-model="form.punishment.vote_timeout_minutes" title="投票超时（分钟）" :min="1" :max="60" />
            <NumberField v-model="form.punishment.warn_ban_threshold" title="警告升级次数" :min="2" :max="10" />
          </div>
        </template>

        <template v-else-if="advanced.module === 'appeal'">
          <SettingSwitch v-model="form.appeal.auto_unban" title="允许自动解封" desc="完成身份确认并满足条件后自动恢复" />
          <SettingSwitch v-model="form.appeal.auto_unmute" title="允许自动解禁言" desc="通过申诉后恢复发言" />
          <NumberField v-model="form.appeal.max_success_count" title="单人自动累计上限" :min="1" :max="20" />
        </template>
      </div>
      <template #footer><el-button type="primary" @click="advanced.open = false">完成</el-button></template>
    </el-dialog>
  </div>
</template>

<script setup>
import { computed, defineComponent, h, ref, watch } from 'vue'
import { ArrowRight, CircleCheck, Cpu, DataAnalysis, Tickets, Upload, View, Warning } from '@element-plus/icons-vue'
import { ElInputNumber, ElMessage, ElMessageBox, ElSwitch } from 'element-plus'
import { api } from '../../api'
import StateBlock from '../../components/StateBlock.vue'
import { useRequestGuard } from '../../composables/useRequestGuard'
import { countDiffFields, policyDiff } from '../../utils/policyDiff'

const props = defineProps({
  chatId: { type: [String, Number], required: true },
  groupName: { type: String, default: '' },
})

const SettingSwitch = defineComponent({
  props: { modelValue: Boolean, title: String, desc: String, danger: Boolean },
  emits: ['update:modelValue'],
  setup(p, { emit }) {
    return () => h('div', { class: ['setting-row', p.danger ? 'danger' : ''] }, [
      h('div', [h('b', p.title), h('p', p.desc)]),
      h(ElSwitch, { modelValue: p.modelValue, 'onUpdate:modelValue': v => emit('update:modelValue', v) }),
    ])
  },
})

const NumberField = defineComponent({
  props: { modelValue: Number, title: String, min: Number, max: Number, step: { type: Number, default: 1 } },
  emits: ['update:modelValue'],
  setup(p, { emit }) {
    return () => h('label', { class: 'number-field' }, [
      h('span', p.title),
      h(ElInputNumber, {
        modelValue: p.modelValue,
        min: p.min,
        max: p.max,
        step: p.step,
        precision: p.step < 1 ? 2 : 0,
        'onUpdate:modelValue': v => emit('update:modelValue', v),
      }),
    ])
  },
})

const templateNames = { standard: '标准审核', strict: '严格审核', relaxed: '宽松审核', delete_only: '仅删除模式' }
const templates = ref({})
const template = ref('standard')
const form = ref(null)
const currentVersion = ref(1)
const errors = ref([])
const changeNote = ref('')
const loading = ref(false)
const validating = ref(false)
const publishing = ref(false)
const advanced = ref({ open: false, module: '' })
const guard = useRequestGuard()

const overrideCount = computed(() => countDiffFields(policyDiff(templates.value[template.value] || {}, form.value || {})))
const advancedTitle = computed(() => ({ moderation: '内容审核', behavior: '行为识别', ai: 'AI 复核', punishment: '封禁处罚', appeal: '解封申诉' }[advanced.value.module] || '高级配置'))

const cards = computed(() => {
  const f = form.value || {}
  const mod = f.moderation || {}
  const beh = f.behavior || {}
  const ai = f.ai || {}
  const pun = f.punishment || {}
  const app = f.appeal || {}
  const voteConf = Number(ai.vote_confidence ?? 0.65)
  const banConf = Number(ai.auto_ban_confidence ?? 0.85)
  return [
    {
      id: 'moderation', name: '内容审核', kicker: '识别与过滤', icon: View, tone: 'blue',
      status: mod.ai ? '已启用' : '基础模式', statusType: mod.ai ? 'success' : 'info',
      switches: [
        { label: '关键词', on: !!mod.keywords },
        { label: '智能识别', on: !!mod.bayes },
        { label: 'AI 复核', on: !!mod.ai },
        { label: '简介识别', on: !!mod.bio },
        { label: '垃圾过滤', on: !!mod.garbage },
      ],
      metrics: [
        { label: '警告阈值', value: mod.bayes_warn_score ?? '—' },
        { label: '封禁阈值', value: mod.bayes_ban_score ?? '—' },
        { label: '最小证据', value: mod.bayes_min_evidence ?? '—' },
      ],
      summary: '本地规则优先，不确定样本交由 AI 复核',
    },
    {
      id: 'behavior', name: '行为识别', kicker: '账号与上下文', icon: DataAnalysis, tone: 'amber',
      status: '自动运行', statusType: 'success',
      metrics: [
        { label: '新人观察', value: beh.newcomer_days != null ? `${beh.newcomer_days} 天` : '—' },
        { label: '试探升级', value: beh.probe_ban_count != null ? `${beh.probe_ban_count} 次` : '—' },
        { label: '同文案协同', value: beh.cross_user_ban_count != null ? `${beh.cross_user_ban_count} 账号` : '—' },
      ],
      summary: '识别新号刷屏、试探发言与跨账号协同引流',
    },
    {
      id: 'ai', name: 'AI 复核', kicker: '置信度路由', icon: Cpu, tone: 'violet',
      status: mod.ai ? '按需复核' : '未启用', statusType: mod.ai ? 'success' : 'info',
      band: {
        vote: voteConf.toFixed(2),
        ban: banConf.toFixed(2),
        votePct: Math.round(Math.max(10, Math.min(85, voteConf * 100))),
        banPct: Math.round(Math.max(20, Math.min(96, banConf * 100))),
      },
      summary: `连续失败 ${ai.failure_threshold ?? '—'} 次熔断`,
    },
    {
      id: 'punishment', name: '封禁处罚', kicker: '警告与投票', icon: Warning, tone: 'red',
      status: pun.cross_group_ban ? '含跨群传播' : '本群处置', statusType: pun.cross_group_ban ? 'warning' : 'success',
      metrics: [
        { label: '投票票数', value: pun.vote_limit != null ? `${pun.vote_limit} 票` : '—' },
        { label: '投票超时', value: pun.vote_timeout_minutes != null ? `${pun.vote_timeout_minutes} 分` : '—' },
        { label: '警告升级', value: pun.warn_ban_threshold != null ? `${pun.warn_ban_threshold} 次` : '—' },
      ],
      summary: pun.cross_group_ban ? '高危违规将在关联群组同步封禁' : '处罚动作仅在当前群生效',
    },
    {
      id: 'appeal', name: '解封申诉', kicker: '自动恢复', icon: Tickets, tone: 'green',
      status: app.auto_unban ? '自动处理' : '人工处理', statusType: 'success',
      switches: [
        { label: '自动解封', on: !!app.auto_unban },
        { label: '自动解禁言', on: !!app.auto_unmute },
      ],
      metrics: [{ label: '单人自动上限', value: app.max_success_count != null ? `${app.max_success_count} 次` : '—' }],
      summary: '通过身份确认且未达累计上限时自动恢复',
    },
  ]
})

async function loadGroup() {
  const id = String(props.chatId || '')
  if (!id) return
  const req = guard.begin()
  loading.value = true
  try {
    const d = await api.groupSettings(id)
    if (!req.isCurrent() || String(props.chatId) !== id) return
    templates.value = d.templates || {}
    template.value = d.binding?.template || 'standard'
    form.value = structuredClone(d.effective)
    currentVersion.value = d.version || 1
    errors.value = []
  } catch (e) {
    if (req.isCurrent()) errors.value = [e.response?.data?.error || '群组策略读取失败']
  } finally {
    if (req.isCurrent()) loading.value = false
  }
}

function applyTemplate() {
  if (templates.value[template.value]) form.value = structuredClone(templates.value[template.value])
}
function resetInheritance() {
  applyTemplate()
  ElMessage.success('已恢复推荐模板，点击“发布策略”后生效')
}
async function validate() {
  validating.value = true
  try {
    await api.validateSettings(form.value)
    errors.value = []
    ElMessage.success('配置校验通过')
  } catch (e) {
    errors.value = e.response?.data?.errors || [e.message]
  } finally {
    validating.value = false
  }
}
async function publish() {
  try {
    await ElMessageBox.confirm(`确认发布「${props.groupName || props.chatId}」的审核策略？`, '发布群组策略', { type: 'warning' })
  } catch { return }
  publishing.value = true
  try {
    const d = await api.publishGroupSettings(props.chatId, {
      template: template.value,
      overrides: policyDiff(templates.value[template.value] || {}, form.value),
      expected_version: currentVersion.value,
      change_note: changeNote.value || '更新群组策略',
    })
    ElMessage.success(`已发布 v${d.version}`)
    changeNote.value = ''
    await loadGroup()
  } catch (e) {
    errors.value = e.response?.data?.errors || [e.response?.data?.error || e.message]
  } finally {
    publishing.value = false
  }
}

watch(() => props.chatId, loadGroup, { immediate: true })
</script>

<style scoped>
.policy-pane { display: flex; flex-direction: column; gap: 12px; }
.template-bar {
  display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
  padding: 10px 14px; border-radius: 10px; border: 1px solid var(--vi-border); background: var(--vi-surface);
}
.template-left, .template-right { display: inline-flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.bar-label { font-size: 12px; color: var(--vi-text-3); }
.tpl-select { width: 138px; }
.inherit-badge { font-size: 11.5px; color: var(--vi-text-3); padding: 2px 8px; border-radius: 6px; background: var(--vi-surface-2); }
.inherit-badge.modified { color: var(--vi-brand-text); background: var(--vi-brand-soft); }
.ver-pill { font-family: var(--vi-font-mono); font-size: 11px; color: var(--vi-text-3); padding: 2px 7px; border-radius: 999px; border: 1px solid var(--vi-border); }

.policy-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
.policy-card { position: relative; display: flex; flex-direction: column; gap: 12px; padding: 14px 15px 12px; --p-accent: var(--vi-brand); transition: border-color var(--vi-dur-fast) ease, box-shadow var(--vi-dur-fast) ease; }
.policy-card:hover { border-color: var(--vi-border-strong); box-shadow: var(--vi-shadow-2); }
.policy-card::before { content: ""; position: absolute; inset: 0 0 auto 0; height: 2px; background: linear-gradient(90deg, transparent, var(--p-accent), transparent); opacity: .45; transition: opacity var(--vi-dur-fast) ease; }
.policy-card:hover::before { opacity: .9; }
.policy-card.blue { --p-accent: var(--vi-brand); }
.policy-card.amber { --p-accent: var(--vi-warning); }
.policy-card.violet { --p-accent: var(--vi-violet); }
.policy-card.red { --p-accent: var(--vi-danger); }
.policy-card.green { --p-accent: var(--vi-success); }

@media (min-width: 960px) {
  .policy-grid > .policy-card:last-child:nth-child(odd) { grid-column: 1 / -1; }
  .policy-grid > .policy-card:last-child:nth-child(odd) .policy-viz { display: flex; align-items: center; justify-content: space-between; gap: 16px; }
  .policy-grid > .policy-card:last-child:nth-child(odd) .policy-metrics { min-width: 200px; flex: 0 0 auto; }
}

.policy-top { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
.policy-id { display: flex; align-items: center; gap: 10px; min-width: 0; }
.policy-icon { width: 32px; height: 32px; border-radius: 8px; border: 1px solid var(--vi-border); background: var(--vi-surface-2); color: var(--p-accent); display: inline-grid; place-items: center; flex: none; }
.policy-kicker { display: block; font-size: 10.5px; color: var(--vi-text-3); }
.policy-id h3 { font-size: 13.5px; font-weight: 650; }
.policy-viz { display: grid; gap: 10px; }

.mod-pills { display: flex; flex-wrap: wrap; gap: 6px; }
.mod-pill { display: inline-flex; align-items: center; gap: 5px; padding: 2px 8px; border-radius: 6px; font-size: 11px; border: 1px solid var(--vi-border); background: var(--vi-surface-2); color: var(--vi-text-3); }
.mod-pill i { width: 6px; height: 6px; border-radius: 50%; background: var(--vi-dot-idle); }
.mod-pill.on { border-color: var(--vi-success-border); background: var(--vi-success-bg); color: var(--vi-success); font-weight: 550; }
.mod-pill.on i { background: var(--vi-dot-ok); }

.band-wrap { display: grid; gap: 5px; }
.band-labels { display: flex; justify-content: space-between; font-size: 10.5px; color: var(--vi-text-3); font-family: var(--vi-font-num); }
.band-track { display: flex; gap: 2px; height: 7px; border-radius: 999px; overflow: hidden; background: var(--vi-track); }
.band-track i { display: block; height: 100%; }
.band-safe { background: var(--vi-success); opacity: .75; }
.band-vote { background: var(--vi-warning); }
.band-ban { background: var(--vi-danger); }

.policy-metrics { display: grid; grid-template-columns: repeat(auto-fit, minmax(92px, 1fr)); gap: 8px; }
.policy-metric { padding: 7px 10px; border-radius: 8px; border: 1px solid var(--vi-border); background: var(--vi-surface-2); display: grid; gap: 2px; }
.policy-metric span { font-size: 10.5px; color: var(--vi-text-3); }
.policy-metric b { font-family: var(--vi-font-num); font-size: 14px; font-weight: 650; color: var(--vi-text); }

.policy-foot { margin-top: auto; padding-top: 8px; border-top: 1px solid var(--vi-border-subtle); display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.policy-foot small { font-size: 11px; color: var(--vi-text-3); }

.publish-bar { display: flex; align-items: center; gap: 10px; padding: 11px 14px; }
.publish-bar .el-input { flex: 1 1 auto; }
.advanced-pane { display: grid; gap: 12px; }

@media (max-width: 960px) {
  .policy-grid { grid-template-columns: minmax(0, 1fr); }
  .publish-bar { flex-wrap: wrap; }
}
</style>
