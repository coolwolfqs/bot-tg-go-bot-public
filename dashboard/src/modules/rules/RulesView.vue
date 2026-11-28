<template>
  <div class="vi-page rules-page">
    <SegmentedTabs v-model="activeTab" :items="tabs" aria-label="规则资产分类" />

    <keep-alive>
      <WordlistsPane v-if="activeTab === 'words'" />
      <RuleHealthPane v-else-if="activeTab === 'health'" @open-words="activeTab = 'words'" />
      <WhitelistPane v-else />
    </keep-alive>
  </div>
</template>

<script setup>
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import SegmentedTabs from '../../components/SegmentedTabs.vue'
import WordlistsPane from './WordlistsPane.vue'
import WhitelistPane from './WhitelistPane.vue'
import RuleHealthPane from './RuleHealthPane.vue'

defineOptions({ name: 'RulesView' })

const route = useRoute()
const router = useRouter()

const tabs = [
  { value: 'words', label: '拦截词表' },
  { value: 'health', label: '健康度与盘点' },
  { value: 'whitelist', label: '豁免白名单' },
]

const VALID_TABS = new Set(['words', 'health', 'whitelist'])
const activeTab = ref(VALID_TABS.has(route.query.tab) ? route.query.tab : 'words')

watch(() => route.query.tab, val => {
  if (VALID_TABS.has(val)) activeTab.value = val
})
watch(activeTab, val => {
  if (route.query.tab !== val) router.replace({ path: '/rules', query: { tab: val } })
})
</script>
