<template>
  <div class="model-page">
    <section class="model-hero card module-hero">
      <div class="hero-copy module-hero-main"><div class="model-orb module-icon"><FluentIcon name="model" :size="24" /></div><div><span class="module-kicker">UNIFIED MODEL CENTER</span><h2>统一模型配置</h2><p>渠道、模型目录和凭据由机器人统一持有；Agent 只引用模型，不接触 Token。</p></div></div>
      <div class="hero-stats"><div><b>{{ channels.length }}</b><small>渠道</small></div><div><b>{{ catalog.length }}</b><small>已发现模型</small></div><div><b>{{ enabledChannels.length }}</b><small>运行中</small></div><el-button size="small" :loading="loading" @click="loadModels"><el-icon><Refresh /></el-icon>刷新目录</el-button></div>
    </section>

    <section class="channel-panel card">
      <div class="panel-head"><div class="section-heading"><span class="section-icon"><el-icon><Connection /></el-icon></span><div><span class="panel-kicker">MODEL CHANNELS</span><b>模型渠道</b><small>支持多个 OpenAI Compatible 网关。Token 只写入服务端独立凭据文件，页面不会读取或保存。</small></div></div><div class="panel-actions"><el-button size="small" :loading="loading" @click="loadModels"><el-icon><Refresh /></el-icon>刷新</el-button><el-button size="small" type="primary" @click="openChannel()"><el-icon><Plus /></el-icon>添加渠道</el-button></div></div>
      <div class="channel-grid">
        <article v-for="channel in channels" :key="channel.id" class="channel-card" :class="{ disabled: !channel.enabled }">
          <div class="channel-title"><div><b>{{ channel.name }}</b><small>{{ channel.provider }} · {{ channel.id }}</small></div><div class="channel-tags"><el-tag v-if="channel.default" size="small" type="primary">默认</el-tag><el-tag size="small" :type="channel.enabled ? 'success' : 'info'">{{ channel.enabled ? '启用' : '停用' }}</el-tag></div></div>
          <div class="channel-url">{{ channel.baseUrl }}</div>
          <div class="channel-meta"><span><i :class="{ ok: channel.apiKeyConfigured }"></i>{{ channel.apiKeyConfigured ? 'Token 已配置' : '未配置 Token' }}</span><span>{{ channel.modelCount || 0 }} 个模型</span><span>默认：{{ channel.defaultModel || '未选择' }}</span></div>
          <div class="channel-foot"><small>{{ channel.discoveryAt ? `目录更新 ${formatTime(channel.discoveryAt)}` : '尚未获取模型目录' }}</small><div><el-button size="small" text :loading="discovering === channel.id" @click="discover(channel)"><el-icon><Refresh /></el-icon>获取模型</el-button><el-button size="small" text :loading="testing === channel.id" @click="testChannel(channel)">测试</el-button><el-button size="small" text type="primary" @click="openChannel(channel)">编辑</el-button><el-button size="small" text type="danger" @click="removeChannel(channel)">删除</el-button></div></div>
        </article>
        <el-empty v-if="!channels.length && !loading" description="尚未配置模型渠道" :image-size="56" />
      </div>
    </section>

    <section class="harness-panel card">
      <div class="panel-head"><div class="section-heading"><span class="section-icon"><el-icon><Tools /></el-icon></span><div><span class="panel-kicker">GLOBAL HARNESSES</span><b>Harness 模板</b><small>Harness 位于模型中心，统一管理模型路由、提示词、输出协议和运行参数；Agent 场景只引用 Harness，不保存这些细节。</small></div></div><div class="panel-actions"><el-button size="small" type="primary" @click="openHarness()"><el-icon><Plus /></el-icon>新增 Harness</el-button></div></div>
      <div class="harness-grid">
        <article v-for="harness in harnesses" :key="harness.id" class="harness-card">
          <div class="channel-title"><div><b>{{ harness.name }}</b><small>{{ harness.id }}</small></div><el-tag size="small" type="primary">{{ routeName(harness.routeId) }}</el-tag></div>
          <div class="harness-meta"><span>上下文：{{ harness.contextScope || '未限制' }}</span><span>输出：{{ harness.maxTokens }} token</span><span>{{ harness.requireConfirmation ? '写入需确认' : '自动运行' }}</span></div>
          <p class="harness-summary">{{ harness.systemPrompt || '使用调用方默认提示词。' }}</p>
          <div class="channel-foot"><small>{{ builtinHarness(harness.id) ? '内置场景使用' : '可由全局 Agent 场景引用' }}</small><div><el-button size="small" text type="primary" @click="openHarness(harness)">编辑</el-button><el-button v-if="!builtinHarness(harness.id)" size="small" text type="danger" @click="removeHarness(harness)">删除</el-button></div></div>
        </article>
        <el-empty v-if="!harnesses.length && !loading" description="尚未配置 Harness" :image-size="50" />
      </div>
    </section>

    <section class="catalog-panel card">
      <div class="panel-head catalog-head"><div class="section-heading"><span class="section-icon"><el-icon><List /></el-icon></span><div><span class="panel-kicker">DISCOVERED CATALOG</span><b>自动获取的模型</b><small>目录由服务端定时刷新，也可以按渠道手动刷新；模型 ID 不包含任何凭据。</small></div></div><el-tag size="small" effect="plain">每 15 分钟自动刷新</el-tag></div>
      <div class="desktop-table-shell">
        <el-table :data="catalog" size="small" stripe>
          <el-table-column prop="id" label="模型" min-width="230"><template #default="scope"><b class="model-id">{{ scope.row.id }}</b><small class="model-owner">{{ scope.row.ownedBy || '未声明提供方' }}</small></template></el-table-column>
          <el-table-column label="渠道" min-width="150"><template #default="scope">{{ channelName(scope.row.channelId) }}</template></el-table-column>
          <el-table-column label="能力" min-width="180"><template #default="scope"><span v-if="scope.row.capabilities?.length">{{ scope.row.capabilities.join(' · ') }}</span><span v-else class="muted">未声明</span></template></el-table-column>
          <el-table-column label="上下文" width="110"><template #default="scope">{{ scope.row.contextWindow ? `${scope.row.contextWindow.toLocaleString()} tokens` : '—' }}</template></el-table-column>
          <el-table-column label="最近发现" width="170"><template #default="scope">{{ formatTime(scope.row.lastSeenAt) }}</template></el-table-column>
        </el-table>
      </div>
      <div v-if="catalog.length" class="mobile-cards model-catalog-mobile-list">
        <article v-for="item in catalog" :key="`${item.channelId}-${item.id}`" class="mobile-data-card model-catalog-mobile-card">
          <div class="mobile-card-head"><div><b class="model-id">{{ item.id }}</b><small class="model-owner">{{ item.ownedBy || '未声明提供方' }}</small></div><el-tag size="small" effect="plain">{{ channelName(item.channelId) }}</el-tag></div>
          <div class="mobile-field mobile-field-column"><span>能力</span><small class="mobile-wrap-text">{{ item.capabilities?.length ? item.capabilities.join(' · ') : '未声明' }}</small></div>
          <div class="mobile-field"><span>上下文</span><small>{{ item.contextWindow ? `${item.contextWindow.toLocaleString()} tokens` : '—' }}</small></div>
          <div class="mobile-field"><span>最近发现</span><small>{{ formatTime(item.lastSeenAt) }}</small></div>
        </article>
      </div>
      <el-empty v-if="!catalog.length" description="请先添加渠道并获取模型目录" :image-size="48" />
    </section>

    <section class="security-note card"><el-icon><Lock /></el-icon><div><b>凭据安全边界</b><p>浏览器只提交新 Token，不接收旧 Token；Control API 只返回配置状态。模型发现、连接测试和实际调用均在机器人进程内完成，审计和备份不记录凭据。</p></div></section>

    <el-dialog v-model="dialog" :title="editingId ? '编辑模型渠道' : '添加模型渠道'" width="560px" destroy-on-close>
      <el-form label-position="top" size="small" class="channel-form">
        <div class="form-two"><el-form-item label="渠道 ID"><el-input v-model="form.id" :disabled="!!editingId" placeholder="例如 gateway-main" /></el-form-item><el-form-item label="显示名称"><el-input v-model="form.name" placeholder="例如 内部模型网关" /></el-form-item></div>
        <div class="form-two"><el-form-item label="协议"><el-select v-model="form.provider" style="width:100%"><el-option label="OpenAI Compatible" value="openai-compatible" /></el-select></el-form-item><el-form-item label="默认模型"><el-select v-model="form.defaultModel" filterable clearable style="width:100%" placeholder="先获取目录或手动输入"><el-option v-for="item in channelCatalog" :key="item.id" :label="item.id" :value="item.id" /></el-select></el-form-item></div>
        <el-form-item label="Base URL"><el-input v-model="form.baseUrl" placeholder="https://gateway.example/v1" /></el-form-item>
        <el-form-item label="API Token"><el-input v-model="form.apiKey" type="password" show-password autocomplete="new-password" :placeholder="form.apiKeyConfigured ? '已配置；留空表示不修改' : '只在此处输入，不会回显'" /></el-form-item>
        <el-checkbox v-if="form.apiKeyConfigured" v-model="form.clearSecret">清除当前 Token</el-checkbox>
        <el-collapse v-model="advancedChannelSections" class="advanced-collapse">
          <el-collapse-item name="runtime">
            <template #title>高级：运行参数</template>
            <p class="collapse-note">默认值适合大多数 OpenAI Compatible 网关。只有遇到超时、输出长度或随机性问题时再调整。</p>
            <div class="form-three"><el-form-item label="超时（秒）"><el-input-number v-model="form.timeoutSeconds" :min="5" :max="120" controls-position="right" /></el-form-item><el-form-item label="最大输出"><el-input-number v-model="form.maxTokens" :min="32" :max="4096" controls-position="right" /></el-form-item><el-form-item label="温度"><el-input-number v-model="form.temperature" :min="0" :max="2" :step="0.1" :precision="1" controls-position="right" /></el-form-item></div>
          </el-collapse-item>
        </el-collapse>
        <div class="form-switches"><label><span>启用渠道</span><el-switch v-model="form.enabled" /></label><label><span>设为默认</span><el-switch v-model="form.default" /></label></div>
      </el-form>
      <template #footer><el-button @click="dialog=false">取消</el-button><el-button type="primary" :loading="saving" @click="saveChannel">保存渠道</el-button></template>
    </el-dialog>

    <el-dialog v-model="harnessDialog" :title="harnessEditingId ? '编辑 Harness' : '新增 Harness'" width="620px" destroy-on-close>
      <el-form label-position="top" size="small" class="channel-form">
        <div class="form-two"><el-form-item label="Harness ID"><el-input v-model="harnessForm.id" :disabled="!!harnessEditingId" placeholder="例如 agent-review" /></el-form-item><el-form-item label="显示名称"><el-input v-model="harnessForm.name" placeholder="例如 运营复核助手" /></el-form-item></div>
        <el-form-item label="模型路由"><el-select v-model="harnessForm.routeId" filterable style="width:100%" placeholder="选择模型中心路由"><el-option v-for="route in enabledRoutes" :key="route.id" :label="`${route.name} · ${route.id}`" :value="route.id" /></el-select></el-form-item>
        <div class="form-three"><el-form-item label="上下文范围"><el-input v-model="harnessForm.contextScope" placeholder="private-chat / current-group" /></el-form-item><el-form-item label="最大轮数"><el-input-number v-model="harnessForm.maxTurns" :min="1" :max="20" controls-position="right" /></el-form-item><el-form-item label="最大输出"><el-input-number v-model="harnessForm.maxTokens" :min="32" :max="4096" controls-position="right" /></el-form-item></div>
        <div class="form-switches"><label><span>写入前需要确认</span><el-switch v-model="harnessForm.requireConfirmation" /></label></div>
        <el-collapse v-model="harnessSections" class="advanced-collapse"><el-collapse-item name="advanced"><template #title>高级：提示词与输出协议</template><p class="collapse-note">只配置行为边界，不要填写 Token、密码或内部敏感路径。复杂字段默认折叠。</p><div class="form-two"><el-form-item label="温度"><el-input-number v-model="harnessForm.temperature" :min="0" :max="2" :step="0.1" :precision="1" controls-position="right" /></el-form-item><el-form-item label="工具白名单（逗号分隔）"><el-input v-model="harnessToolsText" placeholder="例如 group.read,config.diff" /></el-form-item></div><el-form-item label="系统提示词"><el-input v-model="harnessForm.systemPrompt" type="textarea" :rows="4" maxlength="12000" show-word-limit /></el-form-item><el-form-item label="输出格式约束"><el-input v-model="harnessForm.outputSchema" type="textarea" :rows="4" maxlength="12000" show-word-limit /></el-form-item></el-collapse-item></el-collapse>
      </el-form>
      <template #footer><el-button @click="harnessDialog=false">取消</el-button><el-button type="primary" :loading="harnessSaving" @click="saveHarness">保存 Harness</el-button></template>
    </el-dialog>
  </div>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { api } from '../api'
