<template>
  <div class="models-pane">
    <StateBlock v-if="loading && !channels.length && !loadError" state="loading" title="正在读取模型中心" :rows="4" />
    <StateBlock v-else-if="loadError && !channels.length && !harnesses.length" state="error" :text="loadError" @retry="loadModels" />

    <template v-else>
      <el-alert v-if="loadError" type="error" :closable="false" show-icon :title="loadError" />

      <!-- 第 1 层：模型网关（获取到啥就是啥，直接内联展示可用模型，无冗余目录表、无陈旧缺失告警） -->
      <section class="card">
        <div class="card-head">
          <div class="section-heading">
            <span class="section-icon"><el-icon><Connection /></el-icon></span>
            <div>
              <b>模型网关</b>
              <small>对接 OpenAI Compatible 网关，模型列表以实际拉取结果为准；Token 仅存服务端。</small>
            </div>
          </div>
          <div class="head-actions">
            <span class="count-badge"><b>{{ enabledChannels.length }}</b> 网关 · <b>{{ availableModels.length }}</b> 可用模型</span>
            <span class="action-sep" aria-hidden="true"></span>
            <el-button size="small" text :loading="loading" @click="loadModels"><el-icon><Refresh /></el-icon>刷新</el-button>
            <el-button size="small" type="primary" @click="openChannel()"><el-icon><Plus /></el-icon>添加网关</el-button>
          </div>
        </div>

        <div v-if="channels.length" class="channel-list">
          <article v-for="channel in channels" :key="channel.id" class="channel-card" :class="{ disabled: !channel.enabled }">
            <div class="channel-top">
              <div class="channel-id">
                <b>{{ channel.name }}</b>
                <code>{{ channel.baseUrl }}</code>
                <el-tag v-if="channel.default" size="small" type="primary">默认网关</el-tag>
                <el-tag size="small" :type="channel.enabled ? 'success' : 'info'">{{ channel.enabled ? '启用' : '停用' }}</el-tag>
              </div>
              <div class="channel-actions">
                <el-button size="small" text :loading="discovering === channel.id" @click="discover(channel)"><el-icon><Refresh /></el-icon>获取模型</el-button>
                <el-button size="small" text :loading="testing === channel.id" @click="testChannel(channel)">测试连通</el-button>
                <span class="action-sep" aria-hidden="true"></span>
                <el-button size="small" text type="primary" @click="openChannel(channel)">编辑</el-button>
                <el-button size="small" text type="danger" @click="removeChannel(channel)">删除</el-button>
              </div>
            </div>

            <div class="channel-models">
              <span v-if="!channelModels(channel.id).length" class="muted">暂未获取到可用模型，请点击「获取模型」。</span>
              <span
                v-for="item in channelModels(channel.id)"
                :key="item.id"
                class="model-pill"
                :class="{ 'is-default': channel.defaultModel === item.id }"
                :title="item.ownedBy ? `提供方：${item.ownedBy}` : item.id"
              >
                <code>{{ item.id }}</code>
                <em v-if="channel.defaultModel === item.id">默认</em>
              </span>
            </div>

            <div class="channel-foot">
              <span><i :class="{ ok: channel.apiKeyConfigured }"></i>{{ channel.apiKeyConfigured ? 'Token 已配置' : '未配置 Token' }}</span>
              <span>已获取 {{ channelModels(channel.id).length }} 个模型</span>
              <span v-if="channel.discoveryAt">同步于 {{ formatTime(channel.discoveryAt) }}</span>
              <span
                v-if="channelTestResults[channel.id]"
                class="vi-status-pill channel-test-pill"
                :class="channelTestResults[channel.id].ok ? 'is-success' : 'is-danger'"
              >
                <i aria-hidden="true"></i>{{ channelTestResults[channel.id].text }}
              </span>
            </div>
          </article>
        </div>

        <StateBlock v-else state="empty" title="尚未配置模型网关" text="添加一个 OpenAI Compatible 网关并获取可用模型。">
          <el-button size="small" type="primary" @click="openChannel()"><el-icon><Plus /></el-icon>添加网关</el-button>
        </StateBlock>
      </section>

      <!-- 第 2 层：4 个内置 AI 能力（每个能力直接绑定运行模型 + 提示词参数 + 一键试跑验证） -->
      <section class="card">
        <div class="card-head">
          <div class="section-heading">
            <span class="section-icon"><el-icon><Cpu /></el-icon></span>
            <div>
              <b>内置 AI 能力</b>
              <small>按真实业务链路直接配置运行模型、提示词与生成参数，并支持在线试跑验证。</small>
            </div>
          </div>
          <span class="count-badge"><b>{{ harnesses.length }}</b> 项能力</span>
        </div>

        <div v-if="harnesses.length" class="harness-grid">
          <article v-for="harness in harnesses" :key="harness.id" class="harness-card" :class="{ 'is-moderation': isModerationHarness(harness) }">
            <div class="harness-top">
              <div class="harness-id">
                <b>{{ harness.name }}</b>
                <small>{{ harnessTriggerDesc(harness.id) }}</small>
              </div>
              <span class="vi-status-pill" :class="isModerationHarness(harness) ? 'is-danger' : 'is-brand'">
                <i aria-hidden="true"></i>{{ harnessRoleLabel(harness) }}
              </span>
            </div>

            <!-- 直接绑定运行模型（只列真实可用模型） -->
            <div class="model-bind">
              <div class="bind-head">
                <span>主模型</span>
                <small class="fallback-hint">{{ isModerationHarness(harness) ? '审核高优隔离池' : '对话隔离池' }}</small>
              </div>
              <el-select
                :model-value="harnessModelValue(harness)"
                size="small"
                filterable
                style="width:100%"
                :loading="modelSaving === harness.id"
                :disabled="!modelOptions.length || modelSaving === harness.id"
                placeholder="请先在上方网关获取模型"
                @change="changeHarnessModel(harness, $event)"
              >
                <el-option v-if="!isModerationHarness(harness)" :value="DEFAULT_MODEL_VALUE" :label="`跟随默认网关（${defaultModelLabel}）`" />
                <el-option v-for="opt in modelOptions" :key="opt.value" :label="opt.label" :value="opt.value" />
              </el-select>
            </div>

            <!-- 备选降级链（按顺序依次降级，可清空以禁用降级） -->
            <div class="model-bind">
              <div class="bind-head">
                <span>备选降级链</span>
                <small class="fallback-hint">{{ activeFallbacks(harness).length ? `主模型异常时顺次降级 (${activeFallbacks(harness).length})` : '不降级（单主模型直判）' }}</small>
              </div>
              <el-select
                :model-value="harnessFallbackValues(harness)"
                multiple
                collapse-tags
                collapse-tags-tooltip
                size="small"
                style="width:100%"
                :loading="modelSaving === harness.id"
                :disabled="!modelOptions.length || modelSaving === harness.id"
                placeholder="留空则不降级；可按顺序多选备选模型"
                @change="changeHarnessFallbacks(harness, $event)"
              >
                <el-option
                  v-for="opt in fallbackOptionsFor(harness)"
                  :key="opt.value"
                  :label="opt.label"
                  :value="opt.value"
                />
              </el-select>
            </div>

            <!-- 单能力实时观测条（成功率 / P50 耗时 / 熔断状态） -->
            <div class="harness-telemetry">
              <span v-if="harnessMetric(harness.id).circuitOpen" class="vi-status-pill is-danger"><i aria-hidden="true"></i>主模型熔断中</span>
              <span v-else-if="harnessMetric(harness.id).requests > 0" class="vi-status-pill is-success"><i aria-hidden="true"></i>正常</span>
              <span v-else class="vi-status-pill"><i aria-hidden="true"></i>待调用</span>
              <span>调用 <b>{{ harnessMetric(harness.id).requests }}</b></span>
              <span v-if="harnessMetric(harness.id).requests > 0">成功率 <b>{{ harnessSuccessRate(harness.id) }}</b></span>
              <span v-if="harnessMetric(harness.id).p50Ms > 0">P50 <b>{{ harnessMetric(harness.id).p50Ms }}ms</b></span>
            </div>

            <p class="harness-prompt">{{ harness.systemPrompt || '使用内置默认系统提示词。' }}</p>

            <div class="harness-specs">
              <span>最大输出 {{ harness.maxTokens }}</span>
              <span>温度 {{ harness.temperature }}</span>
              <span>{{ harness.requireConfirmation ? '写入需确认' : '自动运行' }}</span>
            </div>

            <div class="harness-foot">
              <small class="vi-mono">{{ harness.id }}</small>
              <div class="harness-actions">
                <el-button size="small" text @click="openHarnessTest(harness)"><el-icon><VideoPlay /></el-icon>试跑验证</el-button>
                <el-button size="small" text type="primary" @click="openHarness(harness)">提示词与参数</el-button>
                <el-button v-if="!builtinHarness(harness.id)" size="small" text type="danger" @click="removeHarness(harness)">删除</el-button>
              </div>
            </div>
          </article>
        </div>
        <StateBlock v-else state="empty" compact title="尚未配置 AI 能力" />
      </section>
    </template>

    <!-- 网关编辑弹窗 -->
    <el-dialog v-model="dialog" :title="editingId ? '编辑模型网关' : '添加模型网关'" width="min(560px, calc(100vw - 30px))" destroy-on-close>
      <el-form label-position="top" size="small">
        <div class="form-two">
          <el-form-item label="网关 ID"><el-input v-model="form.id" :disabled="!!editingId" placeholder="例如 gateway-main" /></el-form-item>
          <el-form-item label="显示名称"><el-input v-model="form.name" placeholder="例如 内部模型网关" /></el-form-item>
        </div>
        <div class="form-two">
          <el-form-item label="协议">
            <el-select v-model="form.provider" style="width:100%">
              <el-option label="OpenAI Compatible" value="openai-compatible" />
            </el-select>
          </el-form-item>
          <el-form-item label="默认模型">
            <el-select v-model="form.defaultModel" filterable clearable allow-create default-first-option style="width:100%" placeholder="选择已获取的模型">
              <el-option v-for="item in channelModels(form.id)" :key="item.id" :label="item.id" :value="item.id" />
            </el-select>
          </el-form-item>
        </div>
        <el-form-item label="Base URL"><el-input v-model="form.baseUrl" placeholder="https://gateway.example/v1" /></el-form-item>
        <el-form-item label="API Token">
          <el-input v-model="form.apiKey" type="password" show-password autocomplete="new-password" :placeholder="form.apiKeyConfigured ? '已配置；留空不修改' : '仅写入服务端，不回显'" />
        </el-form-item>
        <el-checkbox v-if="form.apiKeyConfigured" v-model="form.clearSecret">清除当前 Token</el-checkbox>
        <el-collapse v-model="advancedChannelSections" style="margin: 10px 0">
          <el-collapse-item name="runtime" title="高级：超时与生成参数">
            <div class="form-three">
              <el-form-item label="超时（秒）"><el-input-number v-model="form.timeoutSeconds" :min="5" :max="120" controls-position="right" style="width:100%" /></el-form-item>
              <el-form-item label="最大输出"><el-input-number v-model="form.maxTokens" :min="32" :max="4096" controls-position="right" style="width:100%" /></el-form-item>
              <el-form-item label="温度"><el-input-number v-model="form.temperature" :min="0" :max="2" :step="0.1" :precision="1" controls-position="right" style="width:100%" /></el-form-item>
            </div>
          </el-collapse-item>
        </el-collapse>
        <div class="form-switches">
          <label><span>启用网关</span><el-switch v-model="form.enabled" /></label>
          <label><span>设为默认</span><el-switch v-model="form.default" /></label>
        </div>
      </el-form>
      <template #footer><el-button @click="dialog = false">取消</el-button><el-button type="primary" :loading="saving" @click="saveChannel">保存网关</el-button></template>
    </el-dialog>

    <!-- 能力提示词与运行参数弹窗（只展示真实生效字段，去掉无用摆设项） -->
    <el-dialog v-model="harnessDialog" :title="`配置能力 · ${harnessForm.name}`" width="min(600px, calc(100vw - 30px))" destroy-on-close>
      <el-form label-position="top" size="small">
        <div class="form-two">
          <el-form-item label="能力标识"><el-input v-model="harnessForm.id" disabled /></el-form-item>
          <el-form-item label="显示名称"><el-input v-model="harnessForm.name" placeholder="例如 内容审核" /></el-form-item>
        </div>
        <div class="form-three">
          <el-form-item label="最大轮数"><el-input-number v-model="harnessForm.maxTurns" :min="1" :max="20" controls-position="right" style="width:100%" /></el-form-item>
          <el-form-item label="最大输出"><el-input-number v-model="harnessForm.maxTokens" :min="32" :max="4096" controls-position="right" style="width:100%" /></el-form-item>
          <el-form-item label="温度"><el-input-number v-model="harnessForm.temperature" :min="0" :max="2" :step="0.1" :precision="1" controls-position="right" style="width:100%" /></el-form-item>
        </div>
        <div v-if="coreProtocolHint(harnessForm.id)" class="protocol-lock-box">
          <div class="protocol-lock-head">
            <b>系统内核协议（代码锁定 · 防解析破坏）</b>
            <span class="vi-status-pill is-brand"><i aria-hidden="true"></i>只读保护</span>
          </div>
          <p>{{ coreProtocolHint(harnessForm.id) }}</p>
        </div>
        <el-form-item label="运营补充指令（System Prompt）">
          <el-input v-model="harnessForm.systemPrompt" type="textarea" :rows="4" maxlength="12000" show-word-limit placeholder="补充业务规则、黑话解释或回复风格；留空则仅使用系统默认指令" />
        </el-form-item>
        <el-form-item v-if="!coreProtocolHint(harnessForm.id)" label="输出格式约束">
          <el-input v-model="harnessForm.outputSchema" type="textarea" :rows="3" maxlength="12000" show-word-limit placeholder="可选：JSON Schema 或回答格式要求" />
        </el-form-item>
        <div class="form-switches">
          <label><span>写入配置前需要管理员确认</span><el-switch v-model="harnessForm.requireConfirmation" /></label>
        </div>
      </el-form>
      <template #footer><el-button @click="harnessDialog = false">取消</el-button><el-button type="primary" :loading="harnessSaving" @click="saveHarness">保存配置</el-button></template>
    </el-dialog>

    <!-- 在线试跑 & A/B 模型对比弹窗 -->
    <el-dialog v-model="testDialog.open" :title="`试跑验证 · ${testDialog.name}`" width="min(720px, calc(100vw - 30px))" destroy-on-close>
      <div class="test-runner">
        <el-form label-position="top" size="small">
          <el-form-item label="测试输入">
            <el-input v-model="testDialog.message" type="textarea" :rows="3" maxlength="2000" placeholder="输入一条测试消息…" />
          </el-form-item>
          <el-form-item label="A/B 对比模型（可选，同题并发盲测）">
            <el-select v-model="testDialog.compareValue" clearable filterable style="width:100%" placeholder="不对比（仅测当前绑定主模型）">
              <el-option v-for="opt in modelOptions" :key="opt.value" :label="opt.label" :value="opt.value" />
            </el-select>
          </el-form-item>
        </el-form>
        <div v-if="testDialog.error" class="test-result is-error">
          <b>调用失败</b>
          <p>{{ testDialog.error }}</p>
        </div>
        <div v-else-if="testDialog.result" class="test-compare-grid" :class="{ 'is-dual': !!testDialog.result.compare }">
          <div class="test-result">
            <div class="test-meta">
              <span class="vi-status-pill is-success"><i aria-hidden="true"></i>当前模型</span>
              <code>{{ testDialog.result.modelId }}</code>
              <span>{{ testDialog.result.latencyMs }}ms</span>
              <span v-if="testDialog.result.fallback" class="vi-status-pill is-warning"><i aria-hidden="true"></i>降级</span>
            </div>
            <pre class="test-output">{{ testDialog.result.output || '（空回复）' }}</pre>
          </div>
          <div v-if="testDialog.result.compare" class="test-result" :class="{ 'is-error': !testDialog.result.compare.ok }">
            <div class="test-meta">
              <span class="vi-status-pill" :class="testDialog.result.compare.ok ? 'is-brand' : 'is-danger'"><i aria-hidden="true"></i>对比模型</span>
              <code>{{ testDialog.result.compare.modelId }}</code>
              <span>{{ testDialog.result.compare.latencyMs }}ms</span>
            </div>
            <pre v-if="testDialog.result.compare.ok" class="test-output">{{ testDialog.result.compare.output || '（空回复）' }}</pre>
            <p v-else>{{ testDialog.result.compare.error }}</p>
          </div>
        </div>
      </div>
      <template #footer>
        <el-button @click="testDialog.open = false">关闭</el-button>
        <el-button type="primary" :loading="testDialog.running" @click="runHarnessTest"><el-icon><VideoPlay /></el-icon>{{ testDialog.compareValue ? '开始 A/B 对比' : '开始试跑' }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Connection, Cpu, Plus, Refresh, VideoPlay } from '@element-plus/icons-vue'
