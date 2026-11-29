<template>
  <el-config-provider :locale="zhCn">
    <a class="skip-link" href="#main-content">跳到主要内容</a>

    <AuthGate
      v-if="auth.checking || (auth.required && !auth.authenticated)"
      :checking="auth.checking"
      :loading="authLoading"
      :error="authError"
      @login="login"
    />

    <div v-else class="app-shell" :class="{ dark: isDark, 'menu-open': menuOpen }">
      <aside id="console-sidebar" class="sidebar">
        <div class="aside-head">
          <button class="product-brand" type="button" aria-label="返回总览" @click="navigate('/')">
            <BrandMark :size="28" />
            <span>
              <strong>群管控制台</strong>
              <small>Moderation Studio</small>
            </span>
          </button>
          <button class="icon-btn menu-btn" :aria-expanded="menuOpen" aria-controls="console-sidebar" aria-label="打开导航菜单" @click="menuOpen = !menuOpen">
            <FluentIcon name="menu" :size="18" />
          </button>
        </div>

        <nav class="side-nav" aria-label="主导航">
          <button
            v-for="item in navItems"
            :key="item.path"
            type="button"
            :class="{ active: $route.path === item.path }"
            :aria-current="$route.path === item.path ? 'page' : undefined"
            @click="navigate(item.path)"
          >
            <span class="nav-icon"><FluentIcon :name="item.icon" :filled="$route.path === item.path" :size="18" /></span>
            <span class="nav-title">{{ item.label }}</span>
            <span v-if="item.value !== ''" class="nav-value">{{ item.value }}</span>
          </button>
        </nav>

        <div class="aside-foot">
          <div class="side-status">
            <div class="side-service">
              <i :class="{ down: !consoleStore.online && !consoleStore.botUnhealthy, warn: consoleStore.botUnhealthy }"></i>
              <span>{{ consoleStore.runtime?.service || 'tg-bot-go' }}</span>
              <em>{{ consoleStore.online ? '在线' : consoleStore.botUnhealthy ? '异常' : '离线' }}</em>
            </div>
            <div class="side-service">
              <i :class="consoleStore.degraded ? 'warn' : ''"></i>
              <span>{{ consoleStore.modelName }}</span>
              <em>{{ consoleStore.degraded ? '降级' : '正常' }}</em>
            </div>
          </div>

          <div class="node-card">
            <div class="node-ring" :style="`--vi-health:${consoleStore.healthScore}`" :aria-label="`节点健康度 ${consoleStore.healthScore}`">
              <span>{{ consoleStore.healthScore }}</span>
            </div>
            <div>
              <strong>Telegrambot-61</strong>
              <span>{{ consoleStore.version || '—' }} / {{ consoleStore.botVersion || '—' }}</span>
            </div>
          </div>

          <button type="button" class="prefs-btn" @click="prefsOpen = true">
            <FluentIcon name="settings" :size="15" />
            <span>显示与快捷键</span>
            <kbd class="nav-kbd">?</kbd>
          </button>
        </div>
      </aside>

      <div class="main-col">
        <header class="page-header">
          <div class="page-heading">
            <button class="icon-btn mobile-nav-trigger" :aria-expanded="menuOpen" aria-controls="console-sidebar" aria-label="打开导航菜单" @click="menuOpen = !menuOpen">
              <FluentIcon name="menu" :size="18" />
            </button>
            <h1>{{ routeMeta.title }}</h1>
            <span class="page-crumb">{{ routeMeta.kicker }}</span>
            <div class="meta-pills">
              <span class="model-chip">{{ consoleStore.modelName }}</span>
              <span class="meta-pill">UI {{ consoleStore.version || '—' }}</span>
              <span class="meta-pill">Bot {{ consoleStore.botVersion || '—' }}</span>
            </div>
          </div>

          <div class="page-meta">
            <button type="button" class="ai-trigger" title="打开受控 AI 配置助手 (K)" @click="consoleStore.openAgent()">
              <FluentIcon name="agent" :size="15" />
              <span>AI 助手</span>
              <kbd>K</kbd>
            </button>

            <span
              class="health-pill"
              :class="{ 'is-down': !consoleStore.online && !consoleStore.botUnhealthy, 'is-warn': consoleStore.botUnhealthy || (consoleStore.online && consoleStore.degraded) }"
              role="status"
              aria-live="polite"
            >
              <strong>{{ !consoleStore.online ? (consoleStore.botUnhealthy ? 'Telegram 连接异常' : '控制面离线') : consoleStore.degraded ? 'AI 降级' : '引擎正常' }}</strong>
              <time :datetime="clockIso">{{ clock }}</time>
            </span>

            <button class="icon-btn" type="button" :aria-label="isDark ? '切换到浅色主题' : '切换到深色主题'" :title="isDark ? '浅色主题' : '深色主题'" @click="toggleTheme">
              <FluentIcon :name="isDark ? 'sun' : 'moon'" :size="17" />
            </button>
            <button class="icon-btn" type="button" aria-label="刷新当前页面数据" title="刷新 (R)" @click="consoleStore.triggerRefresh()">
              <FluentIcon name="refresh" :size="17" />
            </button>
            <button class="icon-btn" type="button" aria-label="退出登录" title="退出登录" @click="logout">
              <FluentIcon name="logout" :size="17" />
            </button>
          </div>
        </header>

        <main id="main-content" class="content" tabindex="-1">
          <router-view v-slot="{ Component }">
            <transition name="page" mode="out-in">
              <keep-alive :include="keepAliveComponentNames" :max="4">
                <component :is="Component" :key="`${$route.name}:${consoleStore.refreshNonce}`" />
              </keep-alive>
            </transition>
          </router-view>
        </main>
      </div>

      <div class="sidebar-mask" @click="menuOpen = false"></div>

      <AgentDrawer v-if="agentLoaded" v-model="consoleStore.agentDrawerOpen" />

      <div v-if="prefsOpen" class="prefs-backdrop" role="dialog" aria-modal="true" aria-label="显示与快捷键" @click.self="prefsOpen = false">
        <div class="prefs-modal">
          <header class="prefs-head">
            <h2>显示与快捷键</h2>
            <button type="button" class="icon-btn" aria-label="关闭" @click="prefsOpen = false">✕</button>
          </header>
          <div class="prefs-body">
            <div class="prefs-group">
              <div class="prefs-title">界面外观</div>
              <label class="prefs-row">
                <span>主题</span>
                <select v-model="themeMode" class="prefs-select" @change="applyTheme(themeMode === 'dark')">
                  <option value="light">浅色</option>
                  <option value="dark">深色</option>
                </select>
              </label>
              <label class="prefs-row">
                <span>布局密度</span>
                <select v-model="densityMode" class="prefs-select" @change="applyDensity(densityMode)">
                  <option value="normal">标准</option>
                  <option value="compact">紧凑</option>
                </select>
              </label>
            </div>
            <div class="prefs-group">
              <div class="prefs-title">快捷键</div>
              <div class="shortcut-list">
                <div><span>切换 5 大模块</span><span><kbd>1</kbd>–<kbd>5</kbd></span></div>
                <div><span>打开 / 关闭 AI 助手</span><kbd>K</kbd></div>
                <div><span>刷新当前视图</span><kbd>R</kbd></div>
                <div><span>打开本面板</span><kbd>?</kbd></div>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>
  </el-config-provider>
