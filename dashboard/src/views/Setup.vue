<template>
  <div class="setup-page">
    <section class="setup-hero card module-hero">
      <div class="module-hero-main"><span class="module-icon"><FluentIcon name="setup" :size="24" /></span><div><span class="module-kicker">OPEN-SOURCE ONBOARDING</span><h2>把机器人交给群管理员</h2><p>先完成运行就绪检查，再接入群组并发布第一版策略。</p></div></div>
      <el-tag :type="status.ready ? 'success' : 'warning'" effect="light">{{ status.ready ? '可以开始管理' : '还有前置项' }}</el-tag>
    </section>
    <section class="card checklist">
      <div class="card-head"><div class="section-heading"><span class="section-icon"><el-icon><CircleCheck /></el-icon></span><div><span class="overline">READINESS CHECK</span><b>上线前检查</b></div></div><div class="head-actions"><el-button text type="primary" @click="downloadBackup"><el-icon><Download /></el-icon>导出备份</el-button><el-button text type="primary" @click="load"><el-icon><Refresh /></el-icon>重新检查</el-button></div></div>
      <div v-for="item in status.checks" :key="item.key" class="check-row">
        <span class="check-icon" :class="{ ok:item.ok }"><el-icon><CircleCheckFilled v-if="item.ok"/><WarningFilled v-else/></el-icon></span>
        <div><b>{{ item.label }}</b><small>{{ item.ok ? '已满足' : (item.blocking ? '阻塞首次运行' : '建议完成') }}</small></div>
        <el-tag v-if="item.blocking && !item.ok" type="danger" size="small">必需</el-tag>
        <el-tag v-else-if="item.ok" type="success" size="small" effect="plain">通过</el-tag>
      </div>
    </section>
    <section class="flow-grid">
      <article v-for="(step, i) in steps" :key="step.title" class="card flow-card">
        <span class="step-no">0{{ i + 1 }}</span><span class="flow-icon"><el-icon><component :is="step.icon" /></el-icon></span><h3>{{ step.title }}</h3><p>{{ step.text }}</p>
        <el-button v-if="step.path" text type="primary" @click="$router.push(step.path)">{{ step.action }} <el-icon><ArrowRight /></el-icon></el-button>
      </article>
    </section>
    <section class="card usage"><div class="card-head"><div class="section-heading"><span class="section-icon"><el-icon><Notebook /></el-icon></span><b>开源使用规范</b></div></div><div class="rules"><p><b>观察期：</b>首次接入建议先使用“标准”模板观察 24 小时，不立即启用跨群封禁。</p><p><b>调策略：</b>先看证据和误判样本，再调整单群覆盖；不要因单条误判修改全局模板。</p><p><b>可回滚：</b>每次发布都产生版本和审计记录，重大变更先备份，异常优先回滚。</p><p><b>权限：</b>BOT_TOKEN、API_KEY 和服务重启属于部署管理员职责，不在群管页面暴露。</p></div></section>
    <section class="card usage"><div class="card-head"><div class="section-heading"><span class="section-icon"><el-icon><DataAnalysis /></el-icon></span><b>已发现能力</b></div><el-tag type="success" effect="plain">{{ capabilities.length }} 个模块</el-tag></div><div class="rules"><p v-for="item in capabilities" :key="item.id"><b>{{ item.name }}：</b>{{ item.scope }} · {{ item.reload }} · 风险 {{ item.risk }}</p></div></section>
  </div>
</template>

<script setup>
import { ref, onMounted } from 'vue'
import { api } from '../api'
import FluentIcon from '../components/FluentIcon.vue'
const status = ref({ ready:false, checks:[] })
const capabilities = ref([])
const steps = [
  { title:'确认部署', text:'检查机器人凭据、数据目录和服务状态。', icon:'SetUp', path:'/model', action:'查看服务' },
  { title:'接入群组', text:'把机器人加入目标群，并授予删除、禁言、封禁和查看成员权限。', icon:'OfficeBuilding', path:'/groups', action:'管理群组' },
  { title:'发布策略', text:'按群选择标准、宽松或严格模板，再配置单群例外。', icon:'Collection', path:'/settings', action:'配置策略' },
  { title:'观察处置', text:'通过审核事件和申诉结果验证识别质量，必要时回滚。', icon:'DataAnalysis', path:'/logs', action:'查看事件' },
]
async function load(){ try { const [ready, contract] = await Promise.all([api.setupStatus(), api.capabilities()]); status.value = ready; capabilities.value = contract.data?.modules || [] } catch { status.value = { ready:false, checks:[] }; capabilities.value = [] } }
async function downloadBackup(){ const data=await api.setupBackup(); const blob=new Blob([JSON.stringify(data,null,2)],{type:'application/json'}); const a=document.createElement('a'); a.href=URL.createObjectURL(blob); a.download=`tg-go-bot-backup-v${data.version||0}.json`; a.click(); URL.revokeObjectURL(a.href) }
onMounted(load)
</script>

<style scoped>
.setup-page{display:grid;gap:16px}.setup-hero{padding:22px 24px;display:flex;align-items:center;justify-content:space-between}.setup-hero h2{font-size:calc(20px * var(--ui-font-scale, 1));margin:6px 0}.setup-hero p{color:var(--text-3);font-size:calc(12px * var(--ui-font-scale, 1))}.overline{display:block;font-size:calc(9px * var(--ui-font-scale, 1));letter-spacing:1.2px;color:var(--accent);font-weight:700}.checklist{overflow:hidden}.check-row{display:flex;align-items:center;gap:12px;padding:14px 18px;border-top:1px solid var(--border)}.check-icon{width:28px;height:28px;display:grid;place-items:center;border-radius:8px;color:var(--amber);background:color-mix(in srgb,var(--amber) 12%,transparent)}.check-icon.ok{color:var(--green);background:color-mix(in srgb,var(--green) 12%,transparent)}.check-row div{flex:1}.check-row b,.check-row small{display:block}.check-row b{font-size:calc(12px * var(--ui-font-scale, 1))}.check-row small{font-size:calc(10px * var(--ui-font-scale, 1));color:var(--text-3);margin-top:3px}.flow-grid{display:grid;grid-template-columns:repeat(4,1fr);gap:14px}.flow-card{position:relative;padding:19px;min-height:170px}.flow-card>.el-icon{font-size:calc(22px * var(--ui-font-scale, 1));color:var(--accent);margin:18px 0 10px}.step-no{position:absolute;right:18px;top:17px;font-weight:700;font-size:calc(20px * var(--ui-font-scale, 1));font-family:ui-monospace;color:var(--border-strong)}.flow-card h3{font-size:calc(14px * var(--ui-font-scale, 1))}.flow-card p{font-size:calc(11px * var(--ui-font-scale, 1));line-height:1.7;color:var(--text-3);min-height:40px;margin:7px 0}.usage{overflow:hidden}.rules{padding:7px 20px 16px}.rules p{font-size:calc(12px * var(--ui-font-scale, 1));color:var(--text-2);padding:9px 0;border-bottom:1px solid var(--border)}.rules p:last-child{border:0}@media(max-width:900px){.flow-grid{grid-template-columns:repeat(2,1fr)}}@media(max-width:600px){.flow-grid{grid-template-columns:1fr}.setup-hero{align-items:flex-start;gap:14px;flex-direction:column}}
</style>