import { api } from '../../api'
import StateBlock from '../../components/StateBlock.vue'
import { useRequestGuard } from '../../composables/useRequestGuard'

const DEFAULT_MODEL_VALUE = '__model-center-default__'
const loading = ref(false), saving = ref(false), dialog = ref(false), editingId = ref(''), discovering = ref(''), testing = ref(''), modelSaving = ref('')
const channelTestResults = ref({})
const advancedChannelSections = ref([]), loadError = ref('')
const harnessDialog = ref(false), harnessSaving = ref(false), harnessEditingId = ref(''), harnessToolsText = ref('')
const testDialog = ref({ open: false, id: '', name: '', message: '', compareValue: '', running: false, result: null, error: '' })
const version = ref(1), channels = ref([]), catalog = ref([]), routes = ref([]), harnesses = ref([]), runtime = ref({})
const modelRequest = useRequestGuard()

const form = ref({ id: '', name: '', provider: 'openai-compatible', baseUrl: '', defaultModel: '', apiKey: '', apiKeyConfigured: false, clearSecret: false, enabled: true, default: false, timeoutSeconds: 45, maxTokens: 800, temperature: 0.2 })
const harnessForm = ref({ id: '', name: '', routeId: '', systemPrompt: '', outputSchema: '', tools: [], contextScope: '', maxTurns: 8, maxTokens: 700, temperature: 0.2, requireConfirmation: false })

