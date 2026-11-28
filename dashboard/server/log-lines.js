// /api/logs 的 lines 查询参数解析。
// 背景（A-3 / B-2）：`parseInt('-5')` 为真值，历史实现只做上限截断，负值被原样
// 透传给 journalctl（`-n -5` → invalid option），且非数字输入会静默退化为 200。
// 这里把「类型校验」与「范围夹紧」分开：
//   - 非法类型（非整数文本 / 数组 / 超长）→ null，调用方回 400；
//   - 合法整数但越界 → 夹紧到 [min, max]（不报错，保持旧客户端的容错性）。
export const LOG_LINES_MIN = 1
export const LOG_LINES_MAX = 2000
export const LOG_LINES_DEFAULT = 200

export function parseLogLines(value, { min = LOG_LINES_MIN, max = LOG_LINES_MAX, fallback = LOG_LINES_DEFAULT } = {}) {
  // express 的 query 解析对 `?lines=1&lines=2` 会给出数组：只接受单一取值。
  if (Array.isArray(value)) {
    if (value.length !== 1) return null
    value = value[0]
  }
  if (value === undefined || value === null) return fallback
  const text = String(value).trim()
  if (text === '') return fallback
  if (text.length > 20 || !/^-?\d+$/.test(text)) return null
  const parsed = Number(text)
  if (!Number.isSafeInteger(parsed)) return null
  return Math.min(Math.max(parsed, min), max)
}
