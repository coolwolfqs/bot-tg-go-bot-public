// 统一主干 BFF 策略校验扩展：支持投票证据门槛 vote_evidence_floor（50-100）。
export function validateExtraSettings(s, range) {
  const p = s?.punishment || {}
  if (p.vote_evidence_floor != null) range(p.vote_evidence_floor, 50, 100, '投票证据门槛')
}
