<script setup>
import { computed } from 'vue'
import homeRegular from '@fluentui/svg-icons/icons/home_20_regular.svg?raw'
import homeFilled from '@fluentui/svg-icons/icons/home_20_filled.svg?raw'
import documentRegular from '@fluentui/svg-icons/icons/document_20_regular.svg?raw'
import documentFilled from '@fluentui/svg-icons/icons/document_20_filled.svg?raw'
import chatRegular from '@fluentui/svg-icons/icons/chat_20_regular.svg?raw'
import chatFilled from '@fluentui/svg-icons/icons/chat_20_filled.svg?raw'
import peopleRegular from '@fluentui/svg-icons/icons/people_20_regular.svg?raw'
import peopleFilled from '@fluentui/svg-icons/icons/people_20_filled.svg?raw'
import bookRegular from '@fluentui/svg-icons/icons/book_20_regular.svg?raw'
import bookFilled from '@fluentui/svg-icons/icons/book_20_filled.svg?raw'
import shieldRegular from '@fluentui/svg-icons/icons/shield_checkmark_20_regular.svg?raw'
import shieldFilled from '@fluentui/svg-icons/icons/shield_checkmark_20_filled.svg?raw'
import brainRegular from '@fluentui/svg-icons/icons/brain_circuit_20_regular.svg?raw'
import brainFilled from '@fluentui/svg-icons/icons/brain_circuit_20_filled.svg?raw'
import settingsRegular from '@fluentui/svg-icons/icons/settings_20_regular.svg?raw'
import settingsFilled from '@fluentui/svg-icons/icons/settings_20_filled.svg?raw'
import plugRegular from '@fluentui/svg-icons/icons/plug_connected_20_regular.svg?raw'
import plugFilled from '@fluentui/svg-icons/icons/plug_connected_20_filled.svg?raw'
import notebookRegular from '@fluentui/svg-icons/icons/notebook_20_regular.svg?raw'
import notebookFilled from '@fluentui/svg-icons/icons/notebook_20_filled.svg?raw'
import moonRegular from '@fluentui/svg-icons/icons/weather_moon_20_regular.svg?raw'
import moonFilled from '@fluentui/svg-icons/icons/weather_moon_20_filled.svg?raw'
import sunRegular from '@fluentui/svg-icons/icons/weather_sunny_20_regular.svg?raw'
import sunFilled from '@fluentui/svg-icons/icons/weather_sunny_20_filled.svg?raw'
import refreshRegular from '@fluentui/svg-icons/icons/arrow_clockwise_20_regular.svg?raw'
import refreshFilled from '@fluentui/svg-icons/icons/arrow_clockwise_20_filled.svg?raw'
import menuRegular from '@fluentui/svg-icons/icons/line_horizontal_3_20_regular.svg?raw'
import menuFilled from '@fluentui/svg-icons/icons/line_horizontal_3_20_filled.svg?raw'
import logoutRegular from '@fluentui/svg-icons/icons/sign_out_20_regular.svg?raw'
import gavelRegular from '@fluentui/svg-icons/icons/gavel_20_regular.svg?raw'
import gavelFilled from '@fluentui/svg-icons/icons/gavel_20_filled.svg?raw'
import chevronRight from '@fluentui/svg-icons/icons/chevron_right_16_regular.svg?raw'

const props = defineProps({
  name: { type: String, required: true },
  filled: { type: Boolean, default: false },
  size: { type: Number, default: 20 },
})

const regularIcons = {
  dashboard: homeRegular,
  logs: documentRegular,
  agent: chatRegular,
  groups: peopleRegular,
  words: bookRegular,
  whitelist: shieldRegular,
  model: brainRegular,
  settings: settingsRegular,
  setup: plugRegular,
  docs: notebookRegular,
  appeals: gavelRegular,
  moon: moonRegular,
  sun: sunRegular,
  refresh: refreshRegular,
  menu: menuRegular,
  logout: logoutRegular,
  'chevron-right': chevronRight,
}

const filledIcons = {
  dashboard: homeFilled,
  logs: documentFilled,
  agent: chatFilled,
  groups: peopleFilled,
  words: bookFilled,
  whitelist: shieldFilled,
  model: brainFilled,
  settings: settingsFilled,
  setup: plugFilled,
  docs: notebookFilled,
  appeals: gavelFilled,
  moon: moonFilled,
  sun: sunFilled,
  refresh: refreshFilled,
  menu: menuFilled,
}

const icon = computed(() => (props.filled ? filledIcons[props.name] : null) || regularIcons[props.name] || documentRegular)
const dimensions = computed(() => `${props.size}px`)
</script>

<template>
  <span class="fluent-icon" :style="{ width: dimensions, height: dimensions }" aria-hidden="true" v-html="icon" />
</template>

<style>
.fluent-icon {
  display: inline-flex;
  flex: 0 0 auto;
  align-items: center;
  justify-content: center;
  line-height: 0;
}

.fluent-icon > svg {
  display: block;
  width: 100%;
  height: 100%;
  fill: currentColor;
}
</style>
