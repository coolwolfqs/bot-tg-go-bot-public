<script setup>
/*
 * SVG 环形占比图：segments = [{ key, label, value, color }]。
 * 悬停某一段时中心显示该段数值/占比；无数据时显示空轨道，不伪造分布。
 */
import { computed, ref } from 'vue'

const props = defineProps({
  segments: { type: Array, default: () => [] },
  size: { type: Number, default: 124 },
  thickness: { type: Number, default: 13 },
  centerLabel: { type: String, default: '' },
  total: { type: Number, default: null },
})

const hover = ref(null)
const R = computed(() => (100 - props.thickness) / 2)
const circ = computed(() => 2 * Math.PI * R.value)
const sum = computed(() => props.total ?? props.segments.reduce((s, x) => s + (Number(x.value) || 0), 0))
const GAP = 1.6 // 段间留白（弧长单位）
const arcs = computed(() => {
  if (!sum.value) return []
  let offset = 0
  return props.segments
    .filter(s => Number(s.value) > 0)
    .map(s => {
      const len = (Number(s.value) / sum.value) * circ.value
      const arc = { ...s, len: Math.max(0.5, len - GAP), offset }
      offset += len
      return arc
    })
})
const active = computed(() => props.segments.find(s => s.key === hover.value) || null)
const centerValue = computed(() => (active.value ? active.value.value : sum.value))
const centerText = computed(() => {
  if (!active.value) return props.centerLabel
  const pct = sum.value ? Math.round((active.value.value / sum.value) * 100) : 0
  return `${active.value.label} · ${pct}%`
})
</script>

<template>
  <div class="vi-donut" :style="{ width: `${size}px`, height: `${size}px` }" role="img" :aria-label="`${centerLabel} ${sum}`">
    <svg viewBox="0 0 100 100">
      <circle class="trk" cx="50" cy="50" :r="R" :stroke-width="thickness" />
      <circle
        v-for="a in arcs"
        :key="a.key"
        class="seg"
        :class="{ dim: hover && hover !== a.key }"
        cx="50" cy="50" :r="R"
        :stroke-width="hover === a.key ? thickness + 2.5 : thickness"
        :stroke="a.color"
        :stroke-dasharray="`${a.len} ${circ - a.len}`"
        :stroke-dashoffset="-a.offset"
        @pointerenter="hover = a.key"
        @pointerleave="hover = null"
      />
    </svg>
    <div class="mid">
      <b>{{ centerValue }}</b>
      <small>{{ centerText }}</small>
    </div>
  </div>
</template>

<style scoped>
.vi-donut { position: relative; flex: none; }
.vi-donut svg { width: 100%; height: 100%; transform: rotate(-90deg); overflow: visible; }
.trk { fill: none; stroke: var(--vi-track); }
.seg { fill: none; stroke-linecap: butt; cursor: default; transition: stroke-width 140ms ease, opacity 140ms ease; }
.seg.dim { opacity: .35; }
.mid { position: absolute; inset: 0; display: grid; place-content: center; text-align: center; pointer-events: none; }
.mid b { font-size: 24px; line-height: 1.05; font-weight: 700; letter-spacing: -.03em; font-variant-numeric: tabular-nums; color: var(--vi-text); }
.mid small { margin-top: 2px; font-size: 10.5px; color: var(--vi-text-3); white-space: nowrap; }
</style>
