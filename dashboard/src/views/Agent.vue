<template>
  <div class="agent-page">
    <section class="agent-toolbar module-hero card">
      <div class="agent-intro module-hero-main"><span class="module-icon"><FluentIcon name="agent" :size="24" /></span><div><span class="module-kicker">CONTROLLED CONFIG AGENT</span><h2>让机器人帮你配置和复核</h2><p>Agent 只生成受控预览，发布前必须由管理员确认。</p></div></div>
      <div class="agent-selectors"><div class="group-picker"><span>运行时群组变量</span><el-select v-model="chatId" size="small" placeholder="选择群组" @change="reloadContext"><el-option v-for="g in groups" :key="g.id" :label="g.name || String(g.id)" :value="Number(g.id)" /></el-select></div><el-tag type="primary" effect="plain">全局 Agent · 群组仅用于本次上下文</el-tag><el-button class="model-refresh" text circle size="small" :loading="profileLoading" aria-label="刷新 Agent 配置" @click="loadAgentProfiles"><el-icon><Refresh /></el-icon></el-button></div>
    </section>

    <section class="service-panel card">
      <div class="panel-head service-head"><div class="section-heading"><span class="section-icon"><el-icon><ChatDotRound /></el-icon></span><div><b>全局 Agent 场景</b><small>固定三类：封禁研判、私聊、群聊。这里只关联 Harness 和受控模式；Harness 的模型路由、提示词、输出格式在左侧“模型配置”维护。</small></div></div><div class="service-actions"><el-button size="small" text :loading="profileLoading" @click="loadAgentProfiles"><el-icon><Refresh /></el-icon>刷新</el-button></div></div>
      <div class="service-grid">
        <div v-for="scenario in scenarios" :key="scenario.id" class="service-card">
          <div class="service-card-head"><div><b>{{ scenario.name }}</b><small>{{ scenario.id }} · {{ modeLabel(scenario.mode) }}</small></div><el-tag size="small" :type="scenario.enabled ? 'success' : 'info'">{{ scenario.enabled ? '已启用' : '已停用' }}</el-tag></div>
          <div class="service-meta"><span>Harness：{{ harnessLabel(scenario.harnessRef) }}</span><span>路由：{{ harnessById(scenario.harnessRef)?.routeId || '未关联' }}</span><span>{{ harnessById(scenario.harnessRef)?.requireConfirmation ? '需要确认' : '自动运行' }}</span></div>
          <div class="service-card-foot"><el-switch :model-value="scenario.enabled" size="small" active-text="启用" @change="toggleScenario(scenario, $event)"/><div><el-button size="small" text type="primary" @click="openScenario(scenario)">编辑场景</el-button></div></div>
        </div>
        <el-empty v-if="!scenarios.length && !profileLoading" description="尚未配置 Agent 场景" :image-size="54" />
      </div>
      <div class="agent-policy-bar"><div class="policy-title"><b>对话入口</b><small>群聊只响应 /chat 或 @机器人，审核命中和处罚路径不会触发 Agent。群聊默认关闭，确认后再开启。</small></div><div class="policy-switches"><label><span>总开关</span><el-switch v-model="policy.enabled" size="small" /></label><label><span>私聊</span><el-switch v-model="policy.privateEnabled" size="small" /></label><label><span>群聊</span><el-switch v-model="policy.groupEnabled" size="small" /></label><label><span>群聊需 @</span><el-switch v-model="policy.groupRequireMention" size="small" /></label><el-button size="small" type="primary" :loading="policySaving" @click="saveAgentPolicy">保存入口策略</el-button></div></div>
    </section>

    <el-dialog v-model="profileDialog" title="编辑全局 Agent 场景" width="520px" destroy-on-close>
      <el-form label-position="top" size="small" class="service-form">
        <div class="form-two"><el-form-item label="场景 ID"><el-input v-model="profileForm.id" disabled /></el-form-item><el-form-item label="显示名称"><el-input v-model="profileForm.name" /></el-form-item></div>
        <div class="form-three"><el-form-item label="应用场景"><el-input v-model="profileForm.scenario" disabled /></el-form-item><el-form-item label="受控模式"><el-select v-model="profileForm.mode" style="width:100%"><el-option label="观察（只回答）" value="observe" /><el-option label="规划（生成计划）" value="plan" /><el-option label="确认（发布前确认）" value="confirm" /><el-option label="执行（受策略约束）" value="execute" /></el-select></el-form-item><el-form-item label="状态"><el-switch v-model="profileForm.enabled" /></el-form-item></div>
        <el-form-item label="关联 Harness"><el-select v-model="profileForm.harnessRef" filterable style="width:100%" placeholder="在模型配置中维护 Harness"><el-option v-for="harness in harnesses" :key="harness.id" :label="`${harness.name} · ${harness.id}`" :value="harness.id" /></el-select></el-form-item>
        <p class="collapse-note">场景不保存群组、模型地址、Token 或提示词。群组只在消息到达/控制台测试时作为运行时变量传入。</p>
      </el-form>
      <template #footer><el-button @click="profileDialog=false">取消</el-button><el-button type="primary" :loading="profileSaving" @click="saveScenario">保存场景</el-button></template>
    </el-dialog>

    <div class="agent-layout">
      <section class="chat-panel card">
        <div class="panel-head"><div class="section-heading"><span class="section-icon"><el-icon><ChatDotRound /></el-icon></span><div><b>Agent 对话</b><small>读取 · 分析 · 预览 · 确认发布</small></div></div><el-tag size="small" effect="plain" type="success">受控模式</el-tag></div>
        <div ref="scrollBox" class="chat-scroll">
          <div v-for="(item, index) in messages" :key="index" class="message-row" :class="item.role">
            <div v-if="item.role==='assistant'" class="avatar"><el-icon><MagicStick /></el-icon></div>
            <div class="message-content"><div class="message-bubble" :class="[{ loading:item.loading }, item.role === 'assistant' ? 'assistant-markdown' : '']"><template v-if="item.role === 'assistant'"><span v-if="item.loading">{{ item.content }}</span><div v-else v-html="renderMarkdown(item.content)"></div><span v-if="item.loading" class="typing">•••</span></template><template v-else>{{ item.content }}</template></div><small v-if="item.modelInfo" class="model-meta">{{ item.aiUsed ? 'AI 已调用' : '本地规则兜底' }} · {{ item.modelInfo }}</small>
              <div v-if="item.plan" class="plan-card" :class="item.plan.risk">
                <div class="plan-head"><div><b>变更预览</b><small>{{ item.plan.target }} · 计划有效 {{ Math.max(0, Math.ceil((item.plan.expiresAt-Date.now())/60000)) }} 分钟</small></div><el-tag size="small" :type="riskType(item.plan.risk)">{{ riskLabel(item.plan.risk) }}风险</el-tag></div>
                <div v-for="action in item.plan.actions" :key="action.tool + (action.chatId || '')" class="plan-action">
                  <div class="action-title"><span class="action-dot"></span><b>{{ action.preview?.module || action.tool }}</b><span>{{ action.reason }}</span></div>
                  <div class="change-list"><div v-for="line in previewLines(action.preview)" :key="line" class="change-line"><span>{{ line.split(' → ')[0] }}</span><b>{{ line.includes(' → ') ? line.split(' → ')[1] : line }}</b></div></div>
                </div>
                <div class="plan-foot"><small><el-icon><Lock /></el-icon> 不执行命令 · 不触碰凭据 · 发布写入审计</small><div v-if="!item.plan.status"><el-button size="small" text @click="rejectPlan(item)">取消</el-button><el-button size="small" type="primary" :loading="item.approving" @click="approvePlan(item)">确认应用</el-button></div><el-tag v-else size="small" :type="item.plan.status === 'applied' ? 'success' : 'info'">{{ item.plan.status === 'applied' ? '已发布' : '已取消' }}</el-tag></div>
              </div>
              <div v-if="item.suggestions?.length" class="suggestions"><el-button v-for="suggestion in item.suggestions" :key="suggestion" size="small" plain @click="ask(suggestion)">{{ suggestion }}</el-button></div>
            </div>
          </div>
        </div>
        <div class="quick-row"><span>常用操作</span><el-button v-for="prompt in quickPrompts" :key="prompt" size="small" round @click="ask(prompt)">{{ prompt }}</el-button></div>
        <div class="composer"><el-input v-model="input" type="textarea" :rows="2" resize="none" maxlength="2000" show-word-limit :disabled="sending || !chatId" placeholder="例如：关闭本群 AI 审核，先给我看预览" @keydown.enter.exact.prevent="ask()"/><el-button type="primary" :loading="sending" :disabled="!chatId || !input.trim()" @click="ask()"><el-icon><Promotion /></el-icon>发送</el-button></div>
      </section>

      <aside class="context-column">
        <section class="card context-card"><div class="card-head"><div><span class="overline">CURRENT CONTEXT</span><b>{{ currentGroup?.name || '未选择群组' }}</b></div><el-tag size="small" effect="plain">v{{ context.settingsVersion || '—' }}</el-tag></div><div class="context-body"><div class="context-row"><span>策略模板</span><b>{{ context.binding?.template || 'standard' }}</b></div><div class="context-row"><span>入群验证码</span><el-tag size="small" :type="context.controls?.captcha?.enabled ? 'success':'info'">{{ context.controls?.captcha?.enabled ? '开启':'关闭' }}</el-tag></div><div class="context-row"><span>AI 审核</span><el-tag size="small" :type="context.policy?.effective?.moderation?.ai ? 'success':'info'">{{ context.policy?.effective?.moderation?.ai ? '开启':'关闭' }}</el-tag></div><div class="context-row"><span>关键词</span><b>{{ context.wordlists?.keyword_patterns ?? '—' }} 条</b></div></div></section>
        <section class="card recommendation-card"><div class="card-head"><div><span class="overline">OPS COPILOT</span><b>运营建议</b></div><el-button size="small" text type="primary" :loading="recommending" @click="loadRecommendations">重新分析</el-button></div><div class="recommend-list"><div v-for="item in recommendations" :key="item.title" class="recommend-item"><div class="recommend-title"><el-tag size="small" :type="riskType(item.level)">{{ riskLabel(item.level) }}</el-tag><b>{{ item.title }}</b></div><p>{{ item.detail }}</p><el-button text type="primary" size="small" @click="ask(item.prompt)">让 Agent 处理 <el-icon><ArrowRight /></el-icon></el-button></div><el-empty v-if="!recommendations.length" description="正在读取建议" :image-size="50" /></div></section>
        <section class="guardrail-note"><el-icon><CircleCheck /></el-icon><div><b>安全边界</b><p>每次写入都需要确认。高风险操作（模型、词表、跨群封禁、关闭验证码）会额外提示。</p></div></section>
      </aside>
    </div>
  </div>
