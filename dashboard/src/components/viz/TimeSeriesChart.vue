<script setup>
/*
 * Studio 风格交互式折线 / 面积图（对齐推理引擎控制台趋势卡）：
 *   points: [{ label, ...values }]
 *   series: [{ key, label, color, style?: 'solid'|'dashed'|'dotted', area?: boolean }]
 * 特性：
 *   · 可点击图例 Chip 开关序列，悬停时图例实时同步为当前光标读数；
 *   · 虚线水平网格 + 实线基线 + 渐变面积填充 + 可选均值参考线；
 *   · 可选右上角展开/还原按钮，悬停准星 + 磨砂浮层 Tooltip。
 */
import { computed, reactive, ref } from 'vue'

let chartUid = 0
const props = defineProps({
  title: { type: String, default: '' },
  unit: { type: String, default: '' },
  points: { type: Array, default: () => [] },
  series: { type: Array, default: () => [] },
  height: { type: Number, default: 162 },
  expandable: { type: Boolean, default: true },
  showMean: { type: Boolean, default: false },
  emptyText: { type: String, default: '暂无有效采样' },
  ariaLabel: { type: String, default: '' },
  extraTooltip: { type: Function, default: null },
})

const emit = defineEmits(['toggle-expand'])
const expanded = ref(false)
const hoverIdx = ref(null)
const disabled = reactive({})
const idPrefix = `tsc-${++chartUid}`

const W = 560
const H = computed(() => (expanded.value ? Math.max(props.height + 90, 240) : props.height))
const PAD_L = 42
const PAD_R = 10
const PAD_T = 12
const PAD_B = 22

const multi = computed(() => props.series.length > 1)
function toggleSeries(key) {
  if (!multi.value) return
  const activeCount = props.series.filter(s => !disabled[s.key]).length
  if (!disabled[key] && activeCount <= 1) return
  disabled[key] = !disabled[key]
}
function toggleExpand() {
  expanded.value = !expanded.value
  emit('toggle-expand', expanded.value)
}

function fmtVal(v) {
  const n = Number(v)
  if (!Number.isFinite(n)) return '—'
  const text = Number.isInteger(n) ? n.toLocaleString('zh-CN') : n.toFixed(1)
  return props.unit ? `${text} ${props.unit}` : text
}

const activeSeries = computed(() => props.series.filter(s => !disabled[s.key]))

function niceCeil(peak) {
  const safe = Math.max(1, Number(peak) || 0)
  const exp = Math.floor(Math.log10(safe))
  const base = 10 ** exp
  const norm = safe / base
  const step = norm <= 1 ? 1 : norm <= 2 ? 2 : norm <= 2.5 ? 2.5 : norm <= 5 ? 5 : 10
  return Math.max(step * base, safe)
}

const stats = computed(() => {
  let peak = 0
  let anyNonZero = false
  let primarySum = 0
  let primaryCnt = 0
  const p0 = activeSeries.value[0]?.key
  for (const pt of props.points) {
    for (const s of activeSeries.value) {
      const v = Number(pt?.[s.key])
      if (!Number.isFinite(v)) continue
      if (v > peak) peak = v
      if (v !== 0) anyNonZero = true
      if (s.key === p0) {
        primarySum += v
        primaryCnt++
      }
    }
  }
  return {
    peak,
    anyNonZero,
    yMax: niceCeil(peak),
    mean: primaryCnt ? primarySum / primaryCnt : null,
  }
})

function xAt(i) {
  const n = props.points.length
  const span = W - PAD_L - PAD_R
  return n <= 1 ? PAD_L + span / 2 : PAD_L + (span * i) / (n - 1)
}
function yAt(v) {
  const h = H.value - PAD_T - PAD_B
  const ratio = Math.max(0, Math.min(1, (Number(v) || 0) / stats.value.yMax))
  return PAD_T + h * (1 - ratio)
}

const paths = computed(() => {
  if (!props.points.length) return []
  const base = (H.value - PAD_B).toFixed(1)
  return props.series.map((s, idx) => {
    const line = props.points
      .map((p, i) => `${i === 0 ? 'M' : 'L'}${xAt(i).toFixed(1)},${yAt(p[s.key]).toFixed(1)}`)
      .join(' ')
    const area = s.area || idx === 0
      ? `${line} L${xAt(props.points.length - 1).toFixed(1)},${base} L${xAt(0).toFixed(1)},${base} Z`
      : ''
    return { ...s, line, area, gradId: `${idPrefix}-g${idx}` }
  })
})

