<template>
  <div class="content-pane">
    <StateBlock v-if="loading" state="loading" compact title="正在读取消息与内容规则" :rows="3" />
    <StateBlock v-else-if="error" state="error" compact :text="error" @retry="load" />
    <template v-else>
      <!-- 欢迎与欢送消息 -->
      <section class="card">
        <div class="card-head">
          <div>
            <b>欢迎与欢送消息</b>
            <small class="muted"> · 支持 <code>{name}</code> <code>{id}</code> <code>{groups}</code></small>
          </div>
          <el-button size="small" type="primary" :loading="savingMsg" @click="saveMessages"><el-icon><Upload /></el-icon>保存消息</el-button>
        </div>
        <div class="card-body form-two">
          <div class="msg-box">
            <div class="msg-head"><b>欢迎消息</b><el-switch v-model="messages.welcome.enabled" size="small" /></div>
            <el-input v-model="messages.welcome.text" type="textarea" :rows="5" maxlength="4000" show-word-limit placeholder="新成员入群后的欢迎语" />
          </div>
          <div class="msg-box">
            <div class="msg-head"><b>欢送消息</b><el-switch v-model="messages.goodbye.enabled" size="small" /></div>
            <el-input v-model="messages.goodbye.text" type="textarea" :rows="5" maxlength="4000" show-word-limit placeholder="成员退群时的提示（默认关闭）" />
          </div>
        </div>
      </section>

      <!-- 消息类型锁、群规与自定义过滤器 -->
      <section class="card">
        <div class="card-head">
          <div>
            <b>内容限制与自定义过滤</b>
            <small class="muted"> · 按消息类型拦截、/rules 群规文本与本群特例过滤词</small>
          </div>
          <el-button size="small" type="primary" :loading="savingCtrl" @click="saveControls"><el-icon><Upload /></el-icon>保存内容规则</el-button>
        </div>
        <div class="card-body ctrl-body">
          <div>
            <span class="sub-label">禁止发送的消息类型</span>
            <div class="lock-grid">
              <el-checkbox v-for="x in lockOptions" :key="x.key" v-model="controls.locks[x.key]">{{ x.name }}</el-checkbox>
            </div>
          </div>

          <div>
            <span class="sub-label">群规文本（/rules 展示）</span>
            <el-input v-model="controls.rules.text" type="textarea" :rows="3" maxlength="10000" show-word-limit placeholder="输入本群规则说明" />
          </div>

          <div>
            <div class="sub-head">
              <span class="sub-label">本群自定义过滤器</span>
              <el-button size="small" text type="primary" @click="addFilter"><el-icon><Plus /></el-icon>新增过滤项</el-button>
            </div>
            <div v-if="controls.filters.length" class="filters-table">
              <div class="filter-head filter-line">
                <span>匹配文本</span>
                <span>分类标签</span>
                <span class="filter-head-op">操作</span>
              </div>
              <div v-for="(f, i) in controls.filters" :key="i" class="filter-line">
                <input
                  v-model="f.pattern"
                  type="text"
                  class="vi-inline-input"
                  :class="{ 'is-empty': !String(f.pattern || '').trim() }"
                  placeholder="输入匹配文本…"
                />
                <input
                  v-model="f.category"
                  type="text"
                  class="vi-inline-input filter-cat-input"
                  placeholder="分类标签（如 custom）"
                />
                <button type="button" class="vi-icon-danger-btn" title="删除过滤项" aria-label="删除过滤项" @click="controls.filters.splice(i, 1)">
                  <el-icon><Delete /></el-icon>
                </button>
              </div>
            </div>
            <p v-else class="muted">暂无本群专属过滤器，默认使用全局词表。</p>
          </div>
        </div>
      </section>
    </template>
  </div>
</template>

