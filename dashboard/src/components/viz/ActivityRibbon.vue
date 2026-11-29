<script setup>
/*
 * 活动时间线带（对齐推理引擎控制台「请求活动」卡片）：
 *   stats:   [{ label, value, tone? }]  最多 3 个紧凑小方格
 *   slots:   [{ key?, label, state, title?, rows?: [{ label, value, color }] }]
 *   states:  [{ key, label, color }]    图例与颜色映射
 *   startLabel / endLabel / footnote
 * 支持悬停任意时间片查看该时段明细，全部由真实采样桶驱动。
 */
import { computed, ref } from 'vue'

const props = defineProps({
  title: { type: String, default: '' },
  subtitle: { type: String, default: '' },
  stats: { type: Array, default: () => [] },
  slots: { type: Array, default: () => [] },
  states: { type: Array, default: () => [] },
  startLabel: { type: String, default: '' },
  endLabel: { type: String, default: '' },
  footnote: { type: String, default: '' },
  ariaLabel: { type: String, default: '活动时间线' },
})

const hoverIdx = ref(null)
const stateColor = computed(() => Object.fromEntries(props.states.map(s => [s.key, s.color])))
const activeSlot = computed(() => (hoverIdx.value != null ? props.slots[hoverIdx.value] || null : null))
const tipPos = computed(() => {
  const n = props.slots.length
  if (hoverIdx.value == null || !n) return 'left: 8px'
  const pct = ((hoverIdx.value + 0.5) / n) * 100
  if (pct > 62) return `right: ${Math.max(0, 100 - pct - 6).toFixed(1)}%`
  return `left: ${Math.max(0, pct - 6).toFixed(1)}%`
})
</script>

<template>
  <div class="vi-ribbon">
    <div v-if="title || subtitle" class="rib-head">
      <h3>{{ title }}</h3>
      <span v-if="subtitle" class="rib-sub">{{ subtitle }}</span>
    </div>

    <div v-if="stats.length" class="rib-stats" :style="{ '--cols': Math.min(3, stats.length) }">
      <div v-for="item in stats" :key="item.label" class="rib-tile" :class="item.tone ? `tone-${item.tone}` : ''">
        <span>{{ item.label }}</span>
        <strong>{{ item.value }}</strong>
      </div>
    </div>

    <div class="rib-bar-wrap" @pointerleave="hoverIdx = null">
      <div v-if="activeSlot" class="rib-tip" :style="tipPos">
        <div class="rib-tip-time">{{ activeSlot.label }}</div>
        <div v-if="activeSlot.rows?.length" class="rib-tip-rows">
          <div v-for="r in activeSlot.rows" :key="r.label" class="rib-tip-row">
            <i :style="{ background: r.color }"></i>
            <span>{{ r.label }}</span>
            <b>{{ r.value }}</b>
          </div>
        </div>
        <div v-else-if="activeSlot.title" class="rib-tip-plain">{{ activeSlot.title }}</div>
      </div>

      <div class="rib-bar" role="img" :aria-label="ariaLabel">
        <span
          v-for="(slot, idx) in slots"
          :key="slot.key ?? idx"
          class="rib-cell"
          :class="{ active: hoverIdx === idx }"
          :style="{ background: stateColor[slot.state] || 'var(--vi-track)' }"
          @pointerenter="hoverIdx = idx"
        ></span>
      </div>

      <div v-if="startLabel || endLabel" class="rib-axis">
        <span>{{ startLabel }}</span>
        <span>{{ endLabel }}</span>
      </div>
    </div>

    <div v-if="states.length" class="rib-legend">
      <span v-for="st in states" :key="st.key">
        <i :style="{ background: st.color }"></i>{{ st.label }}
      </span>
    </div>

    <p v-if="footnote" class="rib-foot">{{ footnote }}</p>
  </div>
</template>

<style scoped>
.vi-ribbon { display: flex; flex-direction: column; gap: 11px; height: 100%; }
.rib-head { display: flex; align-items: baseline; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
.rib-head h3 { margin: 0; font-size: 13.5px; font-weight: 650; letter-spacing: -.015em; color: var(--vi-text); }
.rib-sub { font-size: 11px; color: var(--vi-text-3); font-variant-numeric: tabular-nums; }

.rib-stats { display: grid; grid-template-columns: repeat(var(--cols, 3), minmax(0, 1fr)); gap: 8px; }
.rib-tile {
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px solid var(--vi-border);
  background: var(--vi-surface-2);
  display: grid;
  gap: 3px;
  min-width: 0;
}
.rib-tile span { font-size: 11px; color: var(--vi-text-3); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.rib-tile strong {
  font-size: 17px;
  font-weight: 650;
  line-height: 1.15;
  letter-spacing: -.02em;
  font-variant-numeric: tabular-nums;
  color: var(--vi-text);
  white-space: nowrap;
}
.rib-tile.tone-danger strong { color: var(--vi-danger); }
.rib-tile.tone-warn strong { color: var(--vi-warning); }
.rib-tile.tone-ok strong { color: var(--vi-success); }

.rib-bar-wrap { position: relative; display: grid; gap: 5px; }
.rib-bar {
  display: flex;
  gap: 1.5px;
  height: 16px;
  padding: 2px;
  border-radius: 6px;
  background: var(--vi-surface-2);
  border: 1px solid var(--vi-border);
  overflow: hidden;
}
.rib-cell {
  flex: 1 1 0;
  min-width: 1px;
  height: 100%;
  border-radius: 2px;
  transition: transform 110ms ease, filter 110ms ease;
  cursor: crosshair;
}
.rib-cell.active { transform: scaleY(1.22); filter: brightness(1.12); }
.rib-axis {
  display: flex;
  justify-content: space-between;
  font-family: var(--vi-font-num);
  font-size: 10.5px;
  color: var(--vi-text-3);
  font-variant-numeric: tabular-nums;
}

.rib-tip {
  position: absolute;
  bottom: calc(100% + 8px);
  z-index: 6;
  min-width: 152px;
  padding: 7px 10px;
  border-radius: 8px;
  border: 1px solid var(--vi-border-strong);
  background: var(--vi-surface-glass);
  backdrop-filter: blur(10px);
  box-shadow: var(--vi-shadow-3);
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  pointer-events: none;
  white-space: nowrap;
}
.rib-tip-time { color: var(--vi-text-3); padding-bottom: 4px; margin-bottom: 4px; border-bottom: 1px solid var(--vi-border); font-family: var(--vi-font-num); }
.rib-tip-rows { display: grid; gap: 2px; }
.rib-tip-row { display: flex; align-items: center; gap: 6px; color: var(--vi-text-2); }
.rib-tip-row i { width: 6px; height: 6px; border-radius: 50%; flex: none; }
.rib-tip-row b { margin-left: auto; padding-left: 10px; color: var(--vi-text); font-family: var(--vi-font-num); }
.rib-tip-plain { color: var(--vi-text-2); }

.rib-legend { display: flex; flex-wrap: wrap; gap: 6px 12px; font-size: 11px; color: var(--vi-text-3); }
.rib-legend span { display: inline-flex; align-items: center; gap: 5px; }
.rib-legend i { width: 8px; height: 8px; border-radius: 2px; flex: none; }

.rib-foot { margin: auto 0 0; font-size: 11px; color: var(--vi-text-3); line-height: 1.45; }
</style>
