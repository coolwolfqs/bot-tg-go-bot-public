<template>
  <div class="card protection-pane">
    <StateBlock v-if="loading" state="loading" compact title="正在读取防护配置" :rows="3" />
    <StateBlock v-else-if="error" state="error" compact :text="error" @retry="load" />
    <template v-else>
      <div class="card-body prot-body">
        <div class="setting-row">
          <div>
            <b>入群验证码</b>
            <p>新成员入群后先禁言，完成算术验证后恢复发言。</p>
          </div>
          <el-switch v-model="controls.captcha.enabled" />
        </div>

        <div class="setting-row">
          <div>
            <b>防刷屏限制</b>
            <p>短时间内连续发送超过阈值消息时自动临时禁言。</p>
          </div>
          <el-switch v-model="controls.antiflood.enabled" />
        </div>

        <div v-if="controls.antiflood.enabled" class="number-grid flood-params">
          <label class="number-field">
            <span>触发消息数</span>
            <el-input-number v-model="controls.antiflood.messages" :min="1" :max="100" />
          </label>
          <label class="number-field">
            <span>时间窗口（秒）</span>
            <el-input-number v-model="controls.antiflood.seconds" :min="1" :max="300" />
          </label>
        </div>

        <div class="cleanup-box" :class="{ warn: !cleanup.ready }">
          <div>
            <b>入群 / 退群系统提示清理</b>
            <p>{{ cleanup.ready ? '机器人具备删除权限，系统提示会在 20 秒后自动清理。' : cleanup.message }}</p>
          </div>
          <el-tag size="small" :type="cleanup.ready ? 'success' : 'warning'" effect="light">
            {{ cleanup.ready ? '可自动清理' : '需检查权限' }}
          </el-tag>
        </div>
      </div>

      <div class="pane-foot">
        <small>保存后立即热重载生效</small>
        <el-button type="primary" :loading="saving" @click="save"><el-icon><Upload /></el-icon>保存防护配置</el-button>
      </div>
    </template>
  </div>
</template>

<script setup>
import { ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { Upload } from '@element-plus/icons-vue'
import { api } from '../../api'
import StateBlock from '../../components/StateBlock.vue'
import { useRequestGuard } from '../../composables/useRequestGuard'

const props = defineProps({
  chatId: { type: [String, Number], required: true },
  cleanup: { type: Object, default: () => ({ ready: false, message: '正在检测权限' }) },
})
const emit = defineEmits(['updated'])

const controls = ref({ captcha: { enabled: true }, antiflood: { enabled: true, messages: 5, seconds: 5 }, rules: { text: '' }, filters: [], locks: {} })
const loading = ref(false)
const saving = ref(false)
const error = ref('')
const guard = useRequestGuard()

async function load() {
  const id = String(props.chatId || '')
  if (!id) return
  const req = guard.begin()
  loading.value = true
  try {
    const data = await api.groupControls(id)
    if (!req.isCurrent() || String(props.chatId) !== id) return
    controls.value = {
      captcha: { enabled: true, ...(data.captcha || {}) },
      antiflood: { enabled: true, messages: 5, seconds: 5, ...(data.antiflood || {}) },
      rules: data.rules || { text: '' },
      filters: Array.isArray(data.filters) ? data.filters : [],
      locks: data.locks || {},
      version: data.version,
    }
    error.value = ''
  } catch (e) {
    if (req.isCurrent()) error.value = e.response?.data?.error || '防护配置读取失败'
  } finally {
    if (req.isCurrent()) loading.value = false
  }
}

async function save() {
  saving.value = true
  try {
    await api.saveGroupControls(props.chatId, controls.value)
    ElMessage.success('防护配置已保存')
    emit('updated', { captcha: !!controls.value.captcha?.enabled })
  } catch (e) {
    ElMessage.error(e.response?.data?.error || '保存失败')
  } finally {
    saving.value = false
  }
}

watch(() => props.chatId, load, { immediate: true })
</script>

<style scoped>
.prot-body { display: grid; gap: 12px; }
.flood-params { padding: 12px; border-radius: 9px; border: 1px dashed var(--vi-border-strong); background: var(--vi-surface-2); }
.cleanup-box {
  display: flex; align-items: center; justify-content: space-between; gap: 12px;
  padding: 11px 13px; border-radius: 9px; border: 1px solid var(--vi-success-border); background: var(--vi-success-bg);
}
.cleanup-box.warn { border-color: var(--vi-warning-border); background: var(--vi-warning-bg); }
.cleanup-box b { display: block; font-size: 12.5px; color: var(--vi-text); }
.cleanup-box p { font-size: 11.5px; color: var(--vi-text-2); margin-top: 2px; }
.pane-foot {
  display: flex; align-items: center; justify-content: space-between; gap: 10px;
  padding: 12px 16px; border-top: 1px solid var(--vi-border); background: var(--vi-surface-2);
}
.pane-foot small { font-size: 11.5px; color: var(--vi-text-3); }
</style>