<script setup>
import { nextTick, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { Delete, Plus, Upload } from '@element-plus/icons-vue'
import { api } from '../../api'
import StateBlock from '../../components/StateBlock.vue'
import { useRequestGuard } from '../../composables/useRequestGuard'

const props = defineProps({
  chatId: { type: [String, Number], required: true },
})

const lockOptions = [
  { key: 'links', name: '链接' },
  { key: 'sticker', name: '贴纸' },
  { key: 'gif', name: 'GIF' },
  { key: 'voice', name: '语音' },
  { key: 'photo', name: '图片' },
  { key: 'video', name: '视频' },
  { key: 'forward', name: '转发' },
]

const messages = ref({ welcome: { enabled: true, text: '' }, goodbye: { enabled: false, text: '' } })
const controls = ref({ captcha: { enabled: true }, antiflood: { enabled: true, messages: 5, seconds: 5 }, rules: { text: '' }, filters: [], locks: {} })
const loading = ref(false)
const savingMsg = ref(false)
const savingCtrl = ref(false)
const error = ref('')
const guard = useRequestGuard()

async function load() {
  const id = String(props.chatId || '')
  if (!id) return
  const req = guard.begin()
  loading.value = true
  try {
    const [m, c] = await Promise.all([api.groupMessages(id), api.groupControls(id)])
    if (!req.isCurrent() || String(props.chatId) !== id) return
    messages.value = {
      welcome: { enabled: true, text: '', ...(m.welcome || {}) },
      goodbye: { enabled: false, text: '', ...(m.goodbye || {}) },
      version: m.version,
    }
    controls.value = {
      captcha: { enabled: true, ...(c.captcha || {}) },
      antiflood: { enabled: true, messages: 5, seconds: 5, ...(c.antiflood || {}) },
      rules: c.rules || { text: '' },
      filters: Array.isArray(c.filters) ? c.filters : [],
      locks: c.locks || {},
      version: c.version,
    }
    error.value = ''
  } catch (e) {
    if (req.isCurrent()) error.value = e.response?.data?.error || '群内容配置读取失败'
  } finally {
    if (req.isCurrent()) loading.value = false
  }
}

async function saveMessages() {
  savingMsg.value = true
  try {
    await api.saveGroupMessages(props.chatId, messages.value)
    ElMessage.success('欢迎/欢送消息已保存')
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '保存失败')
  } finally {
    savingMsg.value = false
  }
}

async function saveControls() {
  savingCtrl.value = true
  try {
    await api.saveGroupControls(props.chatId, controls.value)
    ElMessage.success('内容规则已保存')
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '保存失败')
  } finally {
    savingCtrl.value = false
  }
}

function addFilter() {
  controls.value.filters.push({ pattern: '', category: 'custom' })
  nextTick(() => {
    const inputs = document.querySelectorAll('.filters-table .vi-inline-input.is-empty')
    inputs[inputs.length - 1]?.focus()
  })
}

watch(() => props.chatId, load, { immediate: true })
</script>

<style scoped>
.content-pane { display: grid; gap: 12px; }
.msg-box { display: grid; gap: 8px; }
.msg-head, .sub-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.msg-head b { font-size: 12.5px; color: var(--vi-text); }
.ctrl-body { display: grid; gap: 16px; }
.sub-label { display: block; font-size: 12px; font-weight: 600; color: var(--vi-text-2); margin-bottom: 8px; }
.lock-grid { display: flex; flex-wrap: wrap; gap: 10px 18px; }
.filters-table {
  border: 1px solid var(--vi-border);
  border-radius: 10px;
  overflow: hidden;
  background: var(--vi-surface);
}
.filter-head {
  padding: 7px 12px 7px 14px;
  background: var(--vi-surface-2);
  border-bottom: 1px solid var(--vi-border);
  font-size: 11.5px;
  font-weight: 600;
  color: var(--vi-text-3);
}
.filter-head-op { width: 28px; text-align: center; }
.filters-table > .filter-line:not(.filter-head) {
  padding: 6px 12px 6px 14px;
  border-bottom: 1px solid var(--vi-border-subtle);
  transition: background var(--vi-dur-fast) ease;
}
.filters-table > .filter-line:last-child { border-bottom: none; }
.filters-table > .filter-line:not(.filter-head):hover { background: var(--vi-shell-hover); }
.filter-cat-input { font-weight: 450; color: var(--vi-text-2); }
</style>
