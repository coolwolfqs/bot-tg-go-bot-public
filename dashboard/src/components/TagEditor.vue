<template>
  <div class="tag-editor">
    <span v-for="(w, i) in modelValue" :key="`${w}-${i}`" class="vi-tag-chip" :class="{ 'is-danger': danger }">
      <span class="chip-text">{{ w }}</span>
      <button type="button" class="chip-close" :aria-label="`移除 ${w}`" title="移除" @click="remove(i)">×</button>
    </span>

    <input
      v-if="inputting"
      ref="inp"
      v-model="draft"
      type="text"
      class="tag-draft-input"
      :placeholder="placeholder"
      @keyup.enter="add"
      @blur="commitOrClose"
      @keyup.esc="cancel"
    />
    <button v-else type="button" class="tag-add-chip" @click="start">+ 添加</button>
  </div>
</template>

<script setup>
import { ref, nextTick } from 'vue'

const props = defineProps({ modelValue: Array, placeholder: String, danger: Boolean })
const emit = defineEmits(['update:modelValue'])
const draft = ref('')
const inputting = ref(false)
const inp = ref(null)

function start() {
  inputting.value = true
  nextTick(() => inp.value?.focus())
}
function add() {
  const w = draft.value.trim()
  if (w && !props.modelValue.includes(w)) emit('update:modelValue', [...props.modelValue, w])
  draft.value = ''
}
function commitOrClose() {
  add()
  inputting.value = false
}
function cancel() {
  draft.value = ''
  inputting.value = false
}
function remove(i) {
  const arr = [...props.modelValue]
  arr.splice(i, 1)
  emit('update:modelValue', arr)
}
</script>

<style scoped>
.tag-editor { display: flex; flex-wrap: wrap; gap: 7px; align-items: center; }

.vi-tag-chip {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 26px;
  padding: 0 6px 0 10px;
  border-radius: 999px;
  border: 1px solid var(--vi-border);
  background: var(--vi-surface);
  color: var(--vi-text);
  font-size: 12px;
  font-weight: 500;
  transition: var(--vi-transition-control);
}
.vi-tag-chip:hover { border-color: var(--vi-border-strong); background: var(--vi-surface-2); }
.vi-tag-chip.is-danger {
  border-color: var(--vi-danger-border);
  background: var(--vi-danger-bg);
  color: var(--vi-danger);
}

.chip-close {
  width: 18px;
  height: 18px;
  border: none;
  border-radius: 50%;
  background: transparent;
  color: var(--vi-text-3);
  font-size: 14px;
  line-height: 1;
  cursor: pointer;
  display: inline-grid;
  place-items: center;
  transition: var(--vi-transition-control);
}
.vi-tag-chip.is-danger .chip-close { color: var(--vi-danger); opacity: 0.7; }
.chip-close:hover { background: var(--vi-danger-bg); color: var(--vi-danger); opacity: 1; }

.tag-add-chip {
  display: inline-flex;
  align-items: center;
  height: 26px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px dashed var(--vi-brand-soft-border);
  background: var(--vi-brand-soft);
  color: var(--vi-brand-text);
  font-size: 12px;
  font-weight: 550;
  cursor: pointer;
  transition: var(--vi-transition-control);
}
.tag-add-chip:hover { border-style: solid; border-color: var(--vi-brand); }

.tag-draft-input {
  width: 190px;
  height: 26px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid var(--vi-brand);
  background: var(--vi-surface);
  color: var(--vi-text);
  font-size: 12px;
  font-family: inherit;
  outline: none;
  box-shadow: var(--vi-focus-ring);
}
.tag-draft-input::placeholder { color: var(--vi-text-3); }
</style>