</template>

<script setup>
import { ref, computed, watch, onMounted, onUnmounted, defineAsyncComponent } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import BrandMark from './components/BrandMark.vue'
import FluentIcon from './components/FluentIcon.vue'
import AuthGate from './components/AuthGate.vue'
const AgentDrawer = defineAsyncComponent(() => import('./components/AgentDrawer.vue'))
import { applyFluentTheme } from './styles/fluent-theme'
import { consoleRoutes, keepAliveComponentNames } from './router'
import { useAuthStore } from './stores/auth'
import { useConsoleStore } from './stores/console'
import { usePolling } from './composables/usePolling'

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const consoleStore = useConsoleStore()

const clock = ref('')
const clockIso = ref('')
const isDark = ref(false)
const menuOpen = ref(false)
const prefsOpen = ref(false)
const themeMode = ref('light')
const densityMode = ref('normal')
const authLoading = ref(false)
const authError = ref('')
const agentLoaded = ref(false)
let timer

watch(() => consoleStore.agentDrawerOpen, open => { if (open) agentLoaded.value = true })

const routeMeta = computed(() => route.meta?.title ? route.meta : consoleRoutes[0].meta)

function navValue(name) {
  if (name === 'overview') return consoleStore.online ? '实时' : consoleStore.botUnhealthy ? '异常' : '离线'
  if (name === 'groups') return consoleStore.overview?.groupCount ?? ''
  if (name === 'rules') return consoleStore.overview?.kwTotal ?? ''
  if (name === 'audit') return consoleStore.metrics?.messages ?? ''
  if (name === 'system') return consoleStore.modelProfile?.channels?.length ?? ''
  return ''
}

const navItems = computed(() =>
  consoleRoutes.map(item => ({
    path: item.path,
    name: item.name,
    label: item.meta.title,
    icon: item.meta.icon,
    value: navValue(item.name),
  })),
)

