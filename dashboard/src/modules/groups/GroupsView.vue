<template>
  <div class="vi-page groups-workspace">
    <StateBlock v-if="loading && !groups.length" state="loading" title="正在读取托管群组" :rows="4" />
    <StateBlock v-else-if="loadError" state="error" :text="loadError" @retry="load" />
    <StateBlock v-else-if="!groups.length" state="empty" title="暂无托管群组" text="把机器人加入目标群后，登记 Telegram Chat ID 即可统一管理策略。">
      <el-button size="small" type="primary" @click="openAddDialog"><el-icon><Plus /></el-icon>新增群组</el-button>
    </StateBlock>

    <div v-else class="split-layout">
      <!-- 左侧：精简群组清单（选中即编辑，开关实时生效） -->
      <aside class="card group-rail" aria-label="托管群组清单">
        <div class="rail-head">
          <div>
            <b>托管群组</b>
            <small>{{ activeCount }}/{{ groups.length }} 开启审核</small>
          </div>
          <div class="rail-actions">
            <el-button size="small" text :loading="loading" aria-label="刷新群组" @click="load"><el-icon><Refresh /></el-icon></el-button>
            <el-button size="small" type="primary" @click="openAddDialog"><el-icon><Plus /></el-icon>新增</el-button>
          </div>
        </div>

        <div class="rail-search">
          <el-input v-model="keyword" size="small" placeholder="筛选群名或 ID" clearable />
        </div>

        <div class="rail-list" role="listbox" aria-label="选择要配置的群组">
          <div
            v-for="row in filteredGroups"
            :key="row.id"
            role="option"
            :aria-selected="selectedId === row.id"
            class="group-item"
            :class="{ active: selectedId === row.id }"
            @click="selectGroup(row.id)"
          >
            <div class="group-item-main">
              <div class="group-item-title">
                <b>{{ row.name }}</b>
                <span v-if="!cleanupStatus(row).ready" class="perm-dot" :title="cleanupStatus(row).message"></span>
              </div>
              <small>{{ row.id }}</small>
              <div class="group-item-tags">
                <span class="mini-tag" :class="controlStatus(row).captcha ? 'ok' : ''">
                  {{ controlStatus(row).captcha ? '验证码' : '无验证' }}
                </span>
                <span v-if="noBan.includes(row.id)" class="mini-tag warn">仅删除</span>
              </div>
            </div>
            <el-switch
              v-model="switches[row.id]"
              size="small"
              :aria-label="`${row.name} 审核总开关`"
              @click.stop
              @change="saveState"
            />
          </div>
        </div>
      </aside>

      <!-- 右侧：当前群组统一策略工作区（原 Groups 弹窗 + Settings 页面彻底合一） -->
      <section v-if="selectedGroup" class="group-detail">
        <header class="card detail-head">
          <div class="detail-id">
            <div class="detail-title">
              <h2>{{ selectedGroup.name }}</h2>
              <el-tag size="small" :type="switches[selectedGroup.id] ? 'success' : 'info'" effect="light">
                {{ switches[selectedGroup.id] ? '审核中' : '已暂停' }}
              </el-tag>
              <el-tag v-if="noBan.includes(selectedGroup.id)" size="small" type="warning" effect="light">仅删除 + 警告</el-tag>
            </div>
            <small class="vi-mono muted">Chat ID {{ selectedGroup.id }} · {{ cleanupStatus(selectedGroup).ready ? '系统提示 20s 自动清理' : cleanupStatus(selectedGroup).message }}</small>
          </div>
          <div class="detail-actions">
            <button type="button" class="ai-assist-btn" @click="consoleStore.openAgent(selectedGroup.id)">
              <el-icon><MagicStick /></el-icon>
              <span>让 AI 协助配置</span>
            </button>
          </div>
        </header>

        <SegmentedTabs v-model="pane" :items="paneTabs" aria-label="群组配置分类" />

        <GroupPolicyPane
          v-if="pane === 'policy'"
          :chat-id="selectedGroup.id"
          :group-name="selectedGroup.name"
        />
        <GroupProtectionPane
          v-else-if="pane === 'protection'"
          :chat-id="selectedGroup.id"
          :cleanup="cleanupStatus(selectedGroup)"
          @updated="onProtectionUpdated(selectedGroup.id, $event)"
        />
        <GroupContentPane
          v-else
          :chat-id="selectedGroup.id"
        />
      </section>
    </div>

    <el-dialog v-model="addDialog.open" title="新增托管群组" width="min(460px, calc(100vw - 30px))" destroy-on-close>
      <p class="muted" style="margin-bottom: 12px">先把机器人加入目标群并设为管理员，再登记 Chat ID，保存后立即热重载。</p>
      <el-form label-position="top" @submit.prevent="addGroup">
        <el-form-item label="群组名称"><el-input v-model="addForm.name" maxlength="80" placeholder="例如：北京-话题" /></el-form-item>
        <el-form-item label="Telegram Chat ID"><el-input v-model="addForm.id" inputmode="numeric" placeholder="例如：-1001234567890" @keyup.enter="addGroup" /></el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="addDialog.open = false">取消</el-button>
        <el-button type="primary" :loading="addDialog.saving" @click="addGroup">保存并接入</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { MagicStick, Plus, Refresh } from '@element-plus/icons-vue'