import FluentIcon from '../components/FluentIcon.vue'

const loading = ref(false), saving = ref(false), dialog = ref(false), editingId = ref(''), discovering = ref(''), testing = ref(''), advancedChannelSections = ref([])
const harnessDialog = ref(false), harnessSaving = ref(false), harnessEditingId = ref(''), harnessSections = ref([]), harnessToolsText = ref('')
const version = ref(1), channels = ref([]), catalog = ref([]), routes = ref([]), harnesses = ref([])
const form = ref({ id: '', name: '', provider: 'openai-compatible', baseUrl: '', defaultModel: '', apiKey: '', apiKeyConfigured: false, clearSecret: false, enabled: true, default: false, timeoutSeconds: 45, maxTokens: 800, temperature: .2 })
const harnessForm = ref({ id: '', name: '', routeId: '', systemPrompt: '', outputSchema: '', tools: [], contextScope: '', maxTurns: 8, maxTokens: 700, temperature: .2, requireConfirmation: false })
const enabledChannels = computed(() => channels.value.filter(x => x.enabled))
const channelCatalog = computed(() => catalog.value.filter(x => x.channelId === form.value.id))
const enabledRoutes = computed(() => routes.value.filter(route => route.enabled))
function apply(payload) { const data = payload?.data || {}; version.value = Number(payload?.resourceVersion || data.version || version.value); channels.value = Array.isArray(data.channels) ? data.channels : []; catalog.value = Array.isArray(data.models) ? data.models : []; routes.value = Array.isArray(data.routes) ? data.routes : []; harnesses.value = Array.isArray(data.harnesses) ? data.harnesses : [] }
async function loadModels() { loading.value = true; try { apply(await api.models()) } catch (e) { ElMessage.error(e.response?.data?.error || '模型中心读取失败') } finally { loading.value = false } }
function openChannel(channel = null) { editingId.value = channel?.id || ''; advancedChannelSections.value = []; form.value = channel ? { ...channel, apiKey: '', clearSecret: false } : { id: '', name: '', provider: 'openai-compatible', defaultModel: '', baseUrl: '', apiKey: '', apiKeyConfigured: false, clearSecret: false, enabled: true, default: !channels.value.some(x => x.enabled), timeoutSeconds: 45, maxTokens: 800, temperature: .2 }; dialog.value = true }
async function saveChannel() {
  const value = { ...form.value }; if (!value.id || !value.name || !value.baseUrl) return ElMessage.warning('请填写渠道 ID、名称和 Base URL'); saving.value = true
  try {
    const body = { expectedVersion: version.value, channel: { id: value.id, name: value.name, provider: value.provider, baseUrl: value.baseUrl, defaultModel: value.defaultModel, enabled: value.enabled, default: value.default, timeoutSeconds: value.timeoutSeconds, maxTokens: value.maxTokens, temperature: value.temperature, apiKey: '' } }
    let payload = editingId.value ? await api.updateModelChannel(editingId.value, body) : await api.createModelChannel(body); apply(payload)
    if (value.apiKey || value.clearSecret) { payload = await api.updateModelSecret(value.id, { expectedVersion: version.value, apiKey: value.clearSecret ? '' : value.apiKey }); apply(payload) }
    dialog.value = false; ElMessage.success('模型渠道已保存'); if (!value.defaultModel) await discover(channels.value.find(x => x.id === value.id))
  } catch (e) { ElMessage.error(e.response?.data?.error || '模型渠道保存失败') } finally { saving.value = false }
}
async function discover(channel) { if (!channel?.id) return; discovering.value = channel.id; try { apply(await api.discoverModelChannel(channel.id)); ElMessage.success(`${channel.name} 模型目录已更新`) } catch (e) { ElMessage.error(e.response?.data?.error || '模型目录获取失败') } finally { discovering.value = '' } }
async function testChannel(channel) { if (!channel?.id) return; testing.value = channel.id; try { const out = await api.testModelChannel(channel.id); ElMessage.success(`连接成功：发现 ${out.data?.modelCount || 0} 个模型`) } catch (e) { ElMessage.error(e.response?.data?.error || '渠道测试失败') } finally { testing.value = '' } }
async function removeChannel(channel) { try { await ElMessageBox.confirm(`确认删除「${channel.name}」？使用该渠道的 Agent/审核场景将需要重新选择模型。`, '删除模型渠道', { type: 'warning', confirmButtonText: '删除', cancelButtonText: '取消' }); apply(await api.deleteModelChannel(channel.id, { expectedVersion: version.value })); ElMessage.success('模型渠道已删除') } catch (e) { if (e !== 'cancel' && e?.response) ElMessage.error(e.response?.data?.error || '模型渠道删除失败') } }
function routeName(id) { return routes.value.find(route => route.id === id)?.name || id || '未关联路由' }
function builtinHarness(id) { return ['console-config', 'ban-judgement', 'private-chat', 'group-chat'].includes(id) }
function openHarness(harness = null) { harnessEditingId.value = harness?.id || ''; harnessSections.value = []; harnessToolsText.value = (harness?.tools || []).join(', '); harnessForm.value = harness ? JSON.parse(JSON.stringify(harness)) : { id: '', name: '', routeId: enabledRoutes.value[0]?.id || '', systemPrompt: '', outputSchema: '', tools: [], contextScope: 'runtime-context', maxTurns: 8, maxTokens: 700, temperature: .2, requireConfirmation: false }; harnessDialog.value = true }
async function saveHarness() { const value = JSON.parse(JSON.stringify(harnessForm.value)); if (!value.id || !value.name || !value.routeId) return ElMessage.warning('请填写 Harness ID、名称并关联模型路由'); value.tools = harnessToolsText.value.split(',').map(item => item.trim()).filter(Boolean).slice(0, 64); harnessSaving.value = true; try { const body = { expectedVersion: version.value, harness: value }; apply(await (harnessEditingId.value ? api.updateModelHarness(harnessEditingId.value, body) : api.createModelHarness(body))); harnessDialog.value = false; ElMessage.success('Harness 已保存') } catch (e) { ElMessage.error(e.response?.data?.error || 'Harness 保存失败') } finally { harnessSaving.value = false } }
async function removeHarness(harness) { try { await ElMessageBox.confirm(`确认删除「${harness.name}」？未关联场景的自定义 Harness 才建议删除。`, '删除 Harness', { type: 'warning', confirmButtonText: '删除', cancelButtonText: '取消' }); apply(await api.deleteModelHarness(harness.id, { expectedVersion: version.value })); ElMessage.success('Harness 已删除') } catch (e) { if (e !== 'cancel' && e?.response) ElMessage.error(e.response?.data?.error || 'Harness 删除失败') } }
function channelName(id) { return channels.value.find(x => x.id === id)?.name || id }
function formatTime(value) { if (!value) return '—'; const date = new Date(value); return Number.isNaN(date.getTime()) ? '—' : date.toLocaleString('zh-CN', { hour12: false }) }
onMounted(loadModels)
</script>

