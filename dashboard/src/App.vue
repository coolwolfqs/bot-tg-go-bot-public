<template>
  <div v-if="auth.required && !auth.authenticated" class="auth-gate"><div class="auth-card"><div class="brand-symbol"><span></span><span></span><span></span></div><h2>群管控制台</h2><p>请输入部署管理员令牌</p><el-input v-model="authToken" type="password" show-password placeholder="管理令牌" @keyup.enter="login"/><el-button type="primary" :loading="authLoading" @click="login">登录</el-button><small v-if="authError">{{ authError }}</small></div></div>
  <div v-else class="app-shell" :class="{ dark: isDark, 'menu-open': menuOpen }">
    <header class="global-header">
      <div class="product-brand" @click="$router.push('/')">
        <div class="brand-symbol"><span></span><span></span><span></span></div>
        <div><strong>群管控制台</strong><small>Moderation Control</small></div>
      </div>
      <div class="header-context" aria-label="当前模块">
        <span class="context-dot"></span>
        <div><small>当前模块</small><strong>{{ routeMeta.section }}</strong></div>
        <el-icon><ArrowRight /></el-icon>
        <span>{{ routeMeta.title }}</span>
      </div>
      <div class="header-actions">
        <span class="connection"><i></i>{{ online ? '实时连接' : '连接中断' }}</span>
        <el-popover v-model:visible="paletteOpen" placement="bottom-end" :width="300" trigger="click" popper-class="palette-popper">
          <template #reference><button class="icon-btn palette-trigger" aria-label="配置界面配色" title="配置界面配色"><el-icon><Brush /></el-icon></button></template>
          <div class="palette-panel">
            <div class="palette-panel-head"><b>界面配色</b><small>Telegram 主色 · 辅助色可切换</small></div>
            <button v-for="palette in themePalettes" :key="palette.id" class="palette-option" :class="{ selected: paletteId === palette.id }" :aria-pressed="paletteId === palette.id" @click="selectPalette(palette.id)">
              <span class="palette-preview" aria-hidden="true"><i v-for="color in palette.swatches" :key="color" :style="{ backgroundColor: color }"></i></span>
              <span class="palette-option-copy"><b>{{ palette.label }}</b><small>{{ palette.description }}</small></span>
              <span v-if="paletteId === palette.id" class="palette-check" aria-hidden="true">✓</span>
            </button>
          </div>
        </el-popover>
        <button class="icon-btn" :aria-label="isDark ? '切换浅色' : '切换暗色'" @click="toggleTheme"><el-icon><Sunny v-if="isDark"/><Moon v-else/></el-icon></button>
        <button class="icon-btn" aria-label="刷新" @click="refreshPage"><el-icon><Refresh /></el-icon></button>
        <button class="icon-btn menu-btn" aria-label="菜单" @click="menuOpen = !menuOpen"><el-icon><Menu /></el-icon></button>
      </div>
    </header>

    <aside class="sidebar">
      <nav class="side-nav" aria-label="控制台主导航">
        <div v-for="section in navSections" :key="section.label" class="nav-section">
          <div class="side-label">{{ section.label }}</div>
          <button v-for="item in section.items" :key="item.path" :class="{ active: $route.path === item.path }" :aria-current="$route.path === item.path ? 'page' : undefined" @click="navigate(item.path)">
            <span class="nav-icon"><el-icon><component :is="item.icon" /></el-icon></span>
            <span class="nav-copy"><b>{{ item.label }}</b><small>{{ item.desc }}</small></span>
            <span v-if="item.value" class="nav-value">{{ item.value }}</span>
            <el-icon v-else class="nav-arrow"><ArrowRight /></el-icon>
          </button>
        </div>
      </nav>

      <div class="side-section">
        <div class="side-label">服务状态</div>
        <div class="side-service"><i :class="{ down: !online }"></i><span><b>机器人服务</b><small>tg-bot-go</small></span><em>{{ online ? '在线' : '离线' }}</em></div>
        <div class="side-service"><i></i><span><b>管理面板</b><small>:8099</small></span><em>在线</em></div>
        <div class="side-service"><i :class="{ down: degraded }"></i><span><b>AI 审核</b><small>{{ modelName }}</small></span><em>{{ degraded ? '降级' : '正常' }}</em></div>
      </div>

      <div class="node-card">
        <div class="node-ring">{{ healthScore }}</div>
        <div><strong>Telegram Bot</strong><span>{{ version || '—' }}</span></div>
      </div>
    </aside>

    <div class="main-col">
      <div class="page-header">
        <div class="page-heading"><div class="page-breadcrumb"><span>{{ routeMeta.section }}</span><el-icon><ArrowRight /></el-icon><span class="page-kicker">{{ routeMeta.kicker }}</span></div><h1>{{ routeMeta.title }}</h1><p>{{ routeMeta.desc }}</p></div>
        <div class="page-meta"><span>{{ clock }}</span><button @click="refreshPage"><el-icon><Refresh /></el-icon>刷新数据</button></div>
      </div>
      <main class="content">
        <router-view v-slot="{ Component }"><transition name="page" mode="out-in"><component :is="Component" :key="$route.fullPath" /></transition></router-view>
      </main>
    </div>
    <div class="sidebar-mask" @click="menuOpen = false"></div>
  </div>
