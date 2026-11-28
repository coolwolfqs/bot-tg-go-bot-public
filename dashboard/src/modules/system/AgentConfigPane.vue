<template>
  <div class="agent-config-pane">
    <!-- 第 1 层：Telegram 对话触发总策略（单一开关真相源，保存时后端自动同步场景状态） -->
    <section class="card">
      <div class="card-head">
        <div class="section-heading">
          <span class="section-icon"><el-icon><ChatDotRound /></el-icon></span>
          <div>
            <b>Telegram 对话入口</b>
            <small>唯一入口开关：开启即生效，无需二次启用场景；群聊对话与审核处罚链完全隔离。</small>
          </div>
        </div>
        <div class="head-actions">
          <button type="button" class="ai-assist-btn" @click="consoleStore.openAgent()">
            <el-icon><MagicStick /></el-icon>
            <span>打开 AI 助手</span>
          </button>
          <span class="action-sep" aria-hidden="true"></span>
          <el-button size="small" type="primary" :loading="policySaving" @click="saveAgentPolicy"><el-icon><Upload /></el-icon>保存入口策略</el-button>
        </div>
      </div>

      <StateBlock v-if="loading && !loaded" state="loading" title="正在读取对话入口策略" :rows="3" />
      <StateBlock v-else-if="loadError && !loaded" state="error" :text="loadError" @retry="load" />
      <template v-else>
        <div class="policy-switches">
          <label class="switch-tile">
            <div><b>总开关</b><small>关闭后停用所有 Telegram 私聊与群聊对话</small></div>
            <el-switch v-model="policy.enabled" />
          </label>
          <label class="switch-tile">
            <div><b>私聊对话</b><small>允许用户直接私聊机器人提问</small></div>
            <el-switch v-model="policy.privateEnabled" :disabled="!policy.enabled" />
          </label>
          <label class="switch-tile">
            <div><b>群聊对话</b><small>允许托管群内成员触发对话</small></div>
            <el-switch v-model="policy.groupEnabled" :disabled="!policy.enabled" />
          </label>
          <label class="switch-tile">
            <div><b>群聊需 @ 或 /chat</b><small>避免普通群聊消息误触发回复</small></div>
            <el-switch v-model="policy.groupRequireMention" :disabled="!policy.enabled || !policy.groupEnabled" />
          </label>
        </div>

        <div class="policy-limits">
          <label class="limit-field">
            <span>上下文轮数上限</span>
            <el-input-number v-model="policy.maxTurns" size="small" :min="1" :max="20" controls-position="right" />
          </label>
          <label class="limit-field">
            <span>单条输入字数上限</span>
            <el-input-number v-model="policy.maxMessageRunes" size="small" :min="100" :max="8000" :step="100" controls-position="right" />
          </label>
          <label class="limit-field">
            <span>单条回复字数上限</span>
            <el-input-number v-model="policy.maxReplyRunes" size="small" :min="200" :max="12000" :step="200" controls-position="right" />
          </label>
          <label class="limit-field">
            <span>单用户冷却（秒，0 不限）</span>
            <el-input-number v-model="policy.userCooldownSeconds" size="small" :min="0" :max="300" :step="5" controls-position="right" />
          </label>
          <label class="limit-field">
            <span>单用户每日上限（0 不限）</span>
            <el-input-number v-model="policy.userDailyLimit" size="small" :min="0" :max="500" :step="5" controls-position="right" />
          </label>
        </div>

        <div class="policy-groups">
          <div class="groups-head">
            <b>群聊开放范围</b>
            <small>留空表示对所有托管群生效；指定群组后，仅所选群组响应 @ / /chat 对话（群主免受冷却与日配额限制）。</small>
          </div>
          <el-select
            v-model="policy.allowedGroups"
            multiple
            filterable
            clearable
            collapse-tags
            collapse-tags-tooltip
            size="small"
            style="width:100%"
            :disabled="!policy.enabled || !policy.groupEnabled"
            placeholder="全部托管群（可选择仅对指定群开放）"
          >
            <el-option v-for="g in managedGroups" :key="g.id" :label="`${g.name} (${g.id})`" :value="Number(g.id)" />
          </el-select>
        </div>
      </template>
    </section>

    <!-- 第 2 层：全部 AI 调用链路总览（入口 → 绑定能力 → 运行模型，一目了然） -->
    <section class="card">
      <div class="card-head">
        <div class="section-heading">
          <span class="section-icon"><el-icon><SetUp /></el-icon></span>
          <div>
            <b>调用链路总览</b>
            <small>查看各业务入口的真实运行状态与绑定模型；调整模型、提示词或在线试跑请前往「模型与 AI 能力」。</small>
          </div>
        </div>
        <el-button size="small" text :loading="loading" @click="load"><el-icon><Refresh /></el-icon>刷新</el-button>
      </div>

      <StateBlock v-if="loading && !loaded" state="loading" title="正在读取调用链路" :rows="3" />
      <StateBlock v-else-if="loadError && !loaded" state="error" :text="loadError" @retry="load" />
      <div v-else class="service-grid">
        <article v-for="entry in entryCards" :key="entry.id" class="service-card">
          <div class="service-head">
            <div>
              <b>{{ entry.name }}</b>
              <small>{{ entry.harnessId }}</small>
            </div>
            <span class="vi-status-pill" :class="entry.active ? 'is-success' : ''">
              <i aria-hidden="true"></i>{{ entry.statusLabel }}
            </span>
          </div>

          <div class="service-meta">
            <span>触发：<b>{{ entry.trigger }}</b></span>
            <span>模型：<code>{{ entry.model }}</code></span>
            <span>约束：<b>{{ entry.guardrail }}</b></span>
          </div>

          <div class="service-foot">
            <small class="entry-hint">{{ entry.controlLocation }}</small>
            <div class="entry-actions">
              <el-button v-if="entry.id === 'console'" size="small" text type="primary" @click="consoleStore.openAgent()">打开助手</el-button>
              <el-button size="small" text type="primary" @click="goModels">配置与试跑</el-button>
            </div>
          </div>
        </article>
      </div>

      <div class="vi-note">
        <el-icon><InfoFilled /></el-icon>
        <span>内容审核的 AI 开关按群组粒度在「群组 → 审核与处罚策略」独立控制，不与 Telegram 对话入口耦合。</span>
      </div>
    </section>
  </div>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { ChatDotRound, InfoFilled, MagicStick, Refresh, SetUp, Upload } from '@element-plus/icons-vue'