<style scoped>
.model-page{display:grid;gap:16px}.model-hero{padding:18px 20px;display:flex;align-items:center;justify-content:space-between;gap:20px}.hero-copy{display:flex;align-items:center;gap:12px}.model-orb{width:42px;height:42px;border-radius:12px;display:grid;place-items:center;color:#fff;background:linear-gradient(135deg,#3978f6,#7c5cff);box-shadow:0 7px 18px rgba(57,120,246,.25)}.overline,.panel-kicker{display:block;font-size:calc(9px * var(--ui-font-scale, 1));letter-spacing:1.2px;color:var(--accent);font-weight:700}.hero-copy h2{font-size:calc(17px * var(--ui-font-scale, 1));margin:4px 0}.hero-copy p,.panel-head small{font-size:calc(11px * var(--ui-font-scale, 1));color:var(--text-3)}.hero-stats{display:flex;align-items:center;gap:18px}.hero-stats>div{min-width:58px;text-align:center}.hero-stats b,.hero-stats small{display:block}.hero-stats b{font-size:calc(19px * var(--ui-font-scale, 1));color:var(--text)}.hero-stats small{font-size:calc(10px * var(--ui-font-scale, 1));color:var(--text-3);margin-top:3px}.panel-head{min-height:64px;padding:14px 18px;display:flex;align-items:center;justify-content:space-between;gap:15px;border-bottom:1px solid var(--border)}.panel-head b{display:block;font-size:calc(13px * var(--ui-font-scale, 1));margin:4px 0}.panel-actions{display:flex;gap:6px;flex-shrink:0}.channel-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(310px,1fr));gap:11px;padding:14px 17px}.channel-card{border:1px solid var(--border);border-radius:9px;padding:13px;background:var(--surface-2)}.channel-card.disabled{opacity:.72}.channel-title,.channel-meta,.channel-foot{display:flex;align-items:center;justify-content:space-between;gap:9px}.channel-title b,.channel-title small{display:block}.channel-title b{font-size:calc(13px * var(--ui-font-scale, 1))}.channel-title small{font-size:calc(10px * var(--ui-font-scale, 1));color:var(--text-3);margin-top:4px}.channel-tags{display:flex;gap:4px}.channel-url{margin:12px 0 8px;padding:7px 8px;border-radius:5px;background:var(--surface);font-size:calc(10px * var(--ui-font-scale, 1));font-family:ui-monospace,monospace;color:var(--text-2);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}.channel-meta{justify-content:flex-start;flex-wrap:wrap;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1))}.channel-meta span{padding:3px 6px;border-radius:4px;background:var(--surface)}.channel-meta i{display:inline-block;width:6px;height:6px;border-radius:50%;margin-right:5px;background:var(--amber)}.channel-meta i.ok{background:var(--green)}.channel-foot{padding-top:10px;margin-top:11px;border-top:1px solid var(--border);align-items:flex-end}.channel-foot small{font-size:calc(9px * var(--ui-font-scale, 1));color:var(--text-3)}.channel-foot>div{display:flex;align-items:center;flex-wrap:wrap;justify-content:flex-end}.harness-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(310px,1fr));gap:11px;padding:14px 17px}.harness-card{border:1px solid var(--border);border-radius:9px;padding:13px;background:var(--surface-2);min-width:0}.harness-meta{display:flex;flex-wrap:wrap;gap:6px;margin:11px 0;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1))}.harness-meta span{padding:3px 6px;border-radius:4px;background:var(--surface)}.harness-summary{min-height:34px;margin:0;color:var(--text-2);font-size:calc(10px * var(--ui-font-scale, 1));line-height:1.6;display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden}.catalog-panel{overflow:hidden}.catalog-head{border-bottom:0}.model-id,.model-owner{display:block}.model-id{font-size:calc(12px * var(--ui-font-scale, 1));font-family:ui-monospace,monospace;color:var(--text-2)}.model-owner{font-size:calc(10px * var(--ui-font-scale, 1));color:var(--text-3);margin-top:3px}.muted{color:var(--text-3)}.security-note{display:flex;gap:10px;padding:13px 17px;color:var(--accent);background:var(--accent-soft);border-color:transparent!important}.security-note>.el-icon{font-size:calc(17px * var(--ui-font-scale, 1));margin-top:1px}.security-note b{font-size:calc(11px * var(--ui-font-scale, 1))}.security-note p{font-size:calc(10px * var(--ui-font-scale, 1));line-height:1.65;color:var(--text-2);margin-top:4px}.channel-form .el-form-item{margin-bottom:13px}.form-two,.form-three{display:grid;grid-template-columns:1fr 1fr;gap:12px}.form-three{grid-template-columns:repeat(3,1fr)}.form-switches{display:flex;gap:22px;margin:13px 0 4px}.form-switches label{display:flex;align-items:center;gap:6px;color:var(--text-2);font-size:calc(11px * var(--ui-font-scale, 1))}@media(max-width:900px){.model-hero{align-items:flex-start;flex-direction:column}.hero-stats{width:100%;justify-content:space-between}.catalog-head{align-items:flex-start;flex-direction:column}}@media(max-width:650px){.channel-grid,.harness-grid{grid-template-columns:1fr}.form-two,.form-three{grid-template-columns:1fr}.channel-foot{align-items:flex-start;flex-direction:column}.channel-foot>div{justify-content:flex-start}.hero-stats{gap:6px}.hero-stats>div{min-width:45px}}
</style>
<style scoped>
.advanced-collapse{margin:4px 0 13px;border-top:1px solid var(--border);border-bottom:0}.advanced-collapse :deep(.el-collapse-item__header){font-size:calc(11px * var(--ui-font-scale, 1));color:var(--text-2);height:42px}.advanced-collapse :deep(.el-collapse-item__wrap){border-bottom:0}.advanced-collapse :deep(.el-collapse-item__content){padding-bottom:0}.collapse-note{margin:0 0 13px;padding:8px 10px;border-radius:6px;background:var(--surface-2);font-size:calc(10px * var(--ui-font-scale, 1));line-height:1.6;color:var(--text-3)}
</style>