const enabledChannels = computed(() => channels.value.filter(x => x.enabled))
// 获取到啥就是啥：仅展示上游真实返回的可用模型
const availableModels = computed(() => catalog.value.filter(item => item.available !== false))
const defaultChannel = computed(() => channels.value.find(c => c.default) || enabledChannels.value[0] || null)
const defaultModelLabel = computed(() => defaultChannel.value?.defaultModel || '默认模型')

const modelOptions = computed(() => {
  const enabledMap = new Map(enabledChannels.value.map(c => [c.id, c]))
  const out = [], seen = new Set()
  for (const item of availableModels.value) {
    const ch = enabledMap.get(item.channelId)
    if (!ch || !item.id) continue
    const key = `${ch.id}\u0000${item.id}`
    if (seen.has(key)) continue
    seen.add(key)
    out.push({
      value: JSON.stringify({ channelId: ch.id, modelId: item.id }),
      label: enabledChannels.value.length > 1 ? `${ch.name} · ${item.id}` : item.id,
    })
  }
  return out
})

function channelModels(channelId) {
  return availableModels.value.filter(item => item.channelId === channelId)
}

function isModerationHarness(h) {
  return h?.id === 'ban-judgement' || h?.routeId === 'moderation'
}
function builtinHarness(id) {
  return ['console-config', 'ban-judgement', 'private-chat', 'group-chat'].includes(id)
}
function harnessRoleLabel(h) {
  if (h.id === 'ban-judgement') return '内容审核'
  if (h.id === 'console-config') return '控制台助手'
  if (h.id === 'group-chat') return '群聊对话'
  if (h.id === 'private-chat') return '私聊对话'
  return '自定义能力'
}
function harnessTriggerDesc(id) {
  if (id === 'ban-judgement') return '群消息审核流水线自动调用'
  if (id === 'console-config') return '8099 控制台右侧「AI 助手」抽屉调用'
  if (id === 'private-chat') return '用户直接私聊机器人时调用'
  if (id === 'group-chat') return '群内 @机器人 或 /chat 时调用'
  return id
}
function coreProtocolHint(id) {
  if (id === 'ban-judgement') return '审核引擎固定要求返回 JSON 分类结果（normal / ad / porn + confidence + reason）；上方补充指令会安全附加到判定提示中，不会破坏解析协议。'
  if (id === 'console-config') return '8099 控制台助手固定要求输出受控变更预览，写入操作必须经管理员二次确认。'
  return ''
}
function harnessMetric(id) {
  return runtime.value?.harnesses?.[id] || { requests: 0, successes: 0, failures: 0, fallbacks: 0, p50Ms: 0, p95Ms: 0, circuitOpen: false }
}
function harnessSuccessRate(id) {
  const m = harnessMetric(id)
  if (!m.requests) return '—'
  return `${Math.round((m.successes / m.requests) * 100)}%`
}
function openHarnessTest(h) {
  testDialog.value = {
    open: true,
    id: h.id,
    name: h.name,
    message: h.id === 'ban-judgement' ? '加V免费领福利，日入过千，详情看简介' : '你好，请用一句话介绍你的职责。',
    compareValue: '',
    running: false,
    result: null,
    error: '',
  }
}
async function runHarnessTest() {
  if (!testDialog.value.id || testDialog.value.running) return
  testDialog.value.running = true
  testDialog.value.error = ''
  testDialog.value.result = null
  try {
    const body = { message: testDialog.value.message }
    if (testDialog.value.compareValue) {
      const parsed = JSON.parse(testDialog.value.compareValue)
      body.compare = { channelId: parsed.channelId, modelId: parsed.modelId }
    }
    const res = await api.testModelHarness(testDialog.value.id, body)
    testDialog.value.result = res?.data || res
    api.runtime().then(rt => {
      if (rt?.model) runtime.value = rt.model
      else if (rt?.data?.model) runtime.value = rt.data.model
    }).catch(() => {})
  } catch (e) {
    testDialog.value.error = e.response?.data?.error || '试跑请求失败'
  } finally {
    testDialog.value.running = false
  }
}

