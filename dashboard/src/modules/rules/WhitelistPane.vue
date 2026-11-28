<template>
  <div class="whitelist-pane">
    <section class="card">
      <div class="card-head">
        <div class="section-heading">
          <span class="section-icon"><el-icon><Plus /></el-icon></span>
          <div>
            <b>添加手工白名单</b>
            <small>群聊发言与申诉完全旁路审核链；托管群管理员由机器人每周自动同步。</small>
          </div>
        </div>
        <el-tag effect="plain" size="small">即时生效</el-tag>
      </div>

      <div class="card-body">
        <div class="vi-form-grid manual-fields">
          <div class="form-field">
            <label class="field-label" for="whitelist-user-id">Telegram 用户 ID <span>必填</span></label>
            <el-input id="whitelist-user-id" v-model="form.userId" size="large" placeholder="例如 123456789" clearable @keyup.enter="add">
              <template #prefix><span class="muted">ID</span></template>
            </el-input>
            <p class="field-help">可在 Telegram 用户信息或 /id 命令中查看。</p>
          </div>

          <div class="form-field">
            <label class="field-label" for="whitelist-name">姓名 <small>可选</small></label>
            <el-input id="whitelist-name" v-model="form.name" size="large" placeholder="例如 张三" clearable @keyup.enter="add" />
          </div>

          <div class="form-field">
            <label class="field-label" for="whitelist-username">用户名 <small>可选</small></label>
            <el-input id="whitelist-username" v-model="form.username" size="large" placeholder="不含 @" clearable @keyup.enter="add">
              <template #prefix><span class="muted">@</span></template>
            </el-input>
          </div>

          <div class="form-field manual-action-field">
            <span class="field-label" aria-hidden="true">操作</span>
            <el-button class="add-button" type="primary" size="large" :loading="saving" @click="add"><el-icon><Plus /></el-icon>加入白名单</el-button>
          </div>
        </div>
      </div>
    </section>

    <section class="card table-card">
      <div class="card-head">
        <div class="section-heading">
          <span class="section-icon"><el-icon><List /></el-icon></span>
          <div>
            <b>当前白名单</b>
            <small>统一查看手工豁免与自动维护的群管理员。</small>
          </div>
        </div>
        <div class="head-actions">
          <span class="summary-bar">
            <span class="summary-total">{{ entries.length }} 人</span>
            <SegmentBar v-if="entries.length" class="wl-mini-seg" :segments="sourceSegments" :height="6" />
            <span class="summary-pill warn"><i></i>手工 {{ manualCount }}</span>
            <span class="summary-pill ok"><i></i>自动 {{ autoCount }}</span>
          </span>
          <el-button size="small" text :loading="loading" @click="load"><el-icon><Refresh /></el-icon>刷新</el-button>
        </div>
      </div>

      <StateBlock v-if="loading && !entries.length" state="loading" title="正在读取白名单" :rows="4" />
      <StateBlock v-else-if="loadError" state="error" :text="loadError" @retry="load" />
      <StateBlock v-else-if="!entries.length" state="empty" title="暂无白名单条目" text="下一次管理员扫描后会自动出现，也可以先手工添加。" />

      <template v-else>
        <div class="vi-table-scroll desktop-table-shell">
          <el-table class="vi-table" :data="entries" size="small">
            <el-table-column prop="userId" label="用户 ID" width="122">
              <template #default="{ row }"><span class="vi-mono muted">{{ row.userId }}</span></template>
            </el-table-column>
            <el-table-column label="身份" min-width="150">
              <template #default="{ row }">
                <div class="identity"><b>{{ row.name || '未命名用户' }}</b><small v-if="row.username">@{{ row.username }}</small></div>
              </template>
            </el-table-column>
            <el-table-column label="来源" width="144">
              <template #default="{ row }">
                <div class="source-tags">
                  <span v-if="row.manual" class="vi-status-pill is-warning"><i aria-hidden="true"></i>手工</span>
                  <span v-if="row.adminGroups?.length" class="vi-status-pill is-success"><i aria-hidden="true"></i>管理员 {{ row.adminGroups.length }} 群</span>
                </div>
              </template>
            </el-table-column>
            <el-table-column label="管理员群组" min-width="200">
              <template #default="{ row }">
                <div v-if="row.adminGroups?.length" class="group-pills">
                  <span v-for="gid in row.adminGroups.slice(0, 4)" :key="gid" class="code-pill">{{ gid }}</span>
                  <span v-if="row.adminGroups.length > 4" class="code-pill" :title="row.adminGroups.join('、')">+{{ row.adminGroups.length - 4 }} 群</span>
                </div>
                <span v-else class="muted">—</span>
              </template>
            </el-table-column>
            <el-table-column label="更新于" width="154">
              <template #default="{ row }"><span class="muted vi-mono">{{ formatTime(row.updatedAt) }}</span></template>
            </el-table-column>
            <el-table-column label="操作" width="96" align="center" fixed="right">
              <template #default="{ row }">
                <button
                  v-if="row.manual"
                  type="button"
                  class="vi-icon-danger-btn"
                  title="移除手工白名单"
                  aria-label="移除手工白名单"
                  :disabled="saving"
                  @click="remove(row.userId)"
                >
                  <el-icon><Delete /></el-icon>
                </button>
                <span v-else class="auto-badge">自动维护</span>
              </template>
            </el-table-column>
          </el-table>
        </div>

        <div class="mobile-cards">
          <article v-for="entry in entries" :key="entry.userId" class="mobile-data-card">
            <div class="mobile-card-head">
              <div class="identity"><b>{{ entry.name || '未命名用户' }}</b><small v-if="entry.username">@{{ entry.username }}</small></div>
              <span class="vi-mono muted">{{ entry.userId }}</span>
            </div>
            <div class="mobile-field">
              <span>来源</span>
              <div class="source-tags">
                <el-tag v-if="entry.manual" size="small" type="warning">手工</el-tag>
                <el-tag v-if="entry.adminGroups?.length" size="small" type="success">管理员 {{ entry.adminGroups.length }} 群</el-tag>
              </div>
            </div>
            <div class="mobile-field"><span>更新于</span><small class="muted vi-mono">{{ formatTime(entry.updatedAt) }}</small></div>
            <div class="mobile-card-actions">
              <el-button v-if="entry.manual" text type="danger" size="small" :loading="saving" @click="remove(entry.userId)">移除手工白名单</el-button>
              <span v-else class="muted">自动维护</span>
            </div>
          </article>
        </div>
      </template>
    </section>
  </div>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Delete, List, Plus, Refresh } from '@element-plus/icons-vue'
