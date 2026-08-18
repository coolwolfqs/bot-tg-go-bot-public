<template>
  <div class="tag-editor">
    <el-tag v-for="(w, i) in modelValue" :key="i" closable :type="danger ? 'danger' : 'info'" class="t"
      @close="remove(i)">{{ w }}</el-tag>
    <el-input v-if="inputting" ref="inp" v-model="draft" size="small" :placeholder="placeholder"
      style="width: 220px" @keyup.enter="add" @blur="inputting = false" @keyup.esc="inputting = false" />
    <el-button v-else size="small" type="primary" plain @click="start">+ 添加</el-button>
  </div>
</template>

<script setup>
import { ref, nextTick } from 'vue'

const props = defineProps({ modelValue: Array, placeholder: String, danger: Boolean })
const emit = defineEmits(['update:modelValue'])
const draft = ref('')
const inputting = ref(false)
const inp = ref(null)

function start() { inputting.value = true; nextTick(() => inp.value && inp.value.focus()) }
function add() {
  const w = draft.value.trim()
  if (w && !props.modelValue.includes(w)) emit('update:modelValue', [...props.modelValue, w])
  draft.value = ''
}
function remove(i) {
  const arr = [...props.modelValue]
  arr.splice(i, 1)
  emit('update:modelValue', arr)
}
</script>

<style scoped>
.tag-editor { display: flex; flex-wrap: wrap; gap: 6px; align-items: center; }
</style>