import { api } from '../../api'
import { useConsoleStore } from '../../stores/console'
import { useRequestGuard } from '../../composables/useRequestGuard'
import StateBlock from '../../components/StateBlock.vue'
import SegmentedTabs from '../../components/SegmentedTabs.vue'
import GroupPolicyPane from './GroupPolicyPane.vue'
import GroupProtectionPane from './GroupProtectionPane.vue'
import GroupContentPane from './GroupContentPane.vue'

const consoleStore = useConsoleStore()
const groups = ref([])
const switches = ref({})
const noBan = ref([])
const cache = ref({})
const configSnapshot = ref({ managed_groups: [] })
const selectedId = ref(null)
const keyword = ref('')
const pane = ref('policy')
const loading = ref(false)
const loadError = ref('')
const addDialog = ref({ open: false, saving: false })
const addForm = ref({ id: '', name: '' })
const listRequest = useRequestGuard()

const paneTabs = [
  { value: 'policy', label: '审核与处罚策略' },
  { value: 'protection', label: '入群防护' },
  { value: 'content', label: '消息与内容规则' },
]

const activeCount = computed(() => groups.value.filter(g => switches.value[g.id]).length)
const filteredGroups = computed(() => {
  const q = keyword.value.trim().toLowerCase()
  if (!q) return groups.value
  return groups.value.filter(g => String(g.name || '').toLowerCase().includes(q) || String(g.id).includes(q))
})
const selectedGroup = computed(() => groups.value.find(g => g.id === selectedId.value) || groups.value[0] || null)

function controlStatus(row) { return cache.value[row.id] || { captcha: true } }
function cleanupStatus(row) { return cache.value[row.id]?.systemMessageCleanup || { ready: false, message: '正在检测删除权限' } }

function selectGroup(id) {
  selectedId.value = id
  consoleStore.activeGroupId = Number(id)
}

function onProtectionUpdated(id, patch) {
  cache.value[id] = { ...(cache.value[id] || {}), ...patch }
}

function openAddDialog() {
  addForm.value = { id: '', name: '' }
  addDialog.value = { open: true, saving: false }
}

async function addGroup() {
  const idText = String(addForm.value.id || '').trim()
  const name = String(addForm.value.name || '').trim()
  if (!/^-?\d+$/.test(idText)) return ElMessage.warning('请输入有效的 Telegram Chat ID')
  const id = Number(idText)
  if (!Number.isSafeInteger(id) || id === 0) return ElMessage.warning('请输入有效的 Telegram Chat ID')
  if (!name) return ElMessage.warning('请填写群组名称')
  if (groups.value.some(g => Number(g.id) === id)) return ElMessage.warning('该群组已在托管列表中')
  addDialog.value.saving = true
  try {
    const next = {
      ...configSnapshot.value,
      managed_groups: [...groups.value.map(g => ({ id: Number(g.id), name: String(g.name || '').trim() })), { id, name }],
    }
    await api.saveConfig(next)
    configSnapshot.value = next
    groups.value = next.managed_groups
    switches.value[id] = true
    selectGroup(id)
    addDialog.value.open = false
    ElMessage.success(`已接入「${name}」，机器人已热重载`)
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '群组接入失败')
  } finally {
    addDialog.value.saving = false
  }
}

async function saveState() {
  const map = {}
  for (const g of groups.value) map[g.id] = !!switches.value[g.id]
  try {
    await api.saveGroupState({ groups: map })
    ElMessage.success('审核开关已更新')
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '保存失败')
  }
}

