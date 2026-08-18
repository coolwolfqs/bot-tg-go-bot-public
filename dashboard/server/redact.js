const telegramToken = /\b(?:bot)?\d{6,15}:[A-Za-z0-9_-]{20,}\b/gi
const bearerToken = /\b(Bearer\s+)[A-Za-z0-9._~+\/-]{16,}/gi
const namedSecret = /\b((?:BOT_TOKEN|API_KEY|DASHBOARD_AUTH_TOKEN)\s*[=:]\s*)[^\s"']+/gi

export function redactLog(value) {
  return String(value || '')
    .replace(telegramToken, '[REDACTED_TELEGRAM_TOKEN]')
    .replace(bearerToken, '$1[REDACTED]')
    .replace(namedSecret, '$1[REDACTED]')
}

export function redactLogLines(lines) {
  return lines.map(redactLog)
}
