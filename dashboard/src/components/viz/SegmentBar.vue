<script setup>
/*
 * 构成条：一条分段进度条 + 可选图例。segments = [{ key, label, value, color }]。
 * 用于“词库构成 / 动作成败占比 / 群组状态分布”这类整体-部分关系。
 */
import { computed } from 'vue'

const props = defineProps({
  segments: { type: Array, default: () => [] },
  height: { type: Number, default: 6 },
  legend: { type: Boolean, default: false },
  showValue: { type: Boolean, default: true },
})
const sum = computed(() => props.segments.reduce((s, x) => s + (Number(x.value) || 0), 0))
const parts = computed(() => props.segments.filter(s => Number(s.value) > 0))
</script>

<template>
  <div class="vi-segbar">
    <div class="bar" :style="{ height: `${height}px` }" role="img" :aria-label="segments.map(s => `${s.label} ${s.value}`).join('，')">
      <i v-for="s in parts" :key="s.key" :style="{ flexGrow: s.value, background: s.color }" :title="`${s.label} ${s.value}`"></i>
    </div>
    <ul v-if="legend" class="lg">
      <li v-for="s in segments" :key="s.key">
        <i :style="{ background: s.color }"></i>{{ s.label }}
        <b v-if="showValue">{{ s.value }}<em v-if="sum"> · {{ Math.round(((Number(s.value) || 0) / sum) * 100) }}%</em></b>
      </li>
    </ul>
  </div>
</template>

<style scoped>
.vi-segbar { display: grid; gap: 7px; min-width: 0; }
.bar { display: flex; gap: 2px; border-radius: 99px; background: var(--vi-track); overflow: hidden; }
.bar i { display: block; min-width: 3px; height: 100%; transition: flex-grow 320ms ease; }
.lg { display: flex; flex-wrap: wrap; gap: 4px 14px; margin: 0; padding: 0; list-style: none; font-size: 11px; color: var(--vi-text-3); }
.lg li { display: inline-flex; align-items: center; gap: 5px; }
.lg li i { width: 8px; height: 8px; border-radius: 2px; flex: none; }
.lg b { font: 600 11px var(--vi-font-num); color: var(--vi-text-2); }
.lg em { font-style: normal; font-weight: 500; color: var(--vi-text-3); }
</style>