async function load() {
  const request = listRequest.begin()
  loading.value = true
  try {
    const cfg = await api.config()
    if (!request.isCurrent()) return
    configSnapshot.value = cfg
    groups.value = cfg.managed_groups || []
    const [gs, summary] = await Promise.all([api.groupState(), api.controlsSummary()])
    if (!request.isCurrent()) return
    for (const g of groups.value) switches.value[g.id] = gs.groups?.[g.id] === undefined ? true : gs.groups[g.id]
    noBan.value = (summary.noBanGroups || []).map(Number)
    for (const [id, v] of Object.entries(summary.groups || {})) cache.value[id] = v
    if (!selectedId.value || !groups.value.some(g => g.id === selectedId.value)) {
      const preferred = groups.value.find(g => Number(g.id) === Number(consoleStore.activeGroupId))
      if (preferred) selectGroup(preferred.id)
      else if (groups.value.length) selectGroup(groups.value[0].id)
    }
    loadError.value = ''
  } catch (e) {
    if (request.isCurrent()) loadError.value = e.response?.data?.error || '无法读取托管群组，请确认 Control API 在线。'
  } finally {
    if (request.isCurrent()) loading.value = false
  }
}

onMounted(load)
</script>

<style scoped>
.split-layout {
  display: grid;
  grid-template-columns: 276px minmax(0, 1fr);
  gap: 14px;
  align-items: start;
}

.group-rail {
  display: flex;
  flex-direction: column;
  overflow: hidden;
  position: sticky;
  top: 0;
  max-height: calc(100vh - 96px);
}
.rail-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 12px 14px;
  border-bottom: 1px solid var(--vi-border);
}
.rail-head b { display: block; font-size: 13.5px; color: var(--vi-text); }
.rail-head small { font-size: 11px; color: var(--vi-text-3); }
.rail-actions { display: inline-flex; align-items: center; gap: 4px; }
.rail-search { padding: 8px 10px; border-bottom: 1px solid var(--vi-border-subtle); }

.rail-list {
  overflow-y: auto;
  padding: 6px;
  display: grid;
  gap: 4px;
}
.group-item {
  position: relative;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 9px 10px 9px 12px;
  border-radius: 9px;
  border: 1px solid transparent;
  cursor: pointer;
  transition: var(--vi-transition-control);
}
.group-item::before {
  content: "";
  position: absolute;
  left: 3px;
  top: 10px;
  bottom: 10px;
  width: 3px;
  border-radius: 999px;
  background: var(--vi-brand);
  opacity: 0;
  transition: opacity var(--vi-dur-fast) ease;
}
.group-item:hover { background: var(--vi-surface-2); }
.group-item.active {
  background: var(--vi-brand-soft);
  border-color: var(--vi-brand-soft-border);
}
.group-item.active::before { opacity: 1; }
.ai-assist-btn {
  display: inline-flex; align-items: center; gap: 6px; height: var(--vi-control-h-sm); padding: 0 10px;
  border-radius: 7px; border: 1px solid var(--vi-violet-border); background: var(--vi-violet-bg);
  color: var(--vi-violet); font-size: 12px; font-weight: 600; cursor: pointer;
  transition: var(--vi-transition-control), transform var(--vi-dur-instant) ease;
}
.ai-assist-btn:hover { border-color: var(--vi-violet); box-shadow: var(--vi-shadow-1); }
.ai-assist-btn:active { transform: translateY(.5px); }
.group-item-main { min-width: 0; display: grid; gap: 2px; }
.group-item-title { display: flex; align-items: center; gap: 6px; min-width: 0; }
.group-item-title b { font-size: 12.5px; font-weight: 600; color: var(--vi-text); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.group-item-main small { font-family: var(--vi-font-mono); font-size: 10.5px; color: var(--vi-text-3); }
.perm-dot { width: 6px; height: 6px; border-radius: 50%; background: var(--vi-dot-warn); flex: none; }
.group-item-tags { display: flex; gap: 4px; margin-top: 2px; }
.mini-tag {
  font-size: 10px;
  padding: 0 5px;
  border-radius: 4px;
  background: var(--vi-surface-2);
  color: var(--vi-text-3);
  border: 1px solid var(--vi-border);
}
.mini-tag.ok { background: var(--vi-success-bg); color: var(--vi-success); border-color: var(--vi-success-border); }
.mini-tag.warn { background: var(--vi-warning-bg); color: var(--vi-warning); border-color: var(--vi-warning-border); }

.group-detail { display: flex; flex-direction: column; gap: 12px; min-width: 0; }
.detail-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 13px 16px;
  flex-wrap: wrap;
}
.detail-id { display: grid; gap: 3px; min-width: 0; }
.detail-title { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.detail-title h2 { font-size: 16px; font-weight: 700; }

@media (max-width: 1020px) {
  .split-layout { grid-template-columns: minmax(0, 1fr); }
  .group-rail { position: static; max-height: 300px; }
}
</style>