import { api } from '../../api'
import { useConsoleStore } from '../../stores/console'
import { useRequestGuard } from '../../composables/useRequestGuard'
import StateBlock from '../../components/StateBlock.vue'

const router = useRouter()
const consoleStore = useConsoleStore()
const modelProfile = ref({})
const loading = ref(false)
const loaded = ref(false)
const loadError = ref('')
const policyVersion = ref(1)
const policySaving = ref(false)
const policy = ref({
  enabled: true,
  privateEnabled: false,
  groupEnabled: false,
  groupRequireMention: true,
  groupAllowCommands: true,
  maxTurns: 8,
  maxMessageRunes: 2000,
  maxReplyRunes: 3800,
  allowedGroups: [],
  userCooldownSeconds: 0,
  userDailyLimit: 0,
})
const guard = useRequestGuard()

const managedGroups = computed(() => (Array.isArray(consoleStore.groups) ? consoleStore.groups : []))

const harnesses = computed(() => (Array.isArray(modelProfile.value.harnesses) ? modelProfile.value.harnesses : []))
const routes = computed(() => (Array.isArray(modelProfile.value.routes) ? modelProfile.value.routes : []))
const defaultModel = computed(() => {
  const chs = Array.isArray(modelProfile.value.channels) ? modelProfile.value.channels : []
  const def = chs.find(c => c.enabled && c.default) || chs.find(c => c.enabled)
  return def?.defaultModel || '未配置默认模型'
})

function modelForHarness(harnessId) {
  const h = harnesses.value.find(item => item.id === harnessId)
  const r = routes.value.find(item => item.id === h?.routeId)
  return r?.primary?.modelId || defaultModel.value
}

const entryCards = computed(() => [
  {
    id: 'console',
    harnessId: 'console-config',
    name: '8099 控制台助手',
    active: true,
    statusLabel: '随时可用',
    trigger: '顶栏「AI 助手」或快捷键 K',
    model: modelForHarness('console-config'),
    guardrail: '生成变更预览，人工确认后发布',
    controlLocation: '控制台内置',
  },
  {
    id: 'private-chat',
    harnessId: 'private-chat',
    name: 'Telegram 私聊对话',
    active: !!(policy.value.enabled && policy.value.privateEnabled),
    statusLabel: policy.value.enabled && policy.value.privateEnabled ? '已开启' : '未开启',
    trigger: '用户直接私聊机器人发送文本',
    model: modelForHarness('private-chat'),
    guardrail: '仅问答说明，不修改配置/不执行管理命令',
    controlLocation: '由上方「私聊对话」开关控制',
  },
  {
    id: 'group-chat',
    harnessId: 'group-chat',
    name: 'Telegram 群聊对话',
    active: !!(policy.value.enabled && policy.value.groupEnabled),
    statusLabel: policy.value.enabled && policy.value.groupEnabled ? '已开启' : '未开启',
    trigger: policy.value.groupRequireMention ? '群内 @机器人 或 /chat 指令' : '群内消息直接触发',
    model: modelForHarness('group-chat'),
    guardrail: '与反垃圾审核链完全隔离',
    controlLocation: '由上方「群聊对话」开关控制',
  },
])