const ticks = computed(() => {
  const max = stats.value.yMax
  const fracs = expanded.value && max >= 4 ? [0, 0.25, 0.5, 0.75, 1] : max >= 2 ? [0, 0.5, 1] : [0, 1]
  const seen = new Set()
  return fracs
    .map(f => {
      const raw = max * f
      const val = max >= 10 ? Math.round(raw) : Number(raw.toFixed(1))
      return { f, val, y: yAt(raw) }
    })
    .filter(t => (seen.has(t.val) ? false : (seen.add(t.val), true)))
})

const xLabels = computed(() => {
  const n = props.points.length
  if (!n) return []
  const idxs = n <= 2 ? Array.from({ length: n }, (_, i) => i) : [0, Math.floor((n - 1) / 2), n - 1]
  return idxs.map(i => ({
    i,
    x: xAt(i),
    text: props.points[i]?.label || '',
    anchor: i === 0 && n > 2 ? 'start' : i === n - 1 && n > 2 ? 'end' : 'middle',
  }))
})

const hoverSlots = computed(() => {
  const n = props.points.length
  if (!n) return []
  const step = n > 1 ? (W - PAD_L - PAD_R) / (n - 1) : W - PAD_L - PAD_R
  const w = Math.max(6, step)
  return props.points.map((_, i) => ({ i, x: Math.max(PAD_L, xAt(i) - w / 2), w }))
})

const hovered = computed(() => (hoverIdx.value != null ? props.points[hoverIdx.value] || null : null))
const hoverX = computed(() => (hovered.value ? xAt(hoverIdx.value) : null))
const tipStyle = computed(() => {
  if (hoverX.value == null) return {}
  const pct = (hoverX.value / W) * 100
  return pct > 56 ? { right: `${Math.max(2, 100 - pct + 2).toFixed(1)}%` } : { left: `${Math.min(64, pct + 2).toFixed(1)}%` }
})

const meanLineY = computed(() => {
  if (!props.showMean || !stats.value.anyNonZero || !stats.value.mean) return null
  const y = yAt(stats.value.mean)
  if (y < PAD_T + 10 || y > H.value - PAD_B - 10) return null
  return y
})

const latestPoint = computed(() => props.points.at(-1) || null)
function readingFor(s) {
  const src = hovered.value || latestPoint.value
  return src ? fmtVal(src[s.key]) : '—'
}
function extraRows() {
  if (!hovered.value || !props.extraTooltip) return []
  return props.extraTooltip(hovered.value) || []
}
</script>

