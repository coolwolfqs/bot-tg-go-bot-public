<script setup>
/*
 * 环形仪表：0–100 百分比 + 中心文字。阈值着色由调用方通过 tone 控制。
 */
import { computed } from 'vue'

const props = defineProps({
  value: { type: [Number, String], default: null },
  tone: { type: String, default: '' }, // '' | ok | warn | danger
  color: { type: String, default: 'var(--vi-brand)' },
  size: { type: Number, default: 56 },
  strokeWidth: { type: Number, default: 6 },
  text: { type: String, default: '' },
  label: { type: String, default: '' },
})

const r = computed(() => (64 - props.strokeWidth) / 2)
const circ = computed(() => 2 * Math.PI * r.value)
const ratio = computed(() => {
  const n = Number(props.value)
  return Number.isFinite(n) ? Math.max(0, Math.min(1, n / 100)) : 0
})
const strokeColor = computed(() => ({
  danger: 'var(--vi-danger)',
  warn: 'var(--vi-warning)',
  ok: 'var(--vi-success)',
}[props.tone] || props.color))
const center = computed(() => props.text || (Number.isFinite(Number(props.value)) ? `${Math.round(Number(props.value))}%` : '—'))
</script>

<template>
  <span
    class="vi-ring"
    :style="{ width: `${size}px`, height: `${size}px` }"
    :role="label ? 'img' : undefined"
    :aria-label="label || undefined"
    :aria-hidden="label ? undefined : 'true'"
  >
    <svg viewBox="0 0 64 64">
      <circle class="trk" cx="32" cy="32" :r="r" :stroke-width="strokeWidth" />
      <circle
        class="val"
        cx="32"
        cy="32"
        :r="r"
        :stroke-width="strokeWidth"
        :stroke="strokeColor"
        :stroke-dasharray="circ"
        :stroke-dashoffset="circ * (1 - ratio)"
      />
    </svg>
    <b>{{ center }}</b>
  </span>
</template>

<style scoped>
.vi-ring { position: relative; display: inline-grid; place-items: center; flex: none; }
.vi-ring svg { width: 100%; height: 100%; transform: rotate(-90deg); overflow: visible; display: block; }
.trk { fill: none; stroke: var(--vi-track); }
.val { fill: none; stroke-linecap: round; transition: stroke-dashoffset 420ms cubic-bezier(.22, 1, .36, 1), stroke 200ms ease; }
.vi-ring b {
  position: absolute; inset: 0; display: grid; place-items: center;
  font-size: 11.5px; font-weight: 650; letter-spacing: -.02em; line-height: 1;
  font-variant-numeric: tabular-nums; color: var(--vi-text); pointer-events: none;
}
</style>