function routeOf(harness) {
  return routes.value.find(r => r.id === harness?.routeId) || null
}

function isAvailableRef(refObj) {
  if (!refObj?.channelId || !refObj?.modelId) return false
  return availableModels.value.some(m => m.channelId === refObj.channelId && m.id === refObj.modelId)
}

function activeFallbacks(harness) {
  const r = routeOf(harness)
  if (!r || !Array.isArray(r.fallback)) return []
  return r.fallback.filter(isAvailableRef).map(fb => fb.modelId)
}
function harnessFallbackValues(harness) {
  const r = routeOf(harness)
  if (!r || !Array.isArray(r.fallback)) return []
  return r.fallback.filter(isAvailableRef).map(fb => JSON.stringify({ channelId: fb.channelId, modelId: fb.modelId }))
}
function fallbackOptionsFor(harness) {
  const r = routeOf(harness)
  const primaryKey = r?.primary?.channelId && r?.primary?.modelId ? JSON.stringify({ channelId: r.primary.channelId, modelId: r.primary.modelId }) : ''
  return modelOptions.value.filter(opt => opt.value !== primaryKey)
}

function harnessModelValue(harness) {
  const r = routeOf(harness)
  if (!harness || !r || !r.primary?.channelId || !r.primary?.modelId) {
    return isModerationHarness(harness) ? '' : DEFAULT_MODEL_VALUE
  }
  if (!isModerationHarness(harness) && (r.id === 'agent-default' || (harness.id === 'console-config' && r.id === 'agent-console'))) {
    return DEFAULT_MODEL_VALUE
  }
  const encoded = JSON.stringify({ channelId: r.primary.channelId, modelId: r.primary.modelId })
  if (modelOptions.value.some(opt => opt.value === encoded)) return encoded
  return isModerationHarness(harness) ? r.primary.modelId : DEFAULT_MODEL_VALUE
}

