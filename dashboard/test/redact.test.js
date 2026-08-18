import assert from 'node:assert/strict'
import test from 'node:test'

import { redactLog } from '../server/redact.js'

test('redacts Telegram, bearer and named credentials from operational logs', () => {
  const tg = ['1234567890', 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghi'].join(':')
  const bearer = ['secret', 'token', 'value', '12345'].join('-')
  const apiKey = ['sk', 'long', 'secret', 'value'].join('-')
  const line = `Post https://api.telegram.org/bot${tg}/getUpdates BOT_TOKEN=${tg} Authorization: Bearer ${bearer} API_KEY=${apiKey}`
  const out = redactLog(line)
  assert.ok(!out.includes(tg))
  assert.ok(!out.includes(bearer))
  assert.ok(!out.includes(apiKey))
  assert.match(out, /REDACTED_TELEGRAM_TOKEN/)
})