</template>

<script setup>
import { ref, computed, onMounted, onUnmounted } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api } from './api'
import { defaultThemePalette, themePalettes } from './data/theme-palettes'

const route = useRoute(), router = useRouter()
const online = ref(false), version = ref(''), clock = ref(''), isDark = ref(false), menuOpen = ref(false)
const paletteOpen = ref(false), paletteId = ref(defaultThemePalette)
const auth = ref({ required:false, authenticated:true }), authToken = ref(''), authLoading = ref(false), authError = ref('')
const runtime = ref({}), model = ref({}), overview = ref({})
let timer
const routeInfo = {
  '/': { section:'工作台', title:'运行概览', kicker:'实时运行与风险调度', desc:'集中查看识别链路、模型健康和群组处置状态' },
  '/agent': { section:'运营管理', title:'Agent 场景', kicker:'对话式配置与运营建议', desc:'按应用场景配置受控模式与 Harness，模型统一由模型中心提供' },
  '/setup': { section:'系统配置', title:'首次接入向导', kicker:'OPEN-SOURCE ONBOARDING', desc:'完成凭据、群组、策略和运行就绪检查' },
  '/logs': { section:'工作台', title:'运行日志', kicker:'事件检索与故障定位', desc:'追踪审核判定、服务状态与异常上下文' },
  '/groups': { section:'运营管理', title:'群组管理', kicker:'策略范围与审核开关', desc:'管理托管群组、审核状态与封禁策略' },
  '/words': { section:'运营管理', title:'审核词表', kicker:'规则策略与热加载', desc:'维护关键词、敏感词和试探识别规则' },
  '/whitelist': { section:'运营管理', title:'全局白名单', kicker:'安全边界与统一豁免', desc:'管理员自动同步；群聊审核/处罚旁路，私聊 Agent 仍可对话' },
  '/model': { section:'系统配置', title:'模型配置', kicker:'统一渠道与模型目录', desc:'配置多渠道、自动获取模型，并在服务端安全管理 Token' },
  '/settings': { section:'系统配置', title:'机器人设置中心', kicker:'版本化控制面与策略发布', desc:'统一配置审核、行为、模型决策与处罚模块' },
  '/docs': { section:'参考', title:'规则文档', kicker:'架构与决策说明', desc:'查看审核规则、处理路径和系统设计' },
}
const routeMeta = computed(() => routeInfo[route.path] || routeInfo['/'])
const metrics = computed(() => runtime.value.metrics || {})
const degraded = computed(() => !!metrics.value.degraded)
const modelProfile = computed(() => model.value?.data || model.value || {})
const modelName = computed(() => { const channels = Array.isArray(modelProfile.value.channels) ? modelProfile.value.channels : []; const primary = channels.find(x => x.default) || channels[0]; return primary?.defaultModel || 'AI Gateway' })
const healthScore = computed(() => online.value && !degraded.value ? 100 : online.value ? 72 : 0)
const navSections = computed(() => [
  { label:'工作台', items:[
    { path:'/', label:'运行概览', desc:'风险与运行', icon:'Odometer', value: online.value ? '实时' : '离线' },
    { path:'/logs', label:'运行日志', desc:'最近审核消息', icon:'Document', value: metrics.value.messages ?? '' },
  ] },
  { label:'运营管理', items:[
    { path:'/agent', label:'Agent 服务', desc:'对话式配置', icon:'ChatDotRound', value:'Beta' },
    { path:'/groups', label:'群组管理', desc:'日常配置', icon:'OfficeBuilding', value: overview.value.groupCount ?? '' },
    { path:'/words', label:'审核词表', desc:'规则与热加载', icon:'Collection', value: overview.value.kwTotal ?? '' },
    { path:'/whitelist', label:'全局白名单', desc:'管理员与手工豁免', icon:'CircleCheck', value:'安全' },
  ] },
  { label:'系统配置', items:[
    { path:'/model', label:'模型配置', desc:'渠道与模型目录', icon:'Cpu', value: modelProfile.value.channels?.length ?? '' },
    { path:'/settings', label:'高级策略', desc:'阈值与处置', icon:'SetUp', value:'可选' },
    { path:'/setup', label:'接入检查', desc:'首次部署', icon:'Connection', value:'向导' },
  ] },
  { label:'参考', items:[
    { path:'/docs', label:'规则文档', desc:'架构与处理路径', icon:'Notebook', value:'' },
  ] },
])
function navigate(path){ router.push(path); menuOpen.value=false }
function refreshPage(){ window.dispatchEvent(new CustomEvent('dashboard-refresh')); router.replace({ path:route.path, query:{ _t:Date.now() } }) }
function applyTheme(dark){
  isDark.value = !!dark
  const theme = isDark.value ? 'dark' : 'light'
  localStorage.setItem('tg-theme', theme)
  // Element Plus overlays are teleported to body; keep the theme at document
  // scope as well as on the shell so their text/background tokens agree.
  document.documentElement.dataset.theme = theme
  document.body.dataset.theme = theme
}
function toggleTheme(){ applyTheme(!isDark.value) }
function applyPalette(id){
  const palette = themePalettes.find(item => item.id === id) || themePalettes[0]
  paletteId.value = palette.id
  localStorage.setItem('tg-palette', palette.id)
  document.documentElement.dataset.palette = palette.id
  document.body.dataset.palette = palette.id
}
function selectPalette(id){ applyPalette(id); paletteOpen.value = false }
async function loadShell(){ const [o,r,m]=await Promise.allSettled([api.overview(),api.runtime(),api.models()]); if(o.status==='fulfilled'){overview.value=o.value;online.value=true;version.value=o.value.version||''}else online.value=false; if(r.status==='fulfilled')runtime.value=r.value; if(m.status==='fulfilled')model.value=m.value }
async function login(){authLoading.value=true;authError.value='';try{await api.login(authToken.value);auth.value={required:true,authenticated:true};authToken.value='';loadShell()}catch(e){authError.value=e.response?.data?.error||'登录失败'}finally{authLoading.value=false}}
onMounted(async()=>{ applyPalette(localStorage.getItem('tg-palette') || defaultThemePalette); applyTheme(localStorage.getItem('tg-theme')==='dark'); try{auth.value=await api.authStatus()}catch{}; if(auth.value.authenticated)loadShell(); clock.value=new Date().toLocaleTimeString('zh-CN',{hour12:false}); timer=setInterval(()=>{clock.value=new Date().toLocaleTimeString('zh-CN',{hour12:false}); if(auth.value.authenticated)loadShell()},30000) })
onUnmounted(()=>clearInterval(timer))
</script>

