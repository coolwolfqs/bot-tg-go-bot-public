<template>
  <div class="seg-bar">
    <div class="seg-tabs" role="tablist" :aria-label="ariaLabel">
      <button
        v-for="item in items"
        :key="item.value"
        type="button"
        role="tab"
        class="seg-tab"
        :class="{ active: modelValue === item.value }"
        :aria-selected="modelValue === item.value"
        @click="$emit('update:modelValue', item.value)"
      >
        <span>{{ item.label }}</span>
        <em v-if="item.badge !== undefined && item.badge !== null && item.badge !== ''" class="seg-badge">{{ item.badge }}</em>
      </button>
    </div>
    <div v-if="$slots.actions" class="seg-actions">
      <slot name="actions" />
    </div>
  </div>
</template>

<script setup>
defineProps({
  modelValue: { type: String, required: true },
  items: { type: Array, required: true },
  ariaLabel: { type: String, default: '模块分段' },
})
defineEmits(['update:modelValue'])
</script>

<style scoped>
.seg-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}
.seg-tabs {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  padding: 3px;
  border-radius: 10px;
  border: 1px solid var(--vi-border);
  background: var(--vi-seg-bg);
}
.seg-tab {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  min-height: 30px;
  padding: 0 13px;
  border: 1px solid transparent;
  border-radius: 7px;
  background: transparent;
  color: var(--vi-text-3);
  font-size: 12.5px;
  font-weight: 500;
  cursor: pointer;
  white-space: nowrap;
  transition: color var(--vi-dur-fast) var(--vi-ease-standard),
    background-color var(--vi-dur-fast) var(--vi-ease-standard),
    border-color var(--vi-dur-fast) var(--vi-ease-standard),
    box-shadow var(--vi-dur-fast) var(--vi-ease-standard);
}
.seg-tab:hover { color: var(--vi-text); }
.seg-tab.active {
  background: var(--vi-surface);
  border-color: var(--vi-border-strong);
  color: var(--vi-text);
  font-weight: 600;
  box-shadow: 0 1px 4px rgba(15, 23, 42, .08);
}
.seg-badge {
  font-style: normal;
  font-family: var(--vi-font-num);
  font-size: 10.5px;
  line-height: 1;
  padding: 2px 6px;
  border-radius: 999px;
  background: var(--vi-surface-2);
  color: var(--vi-text-3);
}
.seg-tab.active .seg-badge {
  background: var(--vi-brand-soft);
  color: var(--vi-brand-text);
}
.seg-actions {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
@media (max-width: 640px) {
  .seg-tabs { width: 100%; overflow-x: auto; }
  .seg-tab { flex: 1 1 auto; justify-content: center; }
  .seg-actions { width: 100%; justify-content: flex-end; }
}
</style>