</template>

<script setup>
import { ref, computed, onMounted, nextTick } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { marked } from 'marked'
import { api } from '../api'
import FluentIcon from '../components/FluentIcon.vue'

const groups = ref([]), chatId = ref(null), input = ref(''), sending = ref(false), recommending = ref(false), scrollBox = ref(null)
const context = ref({}), recommendations = ref([]), scenarios = ref([]), modelProfile = ref({})
const profileLoading = ref(false), profileSaving = ref(false), profileDialog = ref(false), editingProfileId = ref(''), profileVersion = ref(1), policyVersion = ref(1)
const policy = ref({ enabled: true, privateEnabled: true, groupEnabled: true, groupRequireMention: true, groupAllowCommands: true, maxTurns: 8, maxMessageRunes: 2000, maxReplyRunes: 3800 }), policySaving = ref(false)
const profileForm = ref({ id: '', name: '', scenario: '', mode: 'observe', enabled: true, harnessRef: '' })
const messages = ref([{ role: 'assistant', content: '你好，我是 8099 全局配置 Agent。请选择一个群组作为本次运行时上下文，我可以读取配置、分析风险，并生成可确认的变更预览。场景和 Harness 配置不会绑定到某一个群。' }])
const quickPrompts = ['分析当前群风险', '关闭本群 AI 审核', '开启入群验证码', '欢迎语改为：欢迎 {name} 加入！']
const currentGroup = computed(() => groups.value.find(g => Number(g.id) === Number(chatId.value)))
const harnesses = computed(() => Array.isArray(modelProfile.value.harnesses) ? modelProfile.value.harnesses : [])
function riskType(level) { return level === 'high' ? 'danger' : level === 'medium' ? 'warning' : 'success' }
function riskLabel(level) { return level === 'high' ? '高' : level === 'medium' ? '中' : '低' }
function modeLabel(mode) { return ({ observe: '观察', plan: '规划', confirm: '确认', execute: '执行' })[mode] || mode || '未设置' }
function harnessById(id) { return harnesses.value.find(harness => harness.id === id) }
function harnessLabel(id) { return harnessById(id)?.name || id || '未关联 Harness' }
const markdownRenderer = new marked.Renderer()
markdownRenderer.html = () => ''
function normalizeAgentMessage(value) {
  let text = String(value || '').replace(/\r\n/g, '\n').trim()
  const protocol = /["'](?:tool|actions|changes|suggested_questions|intent)["']\s*:|\b(?:tool|actions|changes)\s*:/i
  text = text.replace(/```(?:json|javascript|js|typescript|ts|bash|shell|sh|python|go)?\s*([\s\S]*?)```/gi, (block, body) => protocol.test(body) ? '' : block)
  if (/^\s*[\[{]/.test(text) && protocol.test(text)) {
    try { const parsed = JSON.parse(text); text = typeof parsed.message === 'string' ? parsed.message : '' } catch { text = '' }
  }
  return text.replace(/\n{3,}/g, '\n\n').trim()
}
function renderMarkdown(value) {
  const html = marked.parse(normalizeAgentMessage(value), { gfm: true, breaks: true, renderer: markdownRenderer })
  const doc = new DOMParser().parseFromString(`<div>${html}</div>`, 'text/html')
  const root = doc.body.firstElementChild
  root.querySelectorAll('script,style,iframe,object,embed,form,svg,math,link,meta,img').forEach(node => node.remove())
  root.querySelectorAll('*').forEach(node => {
    for (const attr of [...node.attributes]) {
      const name = attr.name.toLowerCase(), attrValue = attr.value.trim()
      if (name.startsWith('on') || name === 'style' || name === 'src' || name === 'srcset' || name === 'action' || name === 'formaction') node.removeAttribute(attr.name)
      if (name === 'href' && !/^(https?:|mailto:|#|\/(?!\/))/i.test(attrValue)) node.removeAttribute(attr.name)
    }
    if (node.tagName === 'A' && node.getAttribute('href')) { node.setAttribute('target', '_blank'); node.setAttribute('rel', 'noopener noreferrer') }
  })
  return root.innerHTML
}
function previewLines(preview) {
  const lines = [], before = preview?.before || {}, after = preview?.after || {}
  const walk = (a, b, prefix = '') => { for (const key of new Set([...Object.keys(a || {}), ...Object.keys(b || {})])) { const next = prefix ? `${prefix}.${key}` : key; if (a?.[key] && b?.[key] && typeof a[key] === 'object' && typeof b[key] === 'object' && !Array.isArray(a[key]) && !Array.isArray(b[key])) walk(a[key], b[key], next); else if (JSON.stringify(a?.[key]) !== JSON.stringify(b?.[key])) lines.push(`${next} → ${formatValue(b?.[key])}`) } }
  walk(before, after)
  if (!lines.length && preview?.changes) lines.push('策略模板或配置已更新 → 请查看右侧差异')
  return lines.slice(0, 12)
}
function formatValue(value) { if (typeof value === 'boolean') return value ? '开启' : '关闭'; if (value === undefined) return '—'; if (typeof value === 'object') return JSON.stringify(value); return String(value) }
function applyScenarioPayload(payload) { const data = payload?.data || {}; profileVersion.value = Number(payload?.resourceVersion || data.version || profileVersion.value); scenarios.value = Array.isArray(data.scenarios) ? data.scenarios : [] }
function applyPolicyPayload(payload) { const data = payload?.data || {}; if (data.policy) policy.value = { ...policy.value, ...data.policy }; policyVersion.value = Number(payload?.resourceVersion || policyVersion.value) }
async function loadAgentProfiles() { profileLoading.value = true; try { const [scenarioPayload, modelPayload, policyPayload] = await Promise.all([api.agentScenarios(), api.models(), api.agentPolicy()]); applyScenarioPayload(scenarioPayload); modelProfile.value = modelPayload?.data || {}; applyPolicyPayload(policyPayload) } catch (e) { ElMessage.error(e.response?.data?.error || 'Agent 场景配置读取失败') } finally { profileLoading.value = false } }
function openScenario(scenario) {
  editingProfileId.value = scenario?.id || ''
  profileForm.value = scenario ? JSON.parse(JSON.stringify(scenario)) : { id: '', name: '', scenario: '', mode: 'observe', enabled: true, harnessRef: '' }
  profileDialog.value = true
}
async function saveScenario() {
  const form = JSON.parse(JSON.stringify(profileForm.value)); if (!form.id || !form.name || !form.harnessRef) return ElMessage.warning('请填写场景名称并关联 Harness')
  profileSaving.value = true
  try { const body = { expectedVersion: profileVersion.value, scenario: form }; applyScenarioPayload(await api.agentUpdateScenario(editingProfileId.value, body)); profileDialog.value = false; ElMessage.success('Agent 场景已保存') } catch (e) { ElMessage.error(e.response?.data?.error || 'Agent 场景保存失败') } finally { profileSaving.value = false }
}
async function toggleScenario(scenario, enabled) { const body = { expectedVersion: profileVersion.value, scenario: { ...JSON.parse(JSON.stringify(scenario)), enabled } }; try { applyScenarioPayload(await api.agentUpdateScenario(scenario.id, body)); ElMessage.success(enabled ? '场景已启用' : '场景已停用') } catch (e) { ElMessage.error(e.response?.data?.error || '场景状态更新失败'); await loadAgentProfiles() } }
async function saveAgentPolicy() { policySaving.value = true; try { applyPolicyPayload(await api.agentUpdatePolicy({ expectedVersion: policyVersion.value, policy: policy.value })); ElMessage.success('Agent 对话入口策略已保存') } catch (e) { ElMessage.error(e.response?.data?.error || '入口策略保存失败'); await loadAgentProfiles() } finally { policySaving.value = false } }
async function scrollBottom() { await nextTick(); if (scrollBox.value) scrollBox.value.scrollTop = scrollBox.value.scrollHeight }
async function reloadContext() { if (!chatId.value) return; const [setting, controls, messagesData, rec, words] = await Promise.allSettled([api.groupSettings(chatId.value), api.groupControls(chatId.value), api.groupMessages(chatId.value), api.agentRecommend(chatId.value), api.wordlists()]); if (setting.status === 'fulfilled') { const value = setting.value || {}; context.value = { ...context.value, ...value, settingsVersion: value.settingsVersion ?? value.version, policy: { ...(context.value.policy || {}), binding: value.binding ?? context.value.policy?.binding, effective: value.effective ?? context.value.policy?.effective, templates: value.templates ?? context.value.policy?.templates } } }; if (controls.status === 'fulfilled') context.value.controls = controls.value; if (messagesData.status === 'fulfilled') context.value.messages = messagesData.value; if (words.status === 'fulfilled') context.value.wordlists = { keyword_patterns: words.value.keyword_patterns?.length || 0 }; if (rec.status === 'fulfilled') recommendations.value = rec.value.items || [] }
async function loadRecommendations() { if (!chatId.value) return; recommending.value = true; try { recommendations.value = (await api.agentRecommend(chatId.value)).items || [] } catch (e) { ElMessage.error(e.response?.data?.error || '建议读取失败') } finally { recommending.value = false } }
async function ask(prompt = input.value) {
  const text = String(prompt || '').trim(); if (!text || sending.value || !chatId.value) return
  input.value = ''; messages.value.push({ role: 'user', content: text }); const loading = { role: 'assistant', content: '正在读取当前群组上下文…', loading: true }; messages.value.push(loading); sending.value = true; await scrollBottom()
  try { const history = messages.value.filter(x => !x.loading).slice(-8).map(x => ({ role: x.role, content: x.content })); const result = await api.agentChat({ chatId: chatId.value, message: text, scenarioId: 'console', history }); Object.assign(loading, { content: result.message, loading: false, plan: result.plan || null, suggestions: result.suggestedQuestions || [], modelInfo: result.serviceId ? `${result.serviceId} · ${result.model}` : result.model, aiUsed: result.aiUsed }); if (result.context) context.value = { ...context.value, ...result.context }; await loadRecommendations() } catch (e) { loading.content = e.response?.data?.error || 'Agent 暂时无法完成分析，请稍后重试'; loading.loading = false } finally { sending.value = false; await scrollBottom() }
}
async function approvePlan(item) {
  if (!item.plan) return; if (item.plan.risk === 'high') await ElMessageBox.confirm('该操作可能影响识别准确性或全局能力，请确认你已阅读变更差异并承担发布影响。', '确认高风险变更', { type: 'warning', confirmButtonText: '确认应用', cancelButtonText: '取消' }).catch(() => { throw new Error('cancel') })
  item.approving = true; try { await api.agentApprove(item.plan.id, item.plan.risk === 'high'); item.plan.status = 'applied'; item.content += ' 已完成发布，机器人将按对应热加载或重启策略生效。'; ElMessage.success('Agent 变更已发布'); await reloadContext() } catch (e) { if (e.message !== 'cancel') ElMessage.error(e.response?.data?.error || '发布失败，请刷新后重试') } finally { item.approving = false }
}
async function rejectPlan(item) { if (item.plan) { await api.agentReject(item.plan.id); item.plan.status = 'rejected'; item.content += ' 已取消发布。' } }
onMounted(async () => { await loadAgentProfiles(); try { const cfg = await api.config().catch(() => api.overview()); const list = Array.isArray(cfg.managed_groups) ? cfg.managed_groups : (Array.isArray(cfg.groups) ? cfg.groups : []); groups.value = list; if (groups.value.length) { chatId.value = Number(groups.value[0].id); await reloadContext() } else ElMessage.warning('暂未读取到托管群组，请先完成接入配置') } catch { ElMessage.warning('暂未读取到托管群组，请先完成接入配置') } })
</script>

<style scoped>
.agent-page{display:grid;gap:16px}.agent-toolbar{padding:17px 20px;display:flex;align-items:center;justify-content:space-between}.agent-intro{display:flex;align-items:center;gap:12px}.agent-orb{width:40px;height:40px;border-radius:12px;display:grid;place-items:center;color:#fff;background:linear-gradient(135deg,#3978f6,#7c5cff);box-shadow:0 7px 18px rgba(57,120,246,.25)}.agent-intro h2{font-size:calc(17px * var(--ui-font-scale, 1));margin:4px 0}.agent-intro p{font-size:calc(11px * var(--ui-font-scale, 1));color:var(--text-3)}.overline{display:block;font-size:calc(9px * var(--ui-font-scale, 1));letter-spacing:1.3px;color:var(--accent);font-weight:700}.agent-selectors{display:flex;align-items:center;gap:12px}.group-picker{display:flex;align-items:center;gap:9px;color:var(--text-3);font-size:calc(11px * var(--ui-font-scale, 1))}.group-picker .el-select{width:190px}.model-refresh{color:var(--text-2)}.agent-layout{display:grid;grid-template-columns:minmax(0,1fr) 310px;gap:16px;align-items:start}.chat-panel{min-height:610px;display:flex;flex-direction:column;overflow:hidden}.panel-head{min-height:58px;padding:13px 17px;border-bottom:1px solid var(--border);display:flex;justify-content:space-between;align-items:center}.panel-head b,.panel-head small{display:block}.panel-head b{font-size:calc(13px * var(--ui-font-scale, 1))}.panel-head small{font-size:calc(10px * var(--ui-font-scale, 1));color:var(--text-3);margin-top:3px}.chat-scroll{flex:1;min-height:390px;max-height:calc(100vh - 420px);overflow:auto;padding:20px 18px}.message-row{display:flex;gap:9px;margin:0 0 18px}.message-row.user{justify-content:flex-end}.avatar{flex:0 0 27px;width:27px;height:27px;border-radius:9px;display:grid;place-items:center;color:var(--accent);background:var(--accent-soft)}.message-content{max-width:min(84%,720px)}.message-row.user .message-content{display:flex;justify-content:flex-end}.message-bubble{padding:10px 13px;border-radius:4px 12px 12px 12px;background:var(--surface-2);border:1px solid var(--border);font-size:calc(12px * var(--ui-font-scale, 1));line-height:1.65;white-space:pre-wrap;color:var(--text-2)}.message-row.user .message-bubble{background:var(--accent);border-color:var(--accent);color:#fff;border-radius:12px 4px 4px 12px}.assistant-markdown{white-space:normal}.assistant-markdown :deep(p){margin:0 0 8px}.assistant-markdown :deep(p:last-child){margin-bottom:0}.assistant-markdown :deep(h1),.assistant-markdown :deep(h2),.assistant-markdown :deep(h3){font-size:calc(14px * var(--ui-font-scale, 1));margin:5px 0 8px;color:var(--text)}.assistant-markdown :deep(ul),.assistant-markdown :deep(ol){margin:6px 0 8px;padding-left:20px}.assistant-markdown :deep(li){margin:3px 0}.assistant-markdown :deep(blockquote){margin:7px 0;padding:6px 10px;border-left:3px solid var(--accent);background:var(--accent-soft);color:var(--text-2)}.assistant-markdown :deep(pre){margin:8px 0;padding:10px 12px;overflow:auto;border-radius:7px;background:#101a2d;color:#e5edf9}.assistant-markdown :deep(pre code){padding:0;background:none;color:inherit}.assistant-markdown :deep(code){padding:1px 5px;border-radius:4px;background:color-mix(in srgb,var(--accent) 10%,transparent);font-size:calc(11px * var(--ui-font-scale, 1));font-family:ui-monospace,SFMono-Regular,monospace;color:var(--accent-2)}.assistant-markdown :deep(table){width:100%;margin:8px 0;border-collapse:collapse;font-size:calc(11px * var(--ui-font-scale, 1))}.assistant-markdown :deep(th),.assistant-markdown :deep(td){padding:5px 7px;border:1px solid var(--border);text-align:left}.assistant-markdown :deep(th){background:var(--surface-2)}.assistant-markdown :deep(a){color:var(--accent);text-decoration:none}.assistant-markdown :deep(a:hover){text-decoration:underline}.typing{margin-left:5px;letter-spacing:2px}.model-meta{display:block;margin:5px 0 0 4px;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1))}.plan-card{margin-top:9px;border:1px solid var(--border-strong);border-left:3px solid var(--accent);border-radius:9px;background:var(--surface);overflow:hidden}.plan-card.high{border-left-color:var(--red)}.plan-card.medium{border-left-color:var(--amber)}.plan-head{padding:12px 13px;display:flex;align-items:center;justify-content:space-between;background:var(--surface-2)}.plan-head b,.plan-head small{display:block}.plan-head b{font-size:calc(12px * var(--ui-font-scale, 1))}.plan-head small{font-size:calc(10px * var(--ui-font-scale, 1));color:var(--text-3);margin-top:3px}.plan-action{padding:11px 13px;border-top:1px solid var(--border)}.action-title{display:flex;align-items:center;gap:6px;font-size:calc(11px * var(--ui-font-scale, 1))}.action-title span:last-child{color:var(--text-3);margin-left:2px}.action-dot{width:6px;height:6px;border-radius:50%;background:var(--accent)}.change-list{margin:7px 0 0 12px;display:grid;gap:4px}.change-line{display:flex;justify-content:space-between;gap:12px;padding:4px 7px;border-radius:5px;background:var(--surface-2);font-size:calc(10px * var(--ui-font-scale, 1));font-family:ui-monospace,monospace;color:var(--text-3)}.change-line b{font-weight:600;color:var(--text-2);text-align:right}.plan-foot{padding:9px 13px;border-top:1px solid var(--border);display:flex;align-items:center;justify-content:space-between;gap:8px}.plan-foot small{font-size:calc(9px * var(--ui-font-scale, 1));color:var(--text-3);display:flex;align-items:center;gap:4px}.suggestions{display:flex;flex-wrap:wrap;gap:6px;margin-top:8px}.quick-row{padding:10px 17px 0;display:flex;align-items:center;gap:7px;flex-wrap:wrap;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1))}.quick-row .el-button{font-size:calc(10px * var(--ui-font-scale, 1))}.composer{padding:11px 17px 17px;display:flex;gap:9px;align-items:flex-end}.composer .el-input{flex:1}.composer .el-button{height:52px}.context-column{display:grid;gap:14px}.context-card,.recommendation-card{overflow:hidden}.card-head{min-height:55px;padding:12px 14px;border-bottom:1px solid var(--border);display:flex;align-items:center;justify-content:space-between}.card-head b{font-size:calc(12px * var(--ui-font-scale, 1));display:block;margin-top:4px}.context-body{padding:8px 14px 12px}.context-row{display:flex;justify-content:space-between;align-items:center;padding:9px 0;border-bottom:1px solid var(--border);font-size:calc(11px * var(--ui-font-scale, 1));color:var(--text-3)}.context-row:last-child{border-bottom:0}.context-row b{color:var(--text-2);font-weight:600}.recommend-list{padding:5px 14px 12px}.recommend-item{padding:11px 0;border-bottom:1px solid var(--border)}.recommend-item:last-child{border-bottom:0}.recommend-title{display:flex;align-items:center;gap:6px;font-size:calc(11px * var(--ui-font-scale, 1))}.recommend-item p{font-size:calc(10px * var(--ui-font-scale, 1));line-height:1.6;color:var(--text-3);margin:6px 0}.recommend-item .el-button{padding:0;font-size:calc(10px * var(--ui-font-scale, 1))}.guardrail-note{display:flex;gap:9px;padding:12px 14px;border-radius:9px;color:var(--accent);background:var(--accent-soft);font-size:calc(11px * var(--ui-font-scale, 1))}.guardrail-note> .el-icon{font-size:calc(16px * var(--ui-font-scale, 1));margin-top:1px}.guardrail-note b{font-size:calc(11px * var(--ui-font-scale, 1))}.guardrail-note p{font-size:calc(10px * var(--ui-font-scale, 1));line-height:1.6;color:var(--text-2);margin-top:4px}@media(max-width:1000px){.agent-layout{grid-template-columns:1fr}.context-column{grid-template-columns:1fr 1fr}}@media(max-width:800px){.agent-selectors{align-items:stretch;flex-direction:column;width:100%}.agent-toolbar{align-items:flex-start;gap:14px;flex-direction:column}.group-picker{width:100%}.group-picker .el-select{flex:1}.context-column{grid-template-columns:1fr}.chat-scroll{max-height:none;min-height:420px}.composer{align-items:stretch;flex-direction:column}.composer .el-button{height:38px}.plan-foot{align-items:flex-start;flex-direction:column}}
</style>
<style scoped>
@media (max-width: 800px) {
  .chat-scroll {
    overflow-x: hidden;
    overflow-y: auto;
  }

  .message-content,
  .message-bubble,
  .change-line,
  .plan-card,
  .context-row,
  .recommend-item,
  .guardrail-note {
    min-width: 0;
    max-width: 100%;
    overflow-wrap: anywhere;
    word-break: break-word;
  }

  .change-line {
    display: grid;
    grid-template-columns: 1fr;
    gap: 4px;
  }

  .context-row,
  .plan-head,
  .plan-foot,
  .guardrail-note {
    flex-wrap: wrap;
  }
}
</style>
<style scoped>
.advanced-collapse{margin-top:8px;border-top:1px solid var(--border);border-bottom:0}.advanced-collapse :deep(.el-collapse-item__header){font-size:calc(11px * var(--ui-font-scale, 1));color:var(--text-2);height:42px}.advanced-collapse :deep(.el-collapse-item__wrap){border-bottom:0}.advanced-collapse :deep(.el-collapse-item__content){padding-bottom:2px}.collapse-note{margin:0 0 13px;padding:8px 10px;border-radius:6px;background:var(--surface-2);font-size:calc(10px * var(--ui-font-scale, 1));line-height:1.6;color:var(--text-3)}
</style>
<style scoped>
.service-panel{overflow:hidden}.service-head{min-height:62px}.service-head small{max-width:620px}.service-actions{display:flex;align-items:center;gap:5px}.service-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(280px,1fr));gap:10px;padding:14px 17px}.service-card{border:1px solid var(--border);border-radius:9px;padding:12px;background:var(--surface-2)}.service-card-head,.service-card-foot,.service-meta{display:flex;align-items:center;justify-content:space-between;gap:8px}.service-card-head b,.service-card-head small{display:block}.service-card-head b{font-size:calc(12px * var(--ui-font-scale, 1))}.service-card-head small{font-size:calc(10px * var(--ui-font-scale, 1));color:var(--text-3);margin-top:4px}.service-meta{justify-content:flex-start;flex-wrap:wrap;margin:11px 0;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1))}.service-meta span{padding:3px 6px;border-radius:4px;background:var(--surface)}.service-meta span:first-child{max-width:100%;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}.service-card-foot{padding-top:8px;border-top:1px solid var(--border)}.service-card-foot>div{display:flex;align-items:center}.agent-policy-bar{display:flex;align-items:center;justify-content:space-between;gap:15px;padding:13px 17px;border-top:1px solid var(--border);background:var(--surface-2)}.policy-title b,.policy-title small{display:block}.policy-title b{font-size:calc(12px * var(--ui-font-scale, 1))}.policy-title small{font-size:calc(10px * var(--ui-font-scale, 1));color:var(--text-3);margin-top:4px}.policy-switches{display:flex;align-items:center;gap:15px;flex-wrap:wrap}.policy-switches label,.form-switches label{display:flex;align-items:center;gap:6px;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1))}.service-form .el-form-item{margin-bottom:13px}.form-two,.form-three{display:grid;grid-template-columns:1fr 1fr;gap:12px}.form-three{grid-template-columns:repeat(3,1fr)}.form-switches{display:flex;gap:22px;margin:2px 0 14px}.service-form :deep(.el-input-number){width:100%}@media(max-width:800px){.agent-policy-bar{align-items:flex-start;flex-direction:column}.policy-switches{gap:10px}.form-two,.form-three{grid-template-columns:1fr}.service-head{align-items:flex-start;flex-direction:column}.service-actions{width:100%;justify-content:flex-end}}
</style>