<style>
.auth-gate{height:100%;display:grid;place-items:center;background:#101a2d}.auth-card{width:min(360px,calc(100% - 32px));padding:30px;border-radius:16px;background:#fff;box-shadow:0 18px 50px rgba(0,0,0,.25);text-align:center}.auth-card .brand-symbol{margin:0 auto 14px}.auth-card h2{font-size:calc(20px * var(--ui-font-scale, 1))}.auth-card p{font-size:calc(12px * var(--ui-font-scale, 1));color:#7b879a;margin:8px 0 18px}.auth-card .el-button{width:100%;margin-top:14px}.auth-card small{display:block;color:#e65f6a;margin-top:10px}
:root{--bg:#f3f6fa;--surface:#fff;--surface-2:#f8fafc;--border:#e5ebf3;--border-strong:#d8e1ec;--text:#172033;--text-2:#58677d;--text-3:#94a0b2;--accent:#3978f6;--accent-2:#285ecc;--accent-soft:#eaf1ff;--green:#1ab77d;--amber:#e8a326;--red:#ea6670;--shadow:0 8px 24px rgba(32,55,90,.055)}
*{margin:0;padding:0;box-sizing:border-box}html,body,#app{height:100%}body{font-family:Inter,-apple-system,BlinkMacSystemFont,"PingFang SC","Microsoft YaHei",sans-serif;font-size:calc(14px * var(--ui-font-scale, 1));color:var(--text);background:var(--bg);-webkit-font-smoothing:antialiased}.app-shell{height:100%;display:grid;grid-template-columns:238px minmax(0,1fr);grid-template-rows:58px minmax(0,1fr);background:var(--bg);transition:background .25s,color .25s}.global-header{grid-column:1/-1;display:flex;align-items:center;background:#101a2d;color:white;border-bottom:1px solid rgba(255,255,255,.08);z-index:20}.product-brand{width:238px;height:100%;padding:0 18px;display:flex;align-items:center;gap:11px;border-right:1px solid rgba(255,255,255,.08);cursor:pointer}.brand-symbol{width:30px;height:30px;border-radius:8px;background:linear-gradient(145deg,#4a8aff,#2158cc);display:flex;align-items:flex-end;justify-content:center;gap:2px;padding:8px;box-shadow:0 4px 14px rgba(57,120,246,.35)}.brand-symbol span{width:3px;background:white;border-radius:2px}.brand-symbol span:nth-child(1){height:7px}.brand-symbol span:nth-child(2){height:13px}.brand-symbol span:nth-child(3){height:9px}.product-brand strong,.product-brand small{display:block}.product-brand strong{font-size:calc(13px * var(--ui-font-scale, 1));letter-spacing:.2px}.product-brand small{font-size:calc(9px * var(--ui-font-scale, 1));color:#7f91af;letter-spacing:1px;margin-top:2px}.product-nav{height:100%;display:flex;align-items:center;gap:2px;padding:0 18px;flex:1}.product-nav button{height:36px;border:0;background:none;color:#91a1bb;padding:0 12px;border-radius:7px;font-size:calc(12px * var(--ui-font-scale, 1));display:flex;align-items:center;gap:7px;cursor:pointer;transition:.18s}.product-nav button:hover,.product-nav button.active{background:rgba(255,255,255,.08);color:#fff}.header-actions{display:flex;align-items:center;gap:7px;padding-right:14px}.connection{font-size:calc(11px * var(--ui-font-scale, 1));color:#a7b5ca;margin-right:6px}.connection i{display:inline-block;width:6px;height:6px;border-radius:50%;background:#38d69b;box-shadow:0 0 0 4px rgba(56,214,155,.1);margin-right:7px}.icon-btn{width:32px;height:32px;border:1px solid rgba(255,255,255,.1);background:rgba(255,255,255,.04);color:#a9b7cc;border-radius:7px;display:grid;place-items:center;cursor:pointer}.icon-btn:hover{color:white;background:rgba(255,255,255,.1)}.menu-btn{display:none}.sidebar{grid-row:2;background:var(--surface);border-right:1px solid var(--border);padding:18px 12px;overflow-y:auto;display:flex;flex-direction:column}.side-label{font-size:calc(9px * var(--ui-font-scale, 1));letter-spacing:1.2px;font-weight:700;color:var(--text-3);padding:0 10px;margin-bottom:8px;text-transform:uppercase}.side-nav{display:flex;flex-direction:column;gap:3px}.side-nav button{width:100%;min-height:54px;border:0;background:none;border-radius:9px;padding:7px 9px;display:flex;align-items:center;text-align:left;color:var(--text-2);cursor:pointer;transition:.16s}.side-nav button:hover{background:var(--surface-2);color:var(--text)}.side-nav button.active{background:var(--accent-soft);color:var(--accent-2)}.nav-icon{width:32px;height:32px;border-radius:8px;display:grid;place-items:center;background:var(--surface-2);border:1px solid var(--border)}.side-nav button.active .nav-icon{background:var(--accent);color:white;border-color:var(--accent)}.nav-copy{margin-left:9px;min-width:0}.nav-copy b,.nav-copy small{display:block}.nav-copy b{font-size:calc(12px * var(--ui-font-scale, 1));font-weight:600}.nav-copy small{font-size:calc(10px * var(--ui-font-scale, 1));color:var(--text-3);margin-top:3px}.nav-value{margin-left:auto;font-size:calc(10px * var(--ui-font-scale, 1));font-weight:600;color:var(--text-3)}.side-nav button.active .nav-value{color:var(--accent)}.nav-arrow{margin-left:auto;font-size:calc(11px * var(--ui-font-scale, 1));color:var(--text-3)}.side-section{margin-top:24px;border-top:1px solid var(--border);padding-top:18px}.side-service{display:flex;align-items:center;padding:7px 9px;gap:8px}.side-service>i{width:6px;height:6px;border-radius:50%;background:var(--green);box-shadow:0 0 0 3px color-mix(in srgb,var(--green) 12%,transparent)}.side-service>i.down{background:var(--red)}.side-service span{min-width:0}.side-service b,.side-service small{display:block}.side-service b{font-size:calc(11px * var(--ui-font-scale, 1))}.side-service small{font-size:calc(9px * var(--ui-font-scale, 1));color:var(--text-3);margin-top:2px;max-width:105px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}.side-service em{font-style:normal;font-size:calc(9px * var(--ui-font-scale, 1));color:var(--text-3);margin-left:auto}.node-card{margin-top:auto;border:1px solid var(--border);background:var(--surface-2);border-radius:10px;padding:12px;display:flex;align-items:center;gap:9px}.node-ring{width:34px;height:34px;border-radius:50%;border:3px solid var(--green);display:grid;place-items:center;font-size:calc(10px * var(--ui-font-scale, 1));font-weight:700}.node-card strong,.node-card span{display:block}.node-card strong{font-size:calc(10px * var(--ui-font-scale, 1))}.node-card span{font-size:calc(9px * var(--ui-font-scale, 1));color:var(--text-3);margin-top:3px}.main-col{grid-column:2;grid-row:2;min-width:0;overflow:auto}.page-header{height:108px;padding:20px 28px;display:flex;justify-content:space-between;align-items:flex-end;border-bottom:1px solid var(--border);background:var(--surface)}.page-kicker{font-size:calc(10px * var(--ui-font-scale, 1));color:var(--accent);font-weight:650}.page-header h1{font-size:calc(23px * var(--ui-font-scale, 1));letter-spacing:-.4px;margin:5px 0 3px}.page-header p{font-size:calc(11px * var(--ui-font-scale, 1));color:var(--text-3)}.page-meta{display:flex;align-items:center;gap:12px;color:var(--text-3);font-family:ui-monospace,monospace;font-size:calc(11px * var(--ui-font-scale, 1))}.page-meta button{height:32px;border:1px solid var(--border-strong);background:var(--surface);color:var(--text-2);border-radius:7px;padding:0 11px;display:flex;align-items:center;gap:6px;cursor:pointer}.content{padding:20px 24px 36px;max-width:1540px;margin:0 auto}.card,.el-card{background:var(--surface)!important;border:1px solid var(--border)!important;border-radius:11px!important;box-shadow:var(--shadow)!important}.card-head,.el-card__header{min-height:54px;padding:14px 18px!important;border-bottom:1px solid var(--border)!important;display:flex;align-items:center;justify-content:space-between;font-size:calc(13px * var(--ui-font-scale, 1));font-weight:650}.card-body,.el-card__body{padding:18px!important}.el-table{--el-table-bg-color:var(--surface);--el-table-tr-bg-color:var(--surface);--el-table-header-bg-color:var(--surface-2);--el-table-row-hover-bg-color:var(--accent-soft);--el-table-border-color:var(--border);color:var(--text-2);font-size:calc(12px * var(--ui-font-scale, 1))}.el-table th.el-table__cell{font-weight:600;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1));letter-spacing:.4px;text-transform:uppercase}.el-input__wrapper,.el-select__wrapper{box-shadow:0 0 0 1px var(--border) inset!important;background:var(--surface)!important;border-radius:7px!important}.el-button{border-radius:7px!important}.el-button--primary{--el-button-bg-color:var(--accent);--el-button-border-color:var(--accent)}.el-tabs__item{font-size:calc(12px * var(--ui-font-scale, 1))!important}.el-tabs__active-bar{background:var(--accent)!important}.el-tabs__item.is-active{color:var(--accent)!important}.el-alert{border-radius:8px!important}.page-enter-active,.page-leave-active{transition:opacity .16s ease,transform .16s ease}.page-enter-from{opacity:0;transform:translateY(5px)}.page-leave-to{opacity:0;transform:translateY(-3px)}.sidebar-mask{display:none}.dark{--bg:#0d1422;--surface:#121c2d;--surface-2:#172338;--border:#26334a;--border-strong:#34435d;--text:#e7edf7;--text-2:#a7b4c8;--text-3:#71819b;--accent:#5590ff;--accent-2:#78a5ff;--accent-soft:#1b3156;--shadow:0 8px 24px rgba(0,0,0,.18)}.dark .global-header{background:#0a111e}.dark .el-table{--el-fill-color-lighter:#172338}.dark .el-input__inner,.dark .el-select__selected-item{color:var(--text)!important}.dark .el-form-item__label{color:var(--text-2)!important}@media(max-width:950px){.app-shell{grid-template-columns:210px minmax(0,1fr)}.product-brand{width:210px}.product-nav button{padding:0 8px}.product-nav button:nth-child(3){display:none}}@media(max-width:720px){.app-shell{display:block}.global-header{height:58px;position:sticky;top:0}.product-brand{width:auto;border:0;flex:1}.product-nav,.connection{display:none}.menu-btn{display:grid}.sidebar{position:fixed;left:0;top:58px;bottom:0;width:250px;z-index:30;transform:translateX(-102%);transition:transform .2s;box-shadow:12px 0 28px rgba(0,0,0,.2)}.menu-open .sidebar{transform:translateX(0)}.sidebar-mask{position:fixed;inset:58px 0 0;background:rgba(5,10,20,.38);z-index:25}.menu-open .sidebar-mask{display:block}.main-col{height:calc(100vh - 58px);overflow:auto}.page-header{height:auto;min-height:105px;padding:18px 20px}.page-meta span{display:none}.content{padding:15px}.page-header h1{font-size:calc(20px * var(--ui-font-scale, 1))}}
/* Document-scoped tokens also style teleported Element Plus surfaces. */
html[data-theme="dark"],body[data-theme="dark"]{--bg:#0d1422;--surface:#121c2d;--surface-2:#172338;--border:#26334a;--border-strong:#34435d;--text:#e7edf7;--text-2:#a7b4c8;--text-3:#8292aa;--accent:#5590ff;--accent-2:#78a5ff;--accent-soft:#1b3156;--green:#36d29a;--amber:#f0b84d;--red:#f17b84;--shadow:0 8px 24px rgba(0,0,0,.18)}
html[data-theme="dark"] body,body[data-theme="dark"]{background:var(--bg);color:var(--text)}
body[data-theme="dark"] .el-popper,body[data-theme="dark"] .el-dialog,body[data-theme="dark"] .el-message-box,body[data-theme="dark"] .el-dropdown-menu,body[data-theme="dark"] .el-select-dropdown,body[data-theme="dark"] .el-picker-panel{background:var(--surface)!important;border-color:var(--border)!important;color:var(--text)!important}
body[data-theme="dark"] .el-popper__arrow::before{background:var(--surface)!important;border-color:var(--border)!important}
body[data-theme="dark"] .el-select-dropdown__item,body[data-theme="dark"] .el-dropdown-menu__item,body[data-theme="dark"] .el-dialog__title,body[data-theme="dark"] .el-message-box__title{color:var(--text)!important}
body[data-theme="dark"] .el-select-dropdown__item.hover,body[data-theme="dark"] .el-select-dropdown__item.is-hovering,body[data-theme="dark"] .el-select-dropdown__item.is-selected,body[data-theme="dark"] .el-select-dropdown__item:hover,body[data-theme="dark"] .el-dropdown-menu__item:hover{background:var(--surface-2)!important}
body[data-theme="dark"] .el-dialog__header,body[data-theme="dark"] .el-dialog__body,body[data-theme="dark"] .el-dialog__footer,body[data-theme="dark"] .el-message-box__header,body[data-theme="dark"] .el-message-box__content,body[data-theme="dark"] .el-message-box__btns{background:var(--surface)!important;color:var(--text)!important}
body[data-theme="dark"] .el-input__inner,body[data-theme="dark"] .el-textarea__inner{color:var(--text)!important;background:var(--surface)!important}
body[data-theme="dark"] .el-form-item__label,body[data-theme="dark"] .el-checkbox__label,body[data-theme="dark"] .el-radio__label{color:var(--text-2)!important}
body[data-theme="dark"] .el-table{--el-table-bg-color:var(--surface);--el-table-tr-bg-color:var(--surface);--el-table-header-bg-color:var(--surface-2);--el-table-row-hover-bg-color:var(--accent-soft);--el-table-border-color:var(--border);--el-table-text-color:var(--text-2);--el-table-header-text-color:var(--text-3)}
body[data-theme="dark"] .el-card,body[data-theme="dark"] .el-collapse,body[data-theme="dark"] .el-collapse-item__header,body[data-theme="dark"] .el-collapse-item__wrap{background:var(--surface)!important;border-color:var(--border)!important;color:var(--text)!important}
:root{--ui-font-scale:1.04;--el-font-size-extra-small:calc(12px * var(--ui-font-scale));--el-font-size-small:calc(13px * var(--ui-font-scale));--el-font-size-base:calc(14px * var(--ui-font-scale));--el-font-size-medium:calc(16px * var(--ui-font-scale))}
@media(max-width:720px){:root{--ui-font-scale:1.10}}
</style>
