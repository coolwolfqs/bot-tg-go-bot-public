function unquote(value) {
  const trimmed = String(value || '').trim()
  if (trimmed.length >= 2 && ((trimmed.startsWith('"') && trimmed.endsWith('"')) || (trimmed.startsWith("'") && trimmed.endsWith("'")))) {
    return trimmed.slice(1, -1)
  }
  return trimmed
}

function splitWords(value) {
  return String(value || '').match(/"[^"]*"|'[^']*'|\S+/g) || []
}

export function parseEnvironmentFile(raw) {
  const env = {}
  for (const sourceLine of String(raw || '').split('\n')) {
    const line = sourceLine.trim()
    if (!line || line.startsWith('#')) continue
    const match = line.match(/^(?:export\s+)?([A-Z_][A-Z0-9_]*)=(.*)$/)
    if (match) env[match[1]] = unquote(match[2])
  }
  return env
}

export function parseServiceEnvironment(raw, readEnvironmentFile) {
  const env = {}
  const environmentFiles = []
  for (const sourceLine of String(raw || '').split('\n')) {
    const line = sourceLine.trim()
    const fileMatch = line.match(/^EnvironmentFile=(.*)$/)
    if (fileMatch) {
      for (const word of splitWords(fileMatch[1])) {
        const value = unquote(word)
        if (!value) continue
        environmentFiles.push(value.startsWith('-') ? value.slice(1) : value)
      }
    }
  }
  for (const file of environmentFiles) {
    try { Object.assign(env, parseEnvironmentFile(readEnvironmentFile(file))) } catch {}
  }
  for (const sourceLine of String(raw || '').split('\n')) {
    const line = sourceLine.trim()
    const match = line.match(/^Environment=([A-Z_][A-Z0-9_]*)=(.*)$/)
    if (match) env[match[1]] = unquote(match[2])
  }
  return env
}
