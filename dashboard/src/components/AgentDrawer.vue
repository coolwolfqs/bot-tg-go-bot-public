<template>
  <el-drawer
    :model-value="modelValue"
    size="min(520px, 100vw)"
    :with-header="false"
    append-to-body
    class="agent-drawer"
    @update:model-value="$emit('update:modelValue', $event)"
  >
    <div class="drawer-shell">
      <header class="drawer-head">
        <div class="drawer-title">
          <span class="drawer-ico"><el-icon><MagicStick /></el-icon></span>
          <div>
            <b>受控 AI 配置助手</b>
            <small>只生成预览 · 发布前必须由你确认</small>
          </div>
        </div>
        <div class="drawer-controls">
          <el-select v-model="chatId" size="small" class="ctx-select" placeholder="选择群组上下文" @change="onGroupChange">
            <el-option v-for="g in groups" :key="g.id" :label="g.name || String(g.id)" :value="Number(g.id)" />
          </el-select>
          <button type="button" class="icon-btn" aria-label="关闭助手" @click="$emit('update:modelValue', false)">✕</button>
        </div>
      </header>

      <div class="copilot-strip">
        <div class="copilot-head">
          <span>运营建议</span>
          <el-button size="small" text type="primary" :loading="recommending" :disabled="!chatId" @click="loadRecommendations">
            {{ recommendations.length ? '重新分析' : '分析当前群' }}
          </el-button>
        </div>
        <div v-if="recommendations.length" class="copilot-list">
          <button v-for="item in recommendations" :key="item.title" type="button" class="copilot-chip" @click="ask(item.prompt)">
            <el-tag size="small" :type="riskType(item.level)">{{ riskLabel(item.level) }}</el-tag>
            <span>{{ item.title }}</span>
          </button>
        </div>
      </div>

      <div ref="scrollBox" class="chat-body">
        <div v-for="(item, index) in messages" :key="index" class="msg-row" :class="item.role">
          <div class="msg-bubble" :class="[{ loading: item.loading }, item.role === 'assistant' ? 'md' : '']">
            <template v-if="item.role === 'assistant'">
              <span v-if="item.loading">{{ item.content }}</span>
              <div v-else v-html="renderMarkdown(item.content)"></div>
            </template>
            <template v-else>{{ item.content }}</template>
          </div>

          <small v-if="item.modelInfo" class="msg-meta">{{ item.aiUsed ? 'AI' : '本地兜底' }} · {{ item.modelInfo }}</small>

          <div v-if="item.plan" class="plan-card" :class="item.plan.risk">
            <div class="plan-head">
              <div>
                <b>变更预览 · {{ item.plan.target }}</b>
                <small>有效 {{ Math.max(0, Math.ceil((item.plan.expiresAt - Date.now()) / 60000)) }} 分钟</small>
              </div>
              <el-tag size="small" :type="riskType(item.plan.risk)">{{ riskLabel(item.plan.risk) }}风险</el-tag>
            </div>
            <div v-for="action in item.plan.actions" :key="action.tool + (action.chatId || '')" class="plan-action">
              <div class="action-title"><b>{{ action.preview?.module || action.tool }}</b><span>{{ action.reason }}</span></div>
              <div class="change-list">
                <div v-for="line in previewLines(action.preview)" :key="line" class="change-line">
                  <span>{{ line.split(' → ')[0] }}</span>
                  <b>{{ line.includes(' → ') ? line.split(' → ')[1] : line }}</b>
                </div>
              </div>
            </div>
            <div class="plan-foot">
              <small><el-icon><Lock /></el-icon> 仅修改配置并写审计</small>
              <div v-if="!item.plan.status">
                <el-button size="small" text @click="rejectPlan(item)">取消</el-button>
                <el-button size="small" type="primary" :loading="item.approving" @click="approvePlan(item)">确认应用</el-button>
              </div>
              <el-tag v-else size="small" :type="item.plan.status === 'applied' ? 'success' : 'info'">
                {{ item.plan.status === 'applied' ? '已发布' : '已取消' }}
              </el-tag>
            </div>
          </div>

          <div v-if="item.suggestions?.length" class="suggestions">
            <el-button v-for="s in item.suggestions" :key="s" size="small" plain @click="ask(s)">{{ s }}</el-button>
          </div>
        </div>
      </div>

      <footer class="drawer-foot">
        <div class="quick-prompts">
          <button v-for="p in quickPrompts" :key="p" type="button" class="prompt-pill" @click="ask(p)">{{ p }}</button>
        </div>
        <div class="composer">
          <el-input
            v-model="input"
            type="textarea"
            :rows="2"
            resize="none"
            maxlength="2000"
            :disabled="sending || !chatId"
            placeholder="例如：关闭本群 AI 审核，先给我看预览"
            @keydown.enter.exact.prevent="ask()"
          />
          <el-button class="send-btn" type="primary" :loading="sending" :disabled="!chatId || !input.trim()" @click="ask()">
            <el-icon><Promotion /></el-icon>发送
          </el-button>
        </div>
      </footer>
    </div>
  </el-drawer>
