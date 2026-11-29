<script setup>
/*
 * 堆叠柱状图（按时间桶）：
 *   columns = [{ key, label, sub, parts: { [seriesKey]: number } }]
 *   series  = [{ key, label, color }]  （自下而上堆叠）
 * 悬停显示该桶明细；柱高相对窗口内峰值，0 值保留 2px 基线，保证“无处置”也可读。
 */
import { computed, ref } from 'vue'

const props = defineProps({
  columns: { type: Array, default: () => [] },
  series: { type: Array, default: () => [] },
  height: { type: Number, default: 132 },
  unit: { type: String, default: '' },
})

const hover = ref(null)
const totalOf = col => props.series.reduce((s, x) => s + (Number(col.parts?.[x.key]) || 0), 0)
const peak = computed(() => Math.max(1, ...props.columns.map(totalOf)))
const ticks = computed(() => {
  const p = peak.value
  return p <= 2 ? [p, 0] : [p, Math.round(p / 2), 0]
})
const view = computed(() => props.columns.map((col, i) => {
  const total = totalOf(col)
  return {
    ...col,
    i,
    total,
    pct: (total / peak.value) * 100,
    segs: props.series
      .map(s => ({ ...s, value: Number(col.parts?.[s.key]) || 0 }))
      .filter(s => s.value > 0)
      .map(s => ({ ...s, grow: s.value })),
  }
}))
</script>

<template>
  <div class="vi-cols" :style="{ '--h': `${height}px` }" @pointerleave="hover = null">
    <div class="axis" aria-hidden="true">
      <span v-for="t in ticks" :key="t">{{ t }}</span>
    </div>
    <div class="plot-wrap">
      <div class="plot-area">
        <i
          v-for="t in ticks"
          :key="`g${t}`"
          class="grid"
          :class="{ base: t === 0 }"
          :style="{ bottom: `${(t / peak) * 100}%` }"
        ></i>
        <div
          v-for="c in view"
          :key="c.key ?? c.i"
          class="col"
          :class="{ on: hover === c.i, off: hover != null && hover !== c.i }"
          @pointerenter="hover = c.i"
        >
          <div v-if="hover === c.i" class="tip" :class="{ right: c.i >= view.length - 2 }">
            <div class="tip-t">{{ c.label }}<em v-if="c.sub"> · {{ c.sub }}</em></div>
            <div v-for="s in series" :key="s.key" class="tip-r">
              <i :style="{ background: s.color }"></i><span>{{ s.label }}</span><b>{{ c.parts?.[s.key] || 0 }}</b>
            </div>
          </div>
          <div class="stack" :style="{ height: `${Math.max(c.total ? 4 : 0, c.pct)}%` }">
            <span v-if="!c.total" class="zero"></span>
            <span
              v-for="s in c.segs"
              :key="s.key"
              class="seg"
              :style="{ flexGrow: s.grow, background: s.color }"
            ></span>
          </div>
        </div>
      </div>
      <div class="plot-labels">
        <div v-for="c in view" :key="`lbl-${c.key ?? c.i}`" class="col-lbl" :class="{ on: hover === c.i }">
          <b class="val">{{ c.total }}</b>
          <time>{{ c.label }}</time>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.vi-cols { display: grid; grid-template-columns: 28px minmax(0, 1fr); gap: 8px; align-items: start; }
.axis {
  height: var(--h);
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  text-align: right;
  font: 10px/1 var(--vi-font-num);
  color: var(--vi-text-3);
}
.plot-wrap { display: grid; gap: 6px; min-width: 0; }
.plot-area {
  position: relative;
  height: var(--h);
  display: flex;
  align-items: stretch;
  gap: clamp(4px, 1.8%, 20px);
}
.grid {
  position: absolute;
  left: 0;
  right: 0;
  border-top: 1px dashed var(--vi-border);
  pointer-events: none;
}
.grid.base { border-top-style: solid; border-top-color: var(--vi-border-strong); opacity: .45; }
.col {
  position: relative;
  flex: 1 1 0;
  min-width: 0;
  display: flex;
  flex-direction: column;
  justify-content: flex-end;
  align-items: center;
  height: 100%;
  transition: opacity 140ms ease;
}
.col.off { opacity: .45; }
.stack {
  width: min(100%, 40px);
  display: flex;
  flex-direction: column-reverse;
  gap: 1.5px;
  border-radius: 5px 5px 2px 2px;
  overflow: hidden;
  transition: height 360ms cubic-bezier(.22, 1, .36, 1);
}
.seg { display: block; min-height: 3px; }
.zero { display: block; height: 2px; background: var(--vi-border-strong); border-radius: 2px; }
.col.on .stack { filter: saturate(1.15) brightness(1.04); }

.plot-labels {
  display: flex;
  gap: clamp(4px, 1.8%, 20px);
}
.col-lbl {
  flex: 1 1 0;
  min-width: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 3px;
}
.val { font: 650 11px/1.1 var(--vi-font-num); color: var(--vi-text-2); font-variant-numeric: tabular-nums; }
.col-lbl.on .val { color: var(--vi-text); }
time { font: 10px/1.1 var(--vi-font-num); color: var(--vi-text-3); white-space: nowrap; font-variant-numeric: tabular-nums; }

.tip {
  position: absolute; z-index: 5; bottom: calc(100% + 8px); left: 50%; transform: translateX(-50%);
  min-width: 132px; padding: 7px 10px; border-radius: 8px;
  background: var(--vi-surface-glass); border: 1px solid var(--vi-border-strong);
  box-shadow: var(--vi-shadow-3); backdrop-filter: blur(10px);
  font-size: 11px; pointer-events: none; white-space: nowrap;
}
.tip.right { left: auto; right: -4px; transform: none; }
.tip-t { color: var(--vi-text-3); padding-bottom: 4px; margin-bottom: 4px; border-bottom: 1px solid var(--vi-border); }
.tip-t em { font-style: normal; }
.tip-r { display: flex; align-items: center; gap: 6px; margin-top: 2px; color: var(--vi-text-2); }
.tip-r i { width: 8px; height: 8px; border-radius: 2px; flex: none; }
.tip-r b { margin-left: auto; padding-left: 12px; color: var(--vi-text); font-family: var(--vi-font-num); }
</style>