function goModels() {
  router.push({ path: '/system', query: { tab: 'models' } })
}

function applyPolicy(p) {
  const d = p?.data || {}
  if (d.policy) {
    policy.value = {
      ...policy.value,
      ...d.policy,
      allowedGroups: Array.isArray(d.policy.allowedGroups) ? d.policy.allowedGroups.map(Number) : [],
      userCooldownSeconds: Number(d.policy.userCooldownSeconds || 0),
      userDailyLimit: Number(d.policy.userDailyLimit || 0),
    }
  }
  policyVersion.value = Number(p?.resourceVersion || d.version || policyVersion.value)
}

async function load() {
  const req = guard.begin()
  loading.value = true
  try {
    const [m, p] = await Promise.all([api.models(), api.agentPolicy()])
    if (!req.isCurrent()) return
    modelProfile.value = m?.data || {}
    applyPolicy(p)
    loadError.value = ''
    loaded.value = true
  } catch (e) {
    if (req.isCurrent()) {
      loadError.value = e.response?.data?.error || '对话入口配置读取失败'
      ElMessage.error(loadError.value)
    }
  } finally {
    if (req.isCurrent()) loading.value = false
  }
}

async function saveAgentPolicy() {
  policySaving.value = true
  try {
    const res = await api.agentUpdatePolicy({ expectedVersion: policyVersion.value, policy: policy.value })
    applyPolicy(res)
    ElMessage.success('入口策略已保存并同步生效')
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '保存失败')
    await load()
  } finally {
    policySaving.value = false
  }
}

onMounted(load)
</script>

<style scoped>
.agent-config-pane { display: grid; gap: 14px; }
.policy-switches {
  display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
  gap: 10px; padding: 14px 16px 12px;
}
.switch-tile {
  display: flex; align-items: center; justify-content: space-between; gap: 10px;
  padding: 11px 13px; border-radius: 9px; border: 1px solid var(--vi-border); background: var(--vi-surface-2);
  cursor: pointer; transition: border-color var(--vi-dur-fast) ease;
}
.switch-tile:hover { border-color: var(--vi-border-strong); }
.switch-tile b { display: block; font-size: 12.5px; color: var(--vi-text); }
.switch-tile small { font-size: 11px; color: var(--vi-text-3); }

.policy-limits {
  display: grid; grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
  gap: 10px; padding: 0 16px 16px;
}
.limit-field {
  display: flex; align-items: center; justify-content: space-between; gap: 10px;
  padding: 8px 12px; border-radius: 8px; border: 1px solid var(--vi-border-subtle); background: var(--vi-surface);
  font-size: 12px; color: var(--vi-text-2);
}
.limit-field :deep(.el-input-number) { width: 108px; }

.policy-groups {
  display: grid; gap: 8px; padding: 0 16px 16px;
}
.groups-head { display: flex; align-items: baseline; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
.groups-head b { font-size: 12px; color: var(--vi-text-2); }
.groups-head small { font-size: 11px; color: var(--vi-text-3); }

.ai-assist-btn {
  display: inline-flex; align-items: center; gap: 6px; height: var(--vi-control-h-sm); padding: 0 10px;
  border-radius: 7px; border: 1px solid var(--vi-violet-border); background: var(--vi-violet-bg);
  color: var(--vi-violet); font-size: 12px; font-weight: 600; cursor: pointer;
  transition: var(--vi-transition-control), transform var(--vi-dur-instant) ease;
}
.ai-assist-btn:hover { border-color: var(--vi-violet); box-shadow: var(--vi-shadow-1); }

.service-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(280px, 1fr)); gap: 12px; padding: 14px 16px 16px; }
.service-card { display: flex; flex-direction: column; gap: 10px; padding: 14px; border-radius: 10px; border: 1px solid var(--vi-border); background: var(--vi-surface-2); transition: border-color var(--vi-dur-fast) ease; }
.service-card:hover { border-color: var(--vi-border-strong); }
.service-head, .service-foot { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.service-head b { display: block; font-size: 13.5px; color: var(--vi-text); }
.service-head small { font-size: 11px; color: var(--vi-text-3); font-family: var(--vi-font-mono); }
.service-meta { display: grid; gap: 5px; font-size: 12px; color: var(--vi-text-3); }
.service-meta b { color: var(--vi-text-2); font-weight: 550; }
.service-meta code { font-family: var(--vi-font-mono); color: var(--vi-brand-text); }
.service-foot { margin-top: auto; padding-top: 8px; border-top: 1px solid var(--vi-border-subtle); }
.entry-hint { font-size: 11px; color: var(--vi-text-3); }
.entry-actions { display: inline-flex; align-items: center; gap: 2px; }
</style>