function apply(payload) {
  const data = payload?.data || {}
  version.value = Number(payload?.resourceVersion || data.version || version.value)
  channels.value = Array.isArray(data.channels) ? data.channels : []
  catalog.value = Array.isArray(data.models) ? data.models : []
  routes.value = Array.isArray(data.routes) ? data.routes : []
  harnesses.value = Array.isArray(data.harnesses) ? data.harnesses : []
  if (data.runtime) runtime.value = data.runtime
}

async function loadModels() {
  const req = modelRequest.begin()
  loading.value = true
  try {
    const [payload, rt] = await Promise.all([api.models(), api.runtime().catch(() => null)])
    if (req.isCurrent()) {
      apply(payload)
      if (rt?.model) runtime.value = rt.model
      else if (rt?.data?.model) runtime.value = rt.data.model
      loadError.value = ''
    }
  } catch (e) {
    if (req.isCurrent()) { loadError.value = e.response?.data?.error || '模型中心读取失败'; ElMessage.error(loadError.value) }
  } finally {
    if (req.isCurrent()) loading.value = false
  }
}

async function changeHarnessFallbacks(harness, values) {
  if (!harness || modelSaving.value) return
  const parsedFallback = (Array.isArray(values) ? values : []).map(v => JSON.parse(v))
  const r = routeOf(harness)
  const primary = r?.primary?.channelId && r?.primary?.modelId
    ? r.primary
    : (defaultChannel.value?.id && defaultChannel.value?.defaultModel ? { channelId: defaultChannel.value.id, modelId: defaultChannel.value.defaultModel } : null)
  if (!primary) return ElMessage.warning('请先为该能力选择主模型')
  modelSaving.value = harness.id
  try {
    if (isModerationHarness(harness)) {
      const payload = await api.updateModelRoute('moderation', {
        expectedVersion: version.value,
        route: { id: 'moderation', name: r?.name || '内容审核', enabled: true, primary, fallback: parsedFallback },
      })
      apply(payload)
    } else {
      const payload = await api.selectHarnessModel(harness.id, {
        expectedVersion: version.value,
        selection: { followDefault: false, channelId: primary.channelId, modelId: primary.modelId, hasFallback: true, fallback: parsedFallback },
      })
      apply(payload)
    }
    ElMessage.success(parsedFallback.length ? `${harness.name} 备选降级链已更新` : `${harness.name} 已设为单主模型直判`)
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '备选降级链更新失败')
    await loadModels()
  } finally {
    modelSaving.value = ''
  }
}

