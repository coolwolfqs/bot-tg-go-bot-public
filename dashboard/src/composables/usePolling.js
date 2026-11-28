import { onActivated, onDeactivated, onMounted, onUnmounted, ref } from 'vue'

export function usePolling(task, intervalMs, { immediate = true } = {}) {
  const active = ref(true)
  const running = ref(false)
  let timer = 0

  async function run() {
    if (!active.value || document.hidden || running.value) return
    running.value = true
    try { await task() } finally { running.value = false }
  }
  function schedule() {
    clearInterval(timer)
    timer = window.setInterval(run, intervalMs)
  }
  function handleVisibility() { if (!document.hidden) run() }
  function start() { active.value = true; schedule(); if (immediate) run() }
  function stop() { active.value = false; clearInterval(timer) }

  onMounted(() => { document.addEventListener('visibilitychange', handleVisibility); start() })
  onUnmounted(() => { document.removeEventListener('visibilitychange', handleVisibility); stop() })
  onActivated(start)
  onDeactivated(stop)
  return { run, running, start, stop }
}
