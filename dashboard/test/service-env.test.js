import assert from 'node:assert/strict'
import test from 'node:test'

import { parseEnvironmentFile, parseServiceEnvironment } from '../server/service-env.js'

test('parses systemd environment-file assignments without exposing values', () => {
  const env = parseEnvironmentFile('# comment\nBOT_TOKEN=secret-token\nAPI_BASE="http://127.0.0.1:8081"\nexport AI_MODEL=main')
  assert.deepEqual(env, { BOT_TOKEN: 'secret-token', API_BASE: 'http://127.0.0.1:8081', AI_MODEL: 'main' })
})

test('loads EnvironmentFile values and applies explicit Environment overrides', () => {
  const service = '[Service]\nEnvironmentFile=-/etc/tg-bot-go.env\nEnvironment=CONFIG_PATH=/opt/tg/config.json\nEnvironment=AI_MODEL=override'
  const files = { '/etc/tg-bot-go.env': 'BOT_TOKEN=secret-token\nAI_MODEL=file-model\n' }
  const env = parseServiceEnvironment(service, file => files[file])
  assert.equal(env.BOT_TOKEN, 'secret-token')
  assert.equal(env.AI_MODEL, 'override')
  assert.equal(env.CONFIG_PATH, '/opt/tg/config.json')
})