</template>

<script setup>
import { computed, nextTick, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Lock, MagicStick, Promotion } from '@element-plus/icons-vue'
import { api } from '../api'
import { useConsoleStore } from '../stores/console'
import { useRequestGuard } from '../composables/useRequestGuard'
import { renderSafeMarkdown } from '../utils/markdown'

const props = defineProps({ modelValue: { type: Boolean, default: false } })
defineEmits(['update:modelValue'])

const consoleStore = useConsoleStore()
const chatId = ref(null)
const input = ref('')
const sending = ref(false)
const recommending = ref(false)
const recommendations = ref([])
const scrollBox = ref(null)
const recGuard = useRequestGuard()

const groups = computed(() => consoleStore.groups || [])
const quickPrompts = ['分析当前群风险', '关闭本群 AI 审核', '开启入群验证码']
const messages = ref([
  { role: 'assistant', content: '你好，我是全局受控配置助手。选择目标群组后，我可以读取配置、分析风险并生成需你确认的变更预览。' },
])

function riskType(level) { return level === 'high' ? 'danger' : level === 'medium' ? 'warning' : 'success' }
function riskLabel(level) { return level === 'high' ? '高' : level === 'medium' ? '中' : '低' }

function normalizeAgentMessage(value) {
  let text = String(value || '').replace(/\r\n/g, '\n').trim()
  const protocol = /["'](?:tool|actions|changes|suggested_questions|intent)["']\s*:|\b(?:tool|actions|changes)\s*:/i
  text = text.replace(/```(?:json|javascript|js|typescript|ts|bash|shell|sh|python|go)?\s*([\s\S]*?)```/gi, (block, body) => (protocol.test(body) ? '' : block))
  if (/^\s*[\[{]/.test(text) && protocol.test(text)) {
    try { const parsed = JSON.parse(text); text = typeof parsed.message === 'string' ? parsed.message : '' } catch { text = '' }
  }
  return text.replace(/\n{3,}/g, '\n\n').trim()
}
function renderMarkdown(value) { return renderSafeMarkdown(value, { normalize: normalizeAgentMessage }) }

function formatValue(v) { return typeof v === 'boolean' ? (v ? '开启' : '关闭') : v === undefined ? '—' : typeof v === 'object' ? JSON.stringify(v) : String(v) }
function previewLines(preview) {
  const lines = [], before = preview?.before || {}, after = preview?.after || {}
  const walk = (a, b, prefix = '') => {
    for (const key of new Set([...Object.keys(a || {}), ...Object.keys(b || {})])) {
      const next = prefix ? `${prefix}.${key}` : key
      if (a?.[key] && b?.[key] && typeof a[key] === 'object' && typeof b[key] === 'object' && !Array.isArray(a[key]) && !Array.isArray(b[key])) walk(a[key], b[key], next)
      else if (JSON.stringify(a?.[key]) !== JSON.stringify(b?.[key])) lines.push(`${next} → ${formatValue(b?.[key])}`)
    }
  }
  walk(before, after)
  if (!lines.length && preview?.changes) lines.push('策略模板或配置已更新 → 确认后生效')
  return lines.slice(0, 10)
}

async function scrollBottom() {
  await nextTick()
  if (scrollBox.value) scrollBox.value.scrollTop = scrollBox.value.scrollHeight
}

function onGroupChange(val) {
  consoleStore.activeGroupId = Number(val)
  recommendations.value = []
}

async function loadRecommendations() {
  const id = Number(chatId.value)
  if (!Number.isFinite(id) || id === 0) return
  const req = recGuard.begin()
  recommending.value = true
  try {
    const data = await api.agentRecommend(id)
    if (req.isCurrent() && Number(chatId.value) === id) recommendations.value = data.items || []
  } catch (e) {
    if (req.isCurrent()) ElMessage.error(e.response?.data?.error || '运营建议读取失败')
  } finally {
    if (req.isCurrent()) recommending.value = false
  }
}

async function ask(prompt = input.value) {
  const text = String(prompt || '').trim()
  if (!text || sending.value || !chatId.value) return
  input.value = ''
  messages.value.push({ role: 'user', content: text })
  const loadingMsg = { role: 'assistant', content: '正在分析当前群组上下文…', loading: true }
  messages.value.push(loadingMsg)
  sending.value = true
  await scrollBottom()
  try {
    const history = messages.value.filter(x => !x.loading).slice(-8).map(x => ({ role: x.role, content: x.content }))
    const result = await api.agentChat({ chatId: chatId.value, message: text, scenarioId: 'console', history })
    Object.assign(loadingMsg, {
      content: result.message,
      loading: false,
      plan: result.plan || null,
      suggestions: result.suggestedQuestions || [],
      modelInfo: result.serviceId ? `${result.serviceId} · ${result.model}` : result.model,
      aiUsed: result.aiUsed,
    })
  } catch (e) {
    loadingMsg.content = e.response?.data?.error || 'Agent 暂时无法完成分析，请稍后重试'
    loadingMsg.loading = false
  } finally {
    sending.value = false
    await scrollBottom()
  }
}

async function approvePlan(item) {
  if (!item.plan) return
  if (item.plan.risk === 'high') {
    try { await ElMessageBox.confirm('高风险操作可能影响识别准确率或全局能力，确认继续发布？', '确认高风险变更', { type: 'warning' }) } catch { return }
  }
  item.approving = true
  try {
    await api.agentApprove(item.plan.id, item.plan.risk === 'high')
    item.plan.status = 'applied'
    item.content += '\n\n已完成发布，配置已生效。'
    ElMessage.success('Agent 变更已发布')
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '发布失败')
  } finally {
    item.approving = false
  }
}

async function rejectPlan(item) {
  if (!item.plan) return
  await api.agentReject(item.plan.id)
  item.plan.status = 'rejected'
  item.content += '\n\n已取消本次变更。'
}

watch(
  () => [props.modelValue, consoleStore.activeGroupId, groups.value.length],
  ([open]) => {
    if (!open) return
    if (consoleStore.activeGroupId) chatId.value = Number(consoleStore.activeGroupId)
    else if (!chatId.value && groups.value.length) chatId.value = Number(groups.value[0].id)
  },
  { immediate: true },
)
</script>

<style>
.agent-drawer .el-drawer__body { padding: 0; overflow: hidden; }
</style>

<style scoped>
.drawer-shell { display: flex; flex-direction: column; height: 100%; background: var(--vi-surface); }
.drawer-head {
  display: flex; align-items: center; justify-content: space-between; gap: 10px;
  padding: 13px 16px; border-bottom: 1px solid var(--vi-border); background: var(--vi-surface-2);
}
.drawer-title { display: flex; align-items: center; gap: 9px; min-width: 0; }
.drawer-ico { width: 30px; height: 30px; border-radius: 8px; display: grid; place-items: center; color: var(--vi-violet); background: var(--vi-violet-bg); border: 1px solid var(--vi-violet-border); flex: none; }
.drawer-title b { display: block; font-size: 13.5px; color: var(--vi-text); }
.drawer-title small { font-size: 11px; color: var(--vi-text-3); }
.drawer-controls { display: inline-flex; align-items: center; gap: 8px; }
.ctx-select { width: 142px; }

.copilot-strip { padding: 8px 16px; border-bottom: 1px solid var(--vi-border); background: var(--vi-surface); display: grid; gap: 6px; }
.copilot-head { display: flex; align-items: center; justify-content: space-between; font-size: 11.5px; font-weight: 600; color: var(--vi-text-3); }
.copilot-list { display: flex; flex-wrap: wrap; gap: 6px; }
.copilot-chip {
  display: inline-flex; align-items: center; gap: 6px; padding: 3px 8px; border-radius: 7px;
  border: 1px solid var(--vi-border); background: var(--vi-surface-2); color: var(--vi-text-2); font-size: 11.5px; cursor: pointer;
}
.copilot-chip:hover { border-color: var(--vi-brand); color: var(--vi-text); }

.chat-body { flex: 1 1 auto; overflow-y: auto; padding: 14px 16px; display: flex; flex-direction: column; gap: 12px; }
.msg-row { display: flex; flex-direction: column; gap: 5px; max-width: 92%; }
.msg-row.user { align-self: flex-end; align-items: flex-end; }
.msg-row.assistant { align-self: flex-start; align-items: flex-start; }
.msg-bubble {
  padding: 10px 13px; border-radius: 12px; font-size: 12.5px; line-height: 1.6;
  border: 1px solid var(--vi-border); background: var(--vi-surface-2); color: var(--vi-text);
}
.msg-row.user .msg-bubble { background: var(--vi-brand); border-color: var(--vi-brand); color: var(--vi-brand-on); }
.msg-meta { font-size: 10.5px; color: var(--vi-text-3); font-family: var(--vi-font-mono); }

.plan-card {
  width: 100%; border-radius: 10px; border: 1px solid var(--vi-brand-soft-border); background: var(--vi-surface);
  padding: 11px 12px; display: grid; gap: 8px;
}
.plan-card.high { border-color: var(--vi-danger-border); }
.plan-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.plan-head b { display: block; font-size: 12.5px; color: var(--vi-text); }
.plan-head small { font-size: 10.5px; color: var(--vi-text-3); }
.plan-action { display: grid; gap: 4px; padding-top: 6px; border-top: 1px dashed var(--vi-border); }
.action-title { display: flex; gap: 8px; font-size: 11.5px; color: var(--vi-text-2); }
.change-list { display: grid; gap: 3px; font-family: var(--vi-font-mono); font-size: 11px; }
.change-line { display: flex; justify-content: space-between; gap: 8px; padding: 3px 7px; border-radius: 5px; background: var(--vi-surface-2); }
.plan-foot { display: flex; align-items: center; justify-content: space-between; gap: 8px; padding-top: 6px; border-top: 1px solid var(--vi-border-subtle); font-size: 11px; color: var(--vi-text-3); }
.suggestions { display: flex; flex-wrap: wrap; gap: 6px; }

.drawer-foot { padding: 10px 14px 14px; border-top: 1px solid var(--vi-border); background: var(--vi-surface-2); display: grid; gap: 8px; }
.quick-prompts { display: flex; flex-wrap: wrap; gap: 5px; }
.prompt-pill {
  height: 26px; padding: 0 10px; border-radius: 999px; border: 1px solid var(--vi-border); background: var(--vi-surface);
  color: var(--vi-text-2); font-size: 11.5px; cursor: pointer; transition: var(--vi-transition-control);
}
.prompt-pill:hover { border-color: var(--vi-brand-soft-border); background: var(--vi-brand-soft); color: var(--vi-brand-text); }
.composer { display: flex; align-items: stretch; gap: 8px; }
.composer .el-textarea { flex: 1 1 auto; }
.send-btn { height: auto; padding: 0 14px; }
</style>