<template>
  <article class="tsc-card" :class="{ 'is-expanded': expanded }">
    <div class="tsc-head" @dblclick="expandable && toggleExpand()">
      <h3 v-if="title">{{ title }}</h3>
      <div class="tsc-head-r">
        <span class="tsc-summary">
          {{ points.length ? `峰值 ${fmtVal(stats.peak)}` : '无有效采样' }}
        </span>
        <button
          v-if="expandable"
          type="button"
          class="tsc-expand"
          :title="expanded ? '还原图表' : '放大图表（也可双击标题）'"
          :aria-label="expanded ? `还原${title}图表` : `放大${title}图表`"
          @click="toggleExpand"
        >
          <svg viewBox="0 0 16 16" width="12" height="12" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
            <template v-if="expanded">
              <path d="M6 2v4H2M10 14v-4h4M14 6h-4V2M2 10h4v4" />
            </template>
            <template v-else>
              <path d="M10 2h4v4M6 14H2v-4M14 2l-4.5 4.5M2 14l4.5-4.5" />
            </template>
          </svg>
        </button>
      </div>
    </div>

    <div class="tsc-legend">
      <button
        v-for="s in series"
        :key="s.key"
        type="button"
        class="tsc-chip"
        :class="{ 'is-static': !multi, 'is-inspecting': hovered && !disabled[s.key] }"
        :aria-pressed="multi ? String(!disabled[s.key]) : undefined"
        @click="toggleSeries(s.key)"
      >
        <i class="tsc-sw" :class="s.style || 'solid'" :style="{ borderColor: s.color }"></i>
        <span>{{ s.label }}</span>
        <strong>{{ readingFor(s) }}</strong>
      </button>
    </div>

    <div
      class="tsc-frame"
      role="img"
      :aria-label="ariaLabel || `${title}趋势`"
      @pointerleave="hoverIdx = null"
    >
      <div v-if="hovered" class="tsc-tip" :style="tipStyle">
        <div class="tsc-tip-t">{{ hovered.label }}</div>
        <div v-for="s in activeSeries" :key="s.key" class="tsc-tip-r">
          <i :style="{ background: s.color }"></i>
          <span>{{ s.label }}</span>
          <b>{{ fmtVal(hovered[s.key]) }}</b>
        </div>
        <div v-for="ex in extraRows()" :key="ex.label" class="tsc-tip-r">
          <i :style="{ background: ex.color || 'var(--vi-accent-2)' }"></i>
          <span>{{ ex.label }}</span>
          <b>{{ ex.value }}</b>
        </div>
      </div>

      <svg v-if="points.length" class="tsc-svg" :viewBox="`0 0 ${W} ${H}`" :style="{ height: `${H}px` }" preserveAspectRatio="none">
        <defs>
          <linearGradient v-for="p in paths" :key="p.gradId" :id="p.gradId" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" :stop-color="p.color" stop-opacity=".22" />
            <stop offset="100%" :stop-color="p.color" stop-opacity="0" />
          </linearGradient>
        </defs>

        <g v-for="t in ticks" :key="t.val">
          <line class="tsc-grid" :class="{ base: t.f === 0 }" :x1="PAD_L" :x2="W - PAD_R" :y1="t.y" :y2="t.y" />
          <text class="tsc-axis" :x="PAD_L - 6" :y="t.y + 3" text-anchor="end">{{ t.val }}</text>
        </g>

        <g v-if="meanLineY != null">
          <line class="tsc-mean" :x1="PAD_L" :x2="W - PAD_R" :y1="meanLineY" :y2="meanLineY" :stroke="activeSeries[0]?.color" />
          <text class="tsc-mean-lbl" :x="W - PAD_R - 2" :y="meanLineY - 4" text-anchor="end" :fill="activeSeries[0]?.color">
            均值 {{ fmtVal(stats.mean) }}
          </text>
        </g>

        <line v-if="hoverX != null" class="tsc-cursor" :x1="hoverX" :x2="hoverX" :y1="PAD_T" :y2="H - PAD_B" />

        <template v-for="p in paths" :key="p.key">
          <template v-if="!disabled[p.key]">
            <path v-if="p.area" :d="p.area" :fill="`url(#${p.gradId})`" />
            <path
              class="tsc-line"
              :class="p.style || 'solid'"
              :d="p.line"
              :stroke="p.color"
              vector-effect="non-scaling-stroke"
            />
          </template>
        </template>

        <text v-if="!stats.anyNonZero" class="tsc-zero-note" :x="(PAD_L + W - PAD_R) / 2" :y="PAD_T + (H - PAD_T - PAD_B) / 2" text-anchor="middle">
          当前窗口内保持为 0
        </text>

        <g v-if="hoverX != null">
          <circle
            v-for="s in activeSeries"
            :key="s.key"
            class="tsc-dot"
            :cx="hoverX"
            :cy="yAt(hovered[s.key])"
            r="3.8"
            :stroke="s.color"
          />
        </g>

        <g v-for="slot in hoverSlots" :key="slot.i">
          <rect
            :x="slot.x"
            :y="PAD_T"
            :width="slot.w"
            :height="H - PAD_T - PAD_B"
            fill="transparent"
            style="cursor: crosshair"
            @pointerenter="hoverIdx = slot.i"
          />
        </g>

        <text
          v-for="xl in xLabels"
          :key="xl.i"
          class="tsc-axis"
          :x="xl.x"
          :y="H - 5"
          :text-anchor="xl.anchor"
        >{{ xl.text }}</text>
      </svg>

      <div v-else class="tsc-empty">{{ emptyText }}</div>
    </div>
  </article>
</template>

<style scoped>
.tsc-card {
  position: relative;
  display: flex;
  flex-direction: column;
  padding: 13px 16px 12px;
  border: 1px solid var(--vi-border);
  border-radius: 11px;
  background: var(--vi-surface-glass);
  backdrop-filter: blur(10px);
  box-shadow: var(--vi-shadow-1);
  transition: border-color 180ms ease, box-shadow 180ms ease;
  min-width: 0;
}
.tsc-card:hover { border-color: var(--vi-border-strong); }
.tsc-card.is-expanded { grid-column: 1 / -1; border-color: color-mix(in srgb, var(--vi-brand) 42%, var(--vi-border)); }

