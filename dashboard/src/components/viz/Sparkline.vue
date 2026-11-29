<script setup>
/*
 * 迷你趋势线（对齐推理引擎控制台 KPI 卡右侧的 spark）。
 * 纯呈现：values 为数值序列；少于 2 个点时画一条虚线占位，不伪造趋势。
 * 颜色取调用方传入的 CSS 颜色（默认跟随卡片强调色 --kpi-accent）。
 */
import { computed } from 'vue'

let uid = 0
const props = defineProps({
  values: { type: Array, default: () => [] },
  color: { type: String, default: 'var(--kpi-accent, var(--vi-brand))' },
  width: { type: Number, default: 92 },
  height: { type: Number, default: 30 },
  fill: { type: Boolean, default: true },
  min: { type: Number, default: null },
  max: { type: Number, default: null },
  label: { type: String, default: '' },
})

const gid = `spark-${++uid}`
const PAD = 3
const nums = computed(() => props.values.map(Number).filter(Number.isFinite))
const lo = computed(() => props.min ?? Math.min(0, ...nums.value))
const hi = computed(() => {
  const peak = props.max ?? Math.max(...nums.value, 0)
  return peak <= lo.value ? lo.value + 1 : peak
})
const pts = computed(() => {
  const n = nums.value.length
  if (n < 2) return []
  const w = props.width - PAD * 2
  const h = props.height - PAD * 2
  return nums.value.map((v, i) => [
    PAD + (w * i) / (n - 1),
    PAD + h * (1 - (v - lo.value) / (hi.value - lo.value)),
  ])
})
const line = computed(() => pts.value.map(([x, y], i) => `${i ? 'L' : 'M'}${x.toFixed(1)},${y.toFixed(1)}`).join(' '))
const area = computed(() => {
  if (!pts.value.length) return ''
  const base = (props.height - PAD).toFixed(1)
  const last = pts.value.at(-1)
  return `${line.value} L${last[0].toFixed(1)},${base} L${pts.value[0][0].toFixed(1)},${base} Z`
})
const tail = computed(() => pts.value.at(-1))
const flatY = props.height / 2 + 4
</script>

<template>
  <svg
    class="vi-spark"
    :width="width"
    :height="height"
    :viewBox="`0 0 ${width} ${height}`"
    :role="label ? 'img' : undefined"
    :aria-label="label || undefined"
    :aria-hidden="label ? undefined : 'true'"
  >
    <defs>
      <linearGradient :id="gid" x1="0" y1="0" x2="0" y2="1">
        <stop offset="0" :stop-color="color" stop-opacity=".32" />
        <stop offset="1" :stop-color="color" stop-opacity="0" />
      </linearGradient>
    </defs>
    <template v-if="pts.length">
      <path v-if="fill" :d="area" :fill="`url(#${gid})`" />
      <path :d="line" fill="none" :stroke="color" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" />
      <circle :cx="tail[0]" :cy="tail[1]" r="3.6" :fill="color" opacity=".22" />
      <circle :cx="tail[0]" :cy="tail[1]" r="2" :fill="color" />
    </template>
    <template v-else>
      <line :x1="PAD" :x2="width - PAD" :y1="flatY" :y2="flatY" :stroke="color" stroke-width="1.4" stroke-dasharray="3 4" opacity=".5" />
      <circle :cx="width - PAD" :cy="flatY" r="2" :fill="color" opacity=".7" />
    </template>
  </svg>
</template>

<style scoped>
.vi-spark { display: block; overflow: visible; flex: none; }
</style>
