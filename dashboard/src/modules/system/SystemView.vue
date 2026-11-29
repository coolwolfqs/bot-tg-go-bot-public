<template>
  <div class="vi-page system-page">
    <SegmentedTabs v-model="activeTab" :items="tabs" aria-label="系统配置分类" />

    <keep-alive>
      <component :is="activeComponent" />
    </keep-alive>
  </div>
</template>

<script setup>
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import SegmentedTabs from '../../components/SegmentedTabs.vue'
import ModelsPane from './ModelsPane.vue'
import AgentConfigPane from './AgentConfigPane.vue'
import OpsDocsPane from './OpsDocsPane.vue'
import { systemTabs as extraSystemTabs } from '../../extensions'

defineOptions({ name: 'SystemView' })

const route = useRoute()
const router = useRouter()

const baseTabs = [
  { value: 'models', label: '模型与 AI 能力', component: ModelsPane },
  { value: 'agent', label: '对话入口', component: AgentConfigPane },
  { value: 'ops', label: '自检与文档', component: OpsDocsPane },
]

function buildTabs() {
  const list = [...baseTabs]
  for (const ext of extraSystemTabs) {
    const idx = ext.insertAfter ? list.findIndex(item => item.value === ext.insertAfter) : -1
    if (idx >= 0) list.splice(idx + 1, 0, ext)
    else list.push(ext)
  }
  return list
}

const tabDefs = buildTabs()
const tabs = tabDefs.map(({ value, label }) => ({ value, label }))
const tabMap = Object.fromEntries(tabDefs.map(item => [item.value, item.component]))

function normalizeTab(val) {
  return val && tabMap[val] ? val : 'models'
}

const activeTab = ref(normalizeTab(route.query.tab))
const activeComponent = computed(() => tabMap[activeTab.value] || ModelsPane)

watch(() => route.query.tab, val => {
  if (val) activeTab.value = normalizeTab(val)
})
watch(activeTab, val => {
  if (route.query.tab !== val) router.replace({ path: '/system', query: { tab: val } })
})
</script>