.tsc-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 8px; user-select: none; }
.tsc-head h3 { margin: 0; font-size: 13.5px; font-weight: 650; letter-spacing: -.015em; color: var(--vi-text); }
.tsc-head-r { display: inline-flex; align-items: center; gap: 6px; }
.tsc-summary {
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  color: var(--vi-text-3);
  padding: 2px 8px;
  border-radius: 999px;
  background: var(--vi-seg-bg);
  border: 1px solid var(--vi-border);
  white-space: nowrap;
}
.tsc-expand {
  width: 22px; height: 22px; padding: 0;
  border-radius: 5px; border: 1px solid transparent; background: transparent; color: var(--vi-text-3);
  display: inline-grid; place-items: center; cursor: pointer;
  transition: color 140ms ease, background-color 140ms ease, border-color 140ms ease;
}
.tsc-expand:hover { color: var(--vi-text); background: var(--vi-surface-2); border-color: var(--vi-border); }

.tsc-legend { display: flex; flex-wrap: wrap; gap: 6px; margin-bottom: 6px; }
.tsc-chip {
  display: inline-flex; align-items: center; gap: 6px;
  min-height: 24px; padding: 2px 8px; border-radius: 6px;
  background: var(--vi-seg-bg); border: 1px solid var(--vi-border);
  color: var(--vi-text-2); font-size: 11.5px; font-variant-numeric: tabular-nums;
  cursor: pointer; transition: opacity 140ms ease, border-color 140ms ease, background-color 140ms ease;
}
.tsc-chip:hover { border-color: var(--vi-border-strong); color: var(--vi-text); }
.tsc-chip.is-static { cursor: default; }
.tsc-chip.is-inspecting { border-color: var(--vi-brand); background: var(--vi-tint); }
.tsc-chip[aria-pressed="false"] { opacity: .42; }
.tsc-chip[aria-pressed="false"] strong { text-decoration: line-through; }
.tsc-chip strong { font-weight: 600; color: var(--vi-text); font-family: var(--vi-font-num); }
.tsc-sw { width: 12px; height: 0; border-bottom: 2px solid; border-radius: 2px; display: inline-block; flex: none; }
.tsc-sw.dashed { border-bottom-style: dashed; }
.tsc-sw.dotted { border-bottom-style: dotted; }

.tsc-frame { position: relative; margin-top: auto; user-select: none; }
.tsc-svg { display: block; width: 100%; overflow: visible; }
.tsc-grid { stroke: var(--vi-border); stroke-width: 1; stroke-dasharray: 2 3; }
.tsc-grid.base { stroke-dasharray: none; stroke: var(--vi-border-strong); opacity: .55; }
.tsc-axis { fill: var(--vi-text-3); font-family: var(--vi-font-num); font-size: 10px; }
.tsc-mean { stroke-width: 1; stroke-dasharray: 3 4; opacity: .45; }
.tsc-mean-lbl { font-family: var(--vi-font-num); font-size: 9.5px; opacity: .85; }
.tsc-cursor { stroke: var(--vi-brand); stroke-width: 1; stroke-dasharray: 3 3; opacity: .75; }
.tsc-line { fill: none; stroke-width: 2; stroke-linecap: round; stroke-linejoin: round; }
.tsc-line.dashed { stroke-dasharray: 5 4; stroke-width: 1.75; }
.tsc-line.dotted { stroke-dasharray: 2 3; stroke-width: 1.75; }
.tsc-dot { fill: var(--vi-surface); stroke-width: 2; }
.tsc-zero-note { fill: var(--vi-text-3); font-size: 11px; opacity: .75; }
.tsc-empty { height: 120px; display: grid; place-items: center; font-size: 12px; color: var(--vi-text-3); }

.tsc-tip {
  position: absolute; top: 6px; z-index: 5;
  min-width: 158px; padding: 7px 10px; border-radius: 8px;
  border: 1px solid var(--vi-border-strong);
  background: var(--vi-surface-glass);
  backdrop-filter: blur(10px);
  box-shadow: var(--vi-shadow-3);
  font-size: 11px; font-variant-numeric: tabular-nums;
  pointer-events: none; white-space: nowrap;
}
.tsc-tip-t { color: var(--vi-text-3); padding-bottom: 4px; margin-bottom: 4px; border-bottom: 1px solid var(--vi-border); font-family: var(--vi-font-num); }
.tsc-tip-r { display: flex; align-items: center; gap: 6px; margin-top: 2px; color: var(--vi-text-2); }
.tsc-tip-r i { width: 6px; height: 6px; border-radius: 50%; flex: none; }
.tsc-tip-r b { margin-left: auto; padding-left: 12px; color: var(--vi-text); font-family: var(--vi-font-num); }
</style>
