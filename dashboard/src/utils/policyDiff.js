export function policyDiff(base, value) {
  const out = {}
  for (const key of Object.keys(value || {})) {
    const next = value[key]
    const prev = base?.[key]
    if (next && typeof next === 'object' && !Array.isArray(next)) {
      const nested = policyDiff(prev || {}, next)
      if (Object.keys(nested).length) out[key] = nested
    } else if (next !== prev) {
      out[key] = next
    }
  }
  return out
}

export function countDiffFields(diffObj) {
  let count = 0
  for (const val of Object.values(diffObj || {})) {
    if (val && typeof val === 'object' && !Array.isArray(val)) count += countDiffFields(val)
    else count += 1
  }
  return count
}
