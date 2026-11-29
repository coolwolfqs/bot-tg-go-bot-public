<script setup>
/*
 * 品牌标识：群管控制台
 *
 * 造型说明（克制、可缩放、无装饰性渐变）：
 *   · 圆角方块底 —— 代表「控制台面板」这一容器概念；
 *   · 内部三道信号柱 —— 代表审核链路的识别的「信号 → 判定 → 处置」三段；
 *   · 顶部缺口斜切 —— 与 Telegram 的纸飞机轮廓呼应，但不直接复制其商标。
 * 只要有 currentColor / 品牌色变量即可渲染，浅色深色一致。
 */
const props = defineProps({
  size: { type: Number, default: 28 },
  title: { type: String, default: '群管控制台' },
})
</script>

<template>
  <svg
    class="brand-mark"
    :width="props.size"
    :height="props.size"
    viewBox="0 0 32 32"
    role="img"
    :aria-label="props.title"
    focusable="false"
  >
    <rect x="0.5" y="0.5" width="31" height="31" rx="8.5" fill="var(--vi-brand)" />
    <path d="M22.4 3.2 28.8 8.6l-5.1 1.6z" fill="var(--vi-brand-active)" opacity=".85" />
    <g fill="#fff">
      <rect x="8" y="17.5" width="3.4" height="7.5" rx="1.7" opacity=".72" />
      <rect x="14.3" y="11.5" width="3.4" height="13.5" rx="1.7" />
      <rect x="20.6" y="14.6" width="3.4" height="10.4" rx="1.7" opacity=".86" />
    </g>
  </svg>
</template>

<style scoped>
.brand-mark {
  display: block;
  flex: 0 0 auto;
}
</style>