async function changeHarnessModel(harness, value) {
  if (!harness || modelSaving.value || value === harnessModelValue(harness)) return
  modelSaving.value = harness.id
  try {
    if (isModerationHarness(harness)) {
      const parsed = JSON.parse(value)
      const currentRoute = routeOf(harness) || { id: 'moderation', name: '内容审核', enabled: true }
      const payload = await api.updateModelRoute('moderation', {
        expectedVersion: version.value,
        route: {
          id: 'moderation',
          name: currentRoute.name || '内容审核',
          enabled: true,
          primary: { channelId: parsed.channelId, modelId: parsed.modelId },
          fallback: [],
        },
      })
      apply(payload)
      ElMessage.success(`内容审核已切换至 ${parsed.modelId}`)
    } else {
      const selection = value === DEFAULT_MODEL_VALUE ? { followDefault: true } : { followDefault: false, ...JSON.parse(value) }
      const payload = await api.selectHarnessModel(harness.id, { expectedVersion: version.value, selection })
      apply(payload)
      ElMessage.success(`${harness.name} 的运行模型已更新`)
    }
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '运行模型切换失败')
    await loadModels()
  } finally {
    modelSaving.value = ''
  }
}

function openChannel(channel = null) {
  editingId.value = channel?.id || ''
  advancedChannelSections.value = []
  form.value = channel
    ? { ...channel, apiKey: '', clearSecret: false }
    : { id: '', name: '', provider: 'openai-compatible', defaultModel: '', baseUrl: '', apiKey: '', apiKeyConfigured: false, clearSecret: false, enabled: true, default: !channels.value.some(x => x.enabled), timeoutSeconds: 45, maxTokens: 800, temperature: 0.2 }
  dialog.value = true
}

async function saveChannel() {
  const v = { ...form.value }
  if (!v.id || !v.name || !v.baseUrl) return ElMessage.warning('请填写网关 ID、名称和 Base URL')
  saving.value = true
  try {
    const body = { expectedVersion: version.value, channel: { id: v.id, name: v.name, provider: v.provider, baseUrl: v.baseUrl, defaultModel: v.defaultModel, enabled: v.enabled, default: v.default, timeoutSeconds: v.timeoutSeconds, maxTokens: v.maxTokens, temperature: v.temperature, apiKey: '' } }
    let payload = editingId.value ? await api.updateModelChannel(editingId.value, body) : await api.createModelChannel(body)
    apply(payload)
    if (v.apiKey || v.clearSecret) {
      payload = await api.updateModelSecret(v.id, { expectedVersion: version.value, apiKey: v.clearSecret ? '' : v.apiKey })
      apply(payload)
    }
    dialog.value = false
    ElMessage.success('模型网关已保存')
    if (!v.defaultModel) await discover(channels.value.find(x => x.id === v.id))
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '模型网关保存失败')
  } finally {
    saving.value = false
  }
}

