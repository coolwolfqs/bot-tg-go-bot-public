<template>
  <div class="vi-page audit-page">
    <SegmentedTabs v-model="activeTab" :items="tabs" aria-label="审计与复盘分类" />

    <LiveLogsPane v-if="activeTab === 'logs'" />
    <AppealsPane v-else />
  </div>
</template>

<script setup>
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import SegmentedTabs from '../../components/SegmentedTabs.vue'
import LiveLogsPane from './LiveLogsPane.vue'
import AppealsPane from './AppealsPane.vue'

const route = useRoute()
const router = useRouter()

const tabs = [
  { value: 'logs', label: '实时日志' },
  { value: 'appeals', label: '申诉与封禁分析' },
]

const activeTab = ref(route.query.tab === 'appeals' ? 'appeals' : 'logs')

watch(() => route.query.tab, val => {
  if (val === 'logs' || val === 'appeals') activeTab.value = val
})
watch(activeTab, val => {
  if (route.query.tab !== val) router.replace({ path: '/audit', query: { tab: val } })
})
</script>
