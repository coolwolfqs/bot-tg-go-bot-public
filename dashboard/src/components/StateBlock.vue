<script setup>
/*
 * 三态占位：加载中 / 空 / 报错
 * 每个视图的每个数据区块都用它表达状态，保证 10 个视图的观感与语义一致：
 *   · loading —— 骨架屏 + aria-busy，不使用旋转图标抢占视线；
 *   · empty   —— 图标 + 说明 + 可选主操作；
 *   · error   —— 危险色图标 + 原因文案 + 「重试」按钮。
 * 颜色不作为唯一信息载体：三种状态同时有图标、标题与文案。
 */
const props = defineProps({
  state: { type: String, required: true, validator: v => ['loading', 'empty', 'error'].includes(v) },
  title: { type: String, default: '' },
  text: { type: String, default: '' },
  rows: { type: Number, default: 3 },
  retryText: { type: String, default: '重试' },
  compact: { type: Boolean, default: false },
})

const emit = defineEmits(['retry'])

const defaults = {
  loading: { title: '正在加载数据', text: '读取机器人 Control API…' },
  empty: { title: '暂无数据', text: '当前范围内没有可展示的记录。' },
  error: { title: '数据读取失败', text: '请确认机器人服务在线后重试。' },
}

function titleOf() { return props.title || defaults[props.state].title }
function textOf() { return props.text || defaults[props.state].text }
</script>

<template>
  <div
    class="vi-state"
    :class="[`vi-state--${props.state}`, { 'vi-state--compact': props.compact }]"
    :role="props.state === 'error' ? 'alert' : 'status'"
    :aria-live="props.state === 'error' ? 'assertive' : 'polite'"
    :aria-busy="props.state === 'loading' ? 'true' : 'false'"
  >
    <template v-if="props.state === 'loading'">
      <div class="vi-skeleton vi-state-skeleton" aria-hidden="true">
        <span class="skeleton-line is-title"></span>
        <span v-for="row in props.rows" :key="row" class="skeleton-line" :class="{ 'is-short': row % 3 === 0 }"></span>
      </div>
      <p class="vi-state-text">{{ textOf() }}</p>
    </template>

    <template v-else>
      <span class="vi-state-icon" aria-hidden="true">
        <svg v-if="props.state === 'error'" width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round">
          <path d="M12 3.6 2.6 20h18.8L12 3.6Z" stroke-linejoin="round" />
          <path d="M12 9.4v5.2M12 17.6v.6" />
        </svg>
        <svg v-else width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
          <path d="M3.5 7.5h17v11h-17z" />
          <path d="M3.5 7.5 12 13.4l8.5-5.9" />
        </svg>
      </span>
      <div class="vi-state-title">{{ titleOf() }}</div>
      <p class="vi-state-text">{{ textOf() }}</p>
    </template>

    <div v-if="props.state !== 'loading' && ($slots.default || props.state === 'error')" class="vi-state-actions">
      <slot />
      <el-button v-if="props.state === 'error'" size="small" type="primary" plain @click="emit('retry')">
        {{ props.retryText }}
      </el-button>
    </div>
  </div>
</template>

<style scoped>
.vi-state--compact { padding: var(--vi-space-5) var(--vi-space-4); }
.vi-state-skeleton { width: min(420px, 100%); }
</style>
