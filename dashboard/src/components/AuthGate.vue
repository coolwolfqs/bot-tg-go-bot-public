<template>
  <div v-if="checking" class="auth-gate">
    <div class="auth-card" role="status" aria-live="polite">
      <BrandMark :size="40" />
      <h2>群管控制台</h2>
      <p>正在确认管理会话…</p>
      <div class="auth-loading"><span class="spinner"></span><span>连接控制面</span></div>
    </div>
  </div>

  <div v-else class="auth-gate">
    <form class="auth-card" @submit.prevent="submit">
      <BrandMark :size="40" />
      <h2>群管控制台</h2>
      <p>请输入部署管理员令牌以进入值守工作台</p>
      <el-input v-model="token" type="password" show-password placeholder="管理令牌" aria-label="管理令牌" @keyup.enter="submit" />
      <el-button type="primary" :loading="loading" native-type="submit" @click="submit">登录</el-button>
      <small v-if="error" role="alert">{{ error }}</small>
      <span class="auth-hint">本地开发：DASHBOARD_ALLOW_INSECURE_LOCAL=1 + local-dev-token</span>
    </form>
  </div>
</template>

<script setup>
import { ref } from 'vue'
import BrandMark from './BrandMark.vue'

defineProps({
  checking: { type: Boolean, default: false },
  loading: { type: Boolean, default: false },
  error: { type: String, default: '' },
})
const emit = defineEmits(['login'])
const token = ref('')

function submit() {
  if (!token.value.trim()) return
  const val = token.value
  token.value = ''
  emit('login', val)
}
</script>