async function discover(channel) {
  if (!channel?.id) return
  discovering.value = channel.id
  try {
    apply(await api.discoverModelChannel(channel.id))
    ElMessage.success(`${channel.name} 已同步 ${channelModels(channel.id).length} 个可用模型`)
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '模型获取失败')
  } finally {
    discovering.value = ''
  }
}

async function testChannel(channel) {
  if (!channel?.id) return
  testing.value = channel.id
  try {
    const out = await api.testModelChannel(channel.id)
    const data = out?.data || out || {}
    const ms = data.completionLatencyMs || data.latencyMs || 0
    const count = data.modelCount || 0
    const model = data.sampleModel || data.primaryModel || ''
    const summary = `连通正常 · ${count} 个模型 · ${ms}ms${model ? ` (${model})` : ''}`
    channelTestResults.value = { ...channelTestResults.value, [channel.id]: { ok: true, text: summary } }
    ElMessage.success(summary)
  } catch (e) {
    const errText = e.response?.data?.error || '网关测试失败'
    channelTestResults.value = { ...channelTestResults.value, [channel.id]: { ok: false, text: `测试失败 · ${errText}` } }
    ElMessage.error(errText)
  } finally {
    testing.value = ''
  }
}

async function removeChannel(channel) {
  try {
    await ElMessageBox.confirm(`确认删除「${channel.name}」？`, '删除模型网关', { type: 'warning' })
    apply(await api.deleteModelChannel(channel.id, { expectedVersion: version.value }))
    ElMessage.success('模型网关已删除')
  } catch (e) {
    if (e !== 'cancel' && e?.response) ElMessage.error(e.response?.data?.error || '删除失败')
  }
}

function openHarness(h = null) {
  harnessEditingId.value = h?.id || ''
  harnessToolsText.value = (h?.tools || []).join(', ')
  harnessForm.value = h
    ? JSON.parse(JSON.stringify(h))
    : { id: '', name: '', routeId: 'agent-default', systemPrompt: '', outputSchema: '', tools: [], contextScope: 'selected-group', maxTurns: 8, maxTokens: 700, temperature: 0.2, requireConfirmation: false }
  harnessDialog.value = true
}

async function saveHarness() {
  const v = JSON.parse(JSON.stringify(harnessForm.value))
  if (!v.id || !v.name) return ElMessage.warning('请填写能力 ID 和名称')
  if (!v.routeId) v.routeId = 'agent-default'
  v.tools = harnessToolsText.value.split(',').map(x => x.trim()).filter(Boolean).slice(0, 64)
  harnessSaving.value = true
  try {
    const body = { expectedVersion: version.value, harness: v }
    apply(await (harnessEditingId.value ? api.updateModelHarness(harnessEditingId.value, body) : api.createModelHarness(body)))
    harnessDialog.value = false
    ElMessage.success('能力配置已保存')
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '保存失败')
  } finally {
    harnessSaving.value = false
  }
}

async function removeHarness(h) {
  try {
    await ElMessageBox.confirm(`确认删除「${h.name}」？`, '删除能力配置', { type: 'warning' })
    apply(await api.deleteModelHarness(h.id, { expectedVersion: version.value }))
    ElMessage.success('能力已删除')
  } catch (e) {
    if (e !== 'cancel' && e?.response) ElMessage.error(e.response?.data?.error || '删除失败')
  }
}

function formatTime(v) {
  if (!v) return '—'
  const d = new Date(v)
  return Number.isNaN(d.getTime()) ? '—' : d.toLocaleString('zh-CN', { hour12: false })
}

onMounted(loadModels)
</script>

<style scoped>
.models-pane { display: grid; gap: 14px; }

