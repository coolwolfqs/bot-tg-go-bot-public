import { reactive } from 'vue'

/*
 * 客户端滚动采样缓冲：控制台每次轮询只拿到“此刻”的单点（CPU / 内存 / 网络），
 * 没有历史序列。这里把采样点按 key 存在模块级（跨路由切换保留），供 Sparkline 画趋势。
 * 只在页面打开期间累积，刷新页面后重新开始——不会伪造历史数据。
 */
const store = reactive({})
const MAX = 90

export function pushSample(key, value) {
  const n = Number(value)
  if (!Number.isFinite(n)) return
  const list = (store[key] ||= [])
  list.push(n)
  if (list.length > MAX) list.splice(0, list.length - MAX)
}

export function seriesOf(key) {
  return store[key] || []
}
