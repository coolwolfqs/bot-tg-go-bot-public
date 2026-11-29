import { createApp } from 'vue'
import { createPinia } from 'pinia'
import App from './App.vue'
import router from './router'

/*
 * VI 样式层（顺序即层叠顺序，tokens 必须最先）
 *   1. tokens.css     设计令牌：浅色默认 + [data-theme="dark"] 深色覆盖 + Element Plus 映射
 *   2. base.css       重置 / 排版 / 焦点可见 / 动效（尊重 prefers-reduced-motion）/ 组件归一化
 *   3. shell.css      应用外壳：品牌顶栏、侧边导航、页面头、内容容器、登录门
 *   4. components.css 视图共享组件词汇表：卡片、面板、表格、三态、表单、移动卡片
 *
 * 2026-10 VI 重构：旧的 console-ui.css / fluent2.css / inference-inspired.css /
 * ui-enhance.css 四层互相覆盖的补丁样式已删除，职责见 docs/CHANGES-VI.md。
 */
import 'element-plus/es/components/message/style/css'
import 'element-plus/es/components/message-box/style/css'
import './styles/tokens.css'
import './styles/base.css'
import './styles/shell.css'
import './styles/components.css'

import { applyFluentTheme } from './styles/fluent-theme'

// 首帧前完成主题初始化，避免浅色闪白：默认浅色，深色由 localStorage 持久化。
const storedTheme = (() => {
  try {
    return localStorage.getItem('tg-theme') === 'dark' ? 'dark' : 'light'
  } catch {
    return 'light'
  }
})()
applyFluentTheme(storedTheme)

const app = createApp(App)
app.use(createPinia())
app.use(router)
app.mount('#app')