import { api } from '../../api'
import StateBlock from '../../components/StateBlock.vue'
import SegmentBar from '../../components/viz/SegmentBar.vue'
import { useRequestGuard } from '../../composables/useRequestGuard'

const entries = ref([])
const loading = ref(false)
const saving = ref(false)
const loadError = ref('')
const whitelistRequest = useRequestGuard()
const form = ref({ userId: '', name: '', username: '' })

const manualCount = computed(() => entries.value.filter(item => item.manual).length)
const autoCount = computed(() => entries.value.filter(item => item.adminGroups?.length).length)
const bothCount = computed(() => entries.value.filter(item => item.manual && item.adminGroups?.length).length)
const sourceSegments = computed(() => [
  { key: 'auto', label: '自动管理员', value: Math.max(0, autoCount.value - bothCount.value), color: 'var(--vi-success)' },
  { key: 'both', label: '双重来源', value: bothCount.value, color: 'var(--vi-brand)' },
  { key: 'manual', label: '手工豁免', value: Math.max(0, manualCount.value - bothCount.value), color: 'var(--vi-warning)' },
])

function formatTime(value) {
  if (!value) return '—'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString('zh-CN', { hour12: false })
}

async function load() {
  const req = whitelistRequest.begin()
  loading.value = true
  try {
    const payload = await api.whitelist()
    if (req.isCurrent()) { entries.value = payload.entries || []; loadError.value = '' }
  } catch (e) {
    if (req.isCurrent()) { loadError.value = e.response?.data?.error || '白名单读取失败'; ElMessage.error(loadError.value) }
  } finally {
    if (req.isCurrent()) loading.value = false
  }
}

async function add() {
  const userId = Number(String(form.value.userId).trim())
  if (!Number.isInteger(userId) || userId <= 0) return ElMessage.warning('请输入正整数 Telegram 用户 ID')
  if (entries.value.some(item => Number(item.userId) === userId && item.manual)) return ElMessage.info('该用户已在手工白名单中')
  saving.value = true
  try {
    await api.saveWhitelist({ add: [{ userId, name: form.value.name, username: form.value.username }], note: `手工加入白名单 ${userId}` })
    form.value = { userId: '', name: '', username: '' }
    ElMessage.success('已加入白名单')
    await load()
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '白名单保存失败')
  } finally {
    saving.value = false
  }
}

async function remove(userId) {
  try {
    await ElMessageBox.confirm(`确认移除用户 ${userId} 的手工白名单？如其仍是群管理员，自动保护仍保留。`, '移除白名单', { type: 'warning' })
  } catch { return }
  saving.value = true
  try {
    await api.saveWhitelist({ remove: [userId], note: `移除手工白名单 ${userId}` })
    ElMessage.success('已移除手工白名单')
    await load()
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '白名单保存失败')
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<style scoped>
.whitelist-pane { display: grid; gap: 14px; }
.manual-fields { grid-template-columns: minmax(0, 1.3fr) minmax(0, .9fr) minmax(0, .9fr) minmax(150px, auto); align-items: start; }
.manual-action-field { display: grid; }
.add-button { width: 100%; }
.table-card { overflow: hidden; }
.wl-mini-seg { width: 88px; }
.source-tags, .group-pills, .entry-control { display: flex; align-items: center; gap: 5px; flex-wrap: wrap; }
.auto-badge { font-size: 11.5px; color: var(--vi-text-3); }
@media (max-width: 1050px) { .manual-fields { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
@media (max-width: 600px) { .manual-fields { grid-template-columns: minmax(0, 1fr); } }
</style>
