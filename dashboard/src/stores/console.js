import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { api } from '../api'
import { createRequestGuard } from '../composables/useRequestGuard'

export const useConsoleStore = defineStore('console', () => {
  const online = ref(false)
  const botUnhealthy = ref(false)
  const version = ref('')
  const botVersion = ref('')
  const overview = ref({})
  const runtime = ref({})
  const model = ref({})
  const activeGroupId = ref(null)
  const agentDrawerOpen = ref(false)
  const refreshNonce = ref(0)

  const shellRequest = createRequestGuard()

  const metrics = computed(() => runtime.value?.metrics || {})
  const degraded = computed(() => !!metrics.value.degraded)
  const modelProfile = computed(() => model.value?.data || model.value || {})
  const modelName = computed(() => {
    const channels = Array.isArray(modelProfile.value.channels) ? modelProfile.value.channels : []
    const primary = channels.find(x => x.default) || channels[0]
    return primary?.defaultModel || 'AI Gateway'
  })
  const groups = computed(() => Array.isArray(overview.value?.groups) ? overview.value.groups : [])
  const healthScore = computed(() => (online.value && !degraded.value ? 100 : online.value ? 72 : botUnhealthy.value ? 48 : 0))

  async function loadShell() {
    const request = shellRequest.begin()
    const [o, r, m, h] = await Promise.allSettled([
      api.overview(),
      api.runtime(),
      api.models(),
      api.health(),
    ])
    if (!request.isCurrent()) return
    if (o.status === 'fulfilled') {
      overview.value = o.value || {}
      version.value = o.value?.version || version.value
      botVersion.value = o.value?.botVersion || botVersion.value
      if (!activeGroupId.value && Array.isArray(o.value?.groups) && o.value.groups.length) {
        activeGroupId.value = Number(o.value.groups[0].id)
      }
    }
    // 严格健康判定：仅当 Control API 返回 ok === true 时视为在线
    online.value = h.status === 'fulfilled' && h.value?.ok === true
    const healthCode = h.status === 'rejected' ? h.reason?.response?.data?.code : ''
    botUnhealthy.value = !online.value && healthCode === 'bot_unhealthy'
    if (r.status === 'fulfilled') runtime.value = r.value || {}
    if (m.status === 'fulfilled') model.value = m.value || {}
  }

  function reset() {
    shellRequest.invalidate()
    online.value = false
    botUnhealthy.value = false
    runtime.value = {}
    model.value = {}
    overview.value = {}
    agentDrawerOpen.value = false
  }

  function triggerRefresh() {
    refreshNonce.value += 1
    loadShell()
  }

  function openAgent(chatId = null) {
    if (chatId != null && Number.isFinite(Number(chatId)) && Number(chatId) !== 0) {
      activeGroupId.value = Number(chatId)
    }
    agentDrawerOpen.value = true
  }

  return {
    online,
    botUnhealthy,
    version,
    botVersion,
    overview,
    runtime,
    model,
    activeGroupId,
    agentDrawerOpen,
    refreshNonce,
    metrics,
    degraded,
    modelProfile,
    modelName,
    groups,
    healthScore,
    loadShell,
    reset,
    triggerRefresh,
    openAgent,
  }
})
