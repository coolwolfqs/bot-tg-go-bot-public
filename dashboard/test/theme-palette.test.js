import assert from 'node:assert/strict'
import test from 'node:test'
import { defaultThemePalette, themePalettes } from '../src/data/theme-palettes.js'

test('keeps Telegram as the primary default and exposes four auxiliary swatches', () => {
  assert.equal(defaultThemePalette, 'telegram')
  assert.deepEqual(themePalettes.map(item => item.id), ['telegram', 'google', 'microsoft'])
  for (const palette of themePalettes) {
    assert.equal(palette.swatches.length, 4)
    assert.ok(palette.swatches.every(color => /^#[0-9A-F]{6}$/i.test(color)))
  }
})
