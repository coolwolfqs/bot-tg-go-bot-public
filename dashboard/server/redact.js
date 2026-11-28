const telegramToken = /\b(?:bot)?\d{6,15}:[A-Za-z0-9_-]{20,}\b/gi
const bearerToken = /\b(Bearer\s+)[A-Za-z0-9._~+\/-]{16,}/gi
const namedSecret = /\b((?:BOT_TOKEN|API_KEY|DASHBOARD_AUTH_TOKEN|CONTROL_API_TOKEN|OPENAI_API_KEY|ANTHROPIC_API_KEY)\s*[=:]\s*)[^\s"']+/gi
const openAIKey = /\bsk-[A-Za-z0-9_-]{16,}\b/g
const jwt = /\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b/g
const jsonSecret = /("(?:api[_-]?key|access[_-]?token|refresh[_-]?token|client[_-]?secret|password)"\s*:\s*")[^"]*(")/gi

export function redactLog(value) {
  return String(value || '')
    .replace(telegramToken, '[REDACTED_TELEGRAM_TOKEN]')
    .replace(bearerToken, '$1[REDACTED]')
    .replace(namedSecret, '$1[REDACTED]')
    .replace(openAIKey, '[REDACTED_API_KEY]')
    .replace(jwt, '[REDACTED_TOKEN]')
    .replace(jsonSecret, '$1[REDACTED_API_KEY]$2')
}

export function redactLogLines(lines) {
  return lines.map(redactLog)
}