/* 第 1 层：网关列表（内联展示真实获取到的模型胶囊） */
.channel-list { display: grid; gap: 10px; padding: 14px 16px 16px; }
.channel-card {
  display: grid; gap: 10px; padding: 14px 16px;
  border-radius: 10px; border: 1px solid var(--vi-border); background: var(--vi-surface-2);
}
.channel-card.disabled { opacity: .6; }
.channel-top { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
.channel-id { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; min-width: 0; }
.channel-id b { font-size: 13.5px; color: var(--vi-text); }
.channel-id code {
  font-family: var(--vi-font-mono); font-size: 11.5px; color: var(--vi-text-3);
  padding: 2px 7px; border-radius: 5px; background: var(--vi-surface); border: 1px solid var(--vi-border);
}
.channel-actions { display: inline-flex; align-items: center; gap: 2px; flex-wrap: wrap; }

.channel-models { display: flex; flex-wrap: wrap; gap: 6px; align-items: center; }
.model-pill {
  display: inline-flex; align-items: center; gap: 6px; padding: 3px 9px; border-radius: 6px;
  border: 1px solid var(--vi-border); background: var(--vi-surface); font-size: 11.5px; color: var(--vi-text-2);
}
.model-pill.is-default {
  border-color: var(--vi-brand-soft-border); background: var(--vi-brand-soft); color: var(--vi-brand-text); font-weight: 600;
}
.model-pill em {
  font-style: normal; font-size: 10px; padding: 0 5px; border-radius: 4px;
  background: var(--vi-brand); color: var(--vi-brand-on);
}

.channel-foot {
  display: flex; align-items: center; gap: 14px; flex-wrap: wrap;
  padding-top: 8px; border-top: 1px solid var(--vi-border-subtle); font-size: 11.5px; color: var(--vi-text-3);
}
.channel-foot span { display: inline-flex; align-items: center; gap: 5px; }
.channel-foot i { width: 6px; height: 6px; border-radius: 50%; background: var(--vi-dot-idle); flex-shrink: 0; }
.channel-foot i.ok { background: var(--vi-dot-ok); }
.channel-test-pill { margin-left: auto; }

/* 第 2 层：AI 能力卡片（模型绑定 + 提示词与参数合一） */
.harness-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; padding: 14px 16px 16px; }
.harness-card {
  position: relative; display: flex; flex-direction: column; gap: 10px; padding: 14px 15px 12px;
  border-radius: 10px; border: 1px solid var(--vi-border); background: var(--vi-surface-2);
  transition: border-color var(--vi-dur-fast) ease, box-shadow var(--vi-dur-fast) ease;
}
.harness-card:hover { border-color: var(--vi-border-strong); box-shadow: var(--vi-shadow-1); }
.harness-card.is-moderation { border-color: var(--vi-danger-border); }
.harness-top { display: flex; align-items: flex-start; justify-content: space-between; gap: 10px; }
.harness-id b { display: block; font-size: 13.5px; color: var(--vi-text); }
.harness-id small { font-family: var(--vi-font-mono); font-size: 11px; color: var(--vi-text-3); }

.model-bind { display: grid; gap: 5px; }
.bind-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; font-size: 11.5px; color: var(--vi-text-3); }
.fallback-hint { font-family: var(--vi-font-mono); font-size: 10.5px; color: var(--vi-text-3); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }

.harness-prompt {
  font-size: 12px; color: var(--vi-text-2); line-height: 1.5;
  display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden;
}
.harness-specs { display: flex; flex-wrap: wrap; gap: 6px; }
.harness-specs span {
  font-size: 11px; font-family: var(--vi-font-mono); color: var(--vi-text-3);
  padding: 2px 7px; border-radius: 5px; background: var(--vi-surface); border: 1px solid var(--vi-border);
}
.harness-foot {
  margin-top: auto; padding-top: 8px; border-top: 1px solid var(--vi-border-subtle);
  display: flex; align-items: center; justify-content: space-between; gap: 8px;
}
.harness-foot small { font-size: 11px; color: var(--vi-text-3); }
.harness-actions { display: inline-flex; align-items: center; gap: 2px; }

.harness-telemetry {
  display: flex; align-items: center; gap: 10px; flex-wrap: wrap;
  padding: 6px 9px; border-radius: 7px; border: 1px solid var(--vi-border-subtle); background: var(--vi-surface);
  font-size: 11.5px; color: var(--vi-text-3);
}
.harness-telemetry b { font-family: var(--vi-font-num); color: var(--vi-text); font-weight: 600; }

.protocol-lock-box {
  margin-bottom: 12px; padding: 10px 12px; border-radius: 8px;
  border: 1px solid var(--vi-brand-soft-border); background: var(--vi-brand-soft);
  display: grid; gap: 4px;
}
.protocol-lock-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.protocol-lock-head b { font-size: 12px; color: var(--vi-brand-text); }
.protocol-lock-box p { margin: 0; font-size: 11.5px; color: var(--vi-text-2); line-height: 1.5; }

.test-compare-grid { display: grid; gap: 10px; }
.test-compare-grid.is-dual { grid-template-columns: repeat(2, minmax(0, 1fr)); }
@media (max-width: 680px) { .test-compare-grid.is-dual { grid-template-columns: minmax(0, 1fr); } }

.test-runner { display: grid; gap: 12px; }
.test-result {
  padding: 12px; border-radius: 9px; border: 1px solid var(--vi-border); background: var(--vi-surface-2);
  display: grid; gap: 8px;
}
.test-result.is-error { border-color: var(--vi-danger-border); background: var(--vi-danger-bg); color: var(--vi-danger); font-size: 12.5px; }
.test-meta { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; font-size: 11.5px; color: var(--vi-text-3); }
.test-meta code { font-family: var(--vi-font-mono); color: var(--vi-text); }
.test-output {
  margin: 0; padding: 10px 12px; border-radius: 7px; border: 1px solid var(--vi-border-subtle); background: var(--vi-surface);
  color: var(--vi-text); font-family: var(--vi-font-mono); font-size: 12px; line-height: 1.6;
  white-space: pre-wrap; word-break: break-word; max-height: 240px; overflow-y: auto;
}

.form-switches { display: flex; gap: 20px; flex-wrap: wrap; }
.form-switches label { display: inline-flex; align-items: center; gap: 8px; font-size: 12.5px; color: var(--vi-text-2); }

@media (max-width: 960px) { .harness-grid { grid-template-columns: minmax(0, 1fr); } }
</style>