const FAVICON_DARK = 'data:image/svg+xml,' + encodeURIComponent("<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 32 32'><rect width='32' height='32' rx='8' fill='#6c9bff'/><g fill='#08111f'><rect x='8' y='17.5' width='3.4' height='7.5' rx='1.7' opacity='.75'/><rect x='14.3' y='11.5' width='3.4' height='13.5' rx='1.7'/><rect x='20.6' y='14.6' width='3.4' height='10.4' rx='1.7' opacity='.88'/></g></svg>")
const FAVICON_LIGHT = 'data:image/svg+xml,' + encodeURIComponent("<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 32 32'><rect width='32' height='32' rx='8' fill='#2d6ae3'/><g fill='#fff'><rect x='8' y='17.5' width='3.4' height='7.5' rx='1.7' opacity='.72'/><rect x='14.3' y='11.5' width='3.4' height='13.5' rx='1.7'/><rect x='20.6' y='14.6' width='3.4' height='10.4' rx='1.7' opacity='.86'/></g></svg>")

function applyFavicon(dark) {
  let link = document.querySelector('link[rel="icon"]')
  if (!link) { link = document.createElement('link'); link.rel = 'icon'; document.head.appendChild(link) }
  link.type = 'image/svg+xml'
  link.href = dark ? FAVICON_DARK : FAVICON_LIGHT
}

function applyDocumentTitle() {
  const title = routeMeta.value?.title
  document.title = title ? `${title} · 群管控制台` : '群管控制台 · Moderation Studio'
}

function navigate(path) {
  router.push(path)
  menuOpen.value = false
}

function applyTheme(dark) {
  isDark.value = !!dark
  const theme = isDark.value ? 'dark' : 'light'
  themeMode.value = theme
  localStorage.setItem('tg-theme', theme)
  applyFluentTheme(theme)
  applyFavicon(isDark.value)
}

function applyDensity(val) {
  const mode = val === 'compact' ? 'compact' : 'normal'
  densityMode.value = mode
  localStorage.setItem('tg-density', mode)
  if (mode === 'compact') {
    document.documentElement.dataset.density = 'compact'
    document.body.dataset.density = 'compact'
  } else {
    delete document.documentElement.dataset.density
    delete document.body.dataset.density
  }
}

function toggleTheme() { applyTheme(!isDark.value) }

const shellPolling = usePolling(() => (auth.authenticated ? consoleStore.loadShell() : Promise.resolve()), 30000, { immediate: false })

async function login(token) {
  authLoading.value = true
  authError.value = ''
  try {
    await auth.login(token)
    await shellPolling.run()
  } catch (e) {
    authError.value = e.response?.data?.error || '登录失败'
  } finally {
    authLoading.value = false
  }
}

async function logout() {
  consoleStore.reset()
  await auth.logout()
  await router.push('/')
}

function authExpired() {
  consoleStore.reset()
  auth.authenticated = false
}

function tickClock() {
  const now = new Date()
  clock.value = now.toLocaleTimeString('zh-CN', { hour12: false })
  clockIso.value = now.toISOString()
}

function onKeyDown(e) {
  if (e.key === 'Escape') {
    if (prefsOpen.value) { prefsOpen.value = false; return }
    if (consoleStore.agentDrawerOpen) { consoleStore.agentDrawerOpen = false; return }
  }
  if (e.metaKey || e.ctrlKey || e.altKey) return
  const tag = (e.target?.tagName || '').toLowerCase()
  if (tag === 'input' || tag === 'textarea' || tag === 'select' || e.target?.isContentEditable) return
  if (e.key === 'r' || e.key === 'R') { e.preventDefault(); consoleStore.triggerRefresh(); return }
  if (e.key === 'k' || e.key === 'K') { e.preventDefault(); consoleStore.agentDrawerOpen = !consoleStore.agentDrawerOpen; return }
  if (e.key === '?') { e.preventDefault(); prefsOpen.value = !prefsOpen.value; return }
  if (e.key >= '1' && e.key <= '5') {
    const idx = Number(e.key) - 1
    if (consoleRoutes[idx]) { e.preventDefault(); navigate(consoleRoutes[idx].path) }
  }
}

watch(() => route.path, () => { applyDocumentTitle(); menuOpen.value = false })

onMounted(async () => {
  window.addEventListener('dashboard-auth-expired', authExpired)
  window.addEventListener('keydown', onKeyDown)
  applyTheme(localStorage.getItem('tg-theme') === 'dark')
  applyDensity(localStorage.getItem('tg-density') === 'compact' ? 'compact' : 'normal')
  applyDocumentTitle()
  await auth.check()
  if (auth.authenticated) await shellPolling.run()
  tickClock()
  timer = setInterval(tickClock, 30000)
})

onUnmounted(() => {
  window.removeEventListener('dashboard-auth-expired', authExpired)
  window.removeEventListener('keydown', onKeyDown)
  clearInterval(timer)
})
</script>

<style>
.skip-link {
  position: absolute;
  left: 12px;
  top: -40px;
  z-index: 3000;
  padding: 8px 14px;
  border-radius: 0 0 8px 8px;
  background: var(--vi-brand);
  color: var(--vi-brand-on);
  font-size: var(--vi-fs-sm);
  font-weight: 600;
  transition: top 140ms var(--vi-ease-standard);
}
.skip-link:focus { top: 0; }
</style>
