<template>
  <div class="groups-page">
    <section class="card groups-card">
      <div class="groups-header module-hero module-hero--compact">
        <div class="groups-title module-hero-main">
          <span class="module-icon"><FluentIcon name="groups" :size="24" /></span>
          <div>
            <span class="module-kicker">MANAGED GROUPS</span>
            <h2>托管群组</h2>
            <p>统一管理各群审核开关、防护、内容规则和消息配置。</p>
          </div>
        </div>
        <div class="groups-tools">
          <div class="groups-summary">
            <span class="summary-total">{{ groups.length }} 个群</span>
            <span class="summary-pill active-pill"><i></i>审核 {{ activeCount }}</span>
            <span class="summary-pill guard-pill"><i></i>防护 {{ protectionCount }}</span>
            <span class="summary-pill safe-pill"><i></i>仅删除 {{ noBan.length }}</span>
          </div>
          <el-tag class="scope-tag" type="success" effect="light"><el-icon><SetUp /></el-icon>群级配置</el-tag>
        </div>
      </div>
      <div class="table-scroll desktop-table-shell">
        <el-table class="group-table" :data="groups" size="small" stripe>
          <el-table-column label="群组" min-width="210">
            <template #default="{row}"><div class="group-identity"><b>{{ row.name }}</b><small>{{ row.id }}</small></div></template>
          </el-table-column>
          <el-table-column label="审核状态" width="166" align="center"><template #default="{row}"><div class="module-action"><el-switch v-model="switches[row.id]" size="small" @change="saveState"/><el-button text type="primary" @click="openDialog(row,'moderation')">配置</el-button></div></template></el-table-column>
          <el-table-column label="入群防护" width="160" align="center"><template #default="{row}"><div class="module-action"><el-tag :type="controlStatus(row).captcha ? 'success' : 'info'" size="small">{{ controlStatus(row).captcha ? '验证码开启' : '防护关闭' }}</el-tag><el-button text type="primary" @click="openDialog(row,'protection')">配置</el-button></div></template></el-table-column>
          <el-table-column label="系统提示" width="220" align="center"><template #default="{row}"><div class="cleanup-status"><el-tag :type="cleanupStatus(row).ready ? 'success' : 'warning'" size="small">{{ cleanupStatus(row).ready ? '可自动删除' : '需检查权限' }}</el-tag><small>{{ cleanupStatus(row).message }}</small></div></template></el-table-column>
          <el-table-column label="内容管理" width="150" align="center"><template #default="{row}"><el-button class="table-action" text type="primary" @click="openDialog(row,'management')">配置规则</el-button></template></el-table-column>
          <el-table-column label="消息设置" width="150" align="center"><template #default="{row}"><el-button class="table-action" text type="primary" @click="openDialog(row,'messages')">欢迎 / 欢送</el-button></template></el-table-column>
          <el-table-column label="处置策略" width="150" align="center"><template #default="{row}"><el-tag v-if="noBan.includes(row.id)" size="small" type="warning" effect="light">仅删除 + 警告</el-tag><span v-else class="policy-normal"><i></i>正常封禁</span></template></el-table-column>
        </el-table>
      </div>
      <div v-if="groups.length" class="mobile-cards group-mobile-list" aria-label="群组卡片列表">
        <article v-for="row in groups" :key="row.id" class="mobile-data-card group-mobile-card">
          <div class="mobile-card-head">
            <div class="group-identity"><b>{{ row.name }}</b><small>{{ row.id }}</small></div>
            <el-tag :type="cleanupStatus(row).ready ? 'success' : 'warning'" size="small">{{ cleanupStatus(row).ready ? '权限正常' : '需检查权限' }}</el-tag>
          </div>
          <div class="group-mobile-status">
            <div class="mobile-field"><span>审核状态</span><div class="mobile-inline-control"><el-switch v-model="switches[row.id]" size="small" @change="saveState"/><b>{{ switches[row.id] ? '已开启' : '已关闭' }}</b></div></div>
            <div class="mobile-field"><span>入群防护</span><el-tag :type="controlStatus(row).captcha ? 'success' : 'info'" size="small">{{ controlStatus(row).captcha ? '验证码开启' : '防护关闭' }}</el-tag></div>
            <div class="mobile-field mobile-field-column"><span>系统提示</span><small>{{ cleanupStatus(row).message }}</small></div>
            <div class="mobile-field"><span>处置策略</span><el-tag v-if="noBan.includes(row.id)" size="small" type="warning" effect="light">仅删除 + 警告</el-tag><span v-else class="policy-normal"><i></i>正常封禁</span></div>
          </div>
          <div class="mobile-card-actions">
            <el-button text type="primary" @click="openDialog(row,'moderation')">审核配置</el-button>
            <el-button text type="primary" @click="openDialog(row,'protection')">入群防护</el-button>
            <el-button text type="primary" @click="openDialog(row,'management')">内容规则</el-button>
            <el-button text type="primary" @click="openDialog(row,'messages')">欢迎 / 欢送</el-button>
          </div>
        </article>
      </div>
      <el-empty v-else class="mobile-empty" description="暂无托管群组" :image-size="56" />
      <div class="groups-foot"><el-icon><InfoFilled /></el-icon><span>入群/退群系统提示由机器人统一延迟 20 秒清理；若显示“需检查权限”，请把机器人设为管理员并开启“删除消息”。</span></div>
    </section>

    <el-dialog v-model="dialog.open" :title="`${dialog.group?.name || ''} · ${dialogTitle}`" width="min(760px, calc(100vw - 30px))" destroy-on-close>
      <div v-if="dialog.loading" class="dialog-loading">加载配置中…</div>
      <template v-else-if="dialog.type==='messages'"><div class="dialog-grid"><div class="form-section"><div class="section-head"><b>欢迎消息</b><el-switch v-model="messages.welcome.enabled" /></div><p>支持 <code>{name}</code>、<code>{id}</code>、<code>{groups}</code>。</p><el-input v-model="messages.welcome.text" type="textarea" :rows="7" maxlength="4000" show-word-limit /></div><div class="form-section"><div class="section-head"><b>欢送消息</b><el-switch v-model="messages.goodbye.enabled" /></div><p>成员离开时发送，默认关闭。</p><el-input v-model="messages.goodbye.text" type="textarea" :rows="7" maxlength="4000" show-word-limit /></div></div></template>
      <template v-else-if="dialog.type==='protection'"><div class="form-section"><div class="section-head"><b>入群验证码</b><el-switch v-model="controls.captcha.enabled" /></div><p>新成员加入后先禁言，完成算术验证后恢复发言。</p><div class="section-head"><b>防刷屏</b><el-switch v-model="controls.antiflood.enabled" /></div><p>短时间发送过多消息时临时限制发言。</p><el-collapse class="advanced"><el-collapse-item title="高级参数" name="flood"><div class="inline-fields"><label>消息数<el-input-number v-model="controls.antiflood.messages" :min="1" :max="100" /></label><label>时间窗口（秒）<el-input-number v-model="controls.antiflood.seconds" :min="1" :max="300" /></label></div></el-collapse-item></el-collapse></div></template>
      <template v-else-if="dialog.type==='management'"><div class="form-section"><div class="section-head"><b>链接限制</b><el-switch v-model="controls.locks.links" /></div><p>最常见的广告入口，建议保持开启。</p><el-collapse class="advanced"><el-collapse-item title="更多消息类型与自定义规则" name="management"><div class="lock-grid"><el-checkbox v-for="x in lockOptions.slice(1)" :key="x.key" v-model="controls.locks[x.key]">{{ x.name }}</el-checkbox></div><el-divider/><div class="section-head"><b>群规</b><span class="muted">/rules 展示</span></div><el-input v-model="controls.rules.text" type="textarea" :rows="4" maxlength="10000" show-word-limit/><el-divider/><div class="section-head"><b>自定义过滤器</b><el-button text type="primary" @click="controls.filters.push({pattern:'',category:'custom'})">新增</el-button></div><div v-for="(f,i) in controls.filters" :key="i" class="filter-line fluent-control-row"><el-input v-model="f.pattern" placeholder="匹配文本"/><el-input v-model="f.category" placeholder="分类"/><el-button text type="danger" @click="controls.filters.splice(i,1)">删除</el-button></div></el-collapse-item></el-collapse></div></template>
      <template v-else-if="dialog.type==='moderation'"><div class="form-section"><div class="section-head"><b>本群识别链</b></div><SettingSwitch v-model="moderation.moderation.keywords" title="关键词识别" desc="常用广告和违规词"/><SettingSwitch v-model="moderation.moderation.bayes" title="智能识别" desc="统计特征辅助判断"/><SettingSwitch v-model="moderation.moderation.ai" title="AI 复核" desc="复杂内容交给模型判断"/><el-collapse class="advanced"><el-collapse-item title="高级阈值与识别模块" name="moderation"><SettingSwitch v-model="moderation.moderation.bio" title="简介识别" desc="检查用户个人简介"/><SettingSwitch v-model="moderation.moderation.garbage" title="垃圾内容识别" desc="乱码与无意义消息"/><div class="inline-fields"><label>警告阈值<el-input-number v-model="moderation.moderation.bayes_warn_score" :min="0" :max="9.9" :step=".1"/></label><label>封禁阈值<el-input-number v-model="moderation.moderation.bayes_ban_score" :min=".3" :max="10" :step=".1"/></label></div></el-collapse-item></el-collapse></div></template>
      <template #footer><el-button @click="dialog.open=false">取消</el-button><el-button type="primary" :loading="dialog.saving" @click="saveDialog">保存配置</el-button></template>
    </el-dialog>
  </div>
</template>

<script setup>
import { ref, computed, onMounted } from 'vue'
import { ElMessage } from 'element-plus'
import { api } from '../api'
import FluentIcon from '../components/FluentIcon.vue'
const groups=ref([]), switches=ref({}), noBan=ref([])
const messages=ref({welcome:{enabled:true,text:''},goodbye:{enabled:false,text:''}}), controls=ref({captcha:{enabled:true},antiflood:{enabled:true,messages:5,seconds:5},rules:{text:''},filters:[],locks:{}}), moderation=ref({moderation:{keywords:true,bayes:true,garbage:true,ai:true,bayes_warn_score:.3,bayes_ban_score:1}}), policyMeta=ref({})
const SettingSwitch={props:['modelValue','title','desc'],emits:['update:modelValue'],template:`<div class="mini-switch"><div><b>{{title}}</b><small>{{desc}}</small></div><el-switch :model-value="modelValue" @update:model-value="$emit('update:modelValue',$event)"/></div>`}
const dialog=ref({open:false,type:'',group:null,loading:false,saving:false}), lockOptions=[{key:'links',name:'链接'},{key:'sticker',name:'贴纸'},{key:'gif',name:'GIF'},{key:'voice',name:'语音'},{key:'photo',name:'图片'},{key:'video',name:'视频'},{key:'forward',name:'转发'}]
const dialogTitle=computed(()=>({messages:'欢迎与欢送',protection:'入群防护',management:'群内容管理',moderation:'内容审核'}[dialog.value.type]||'群组配置'))
const activeCount=computed(()=>groups.value.filter(group=>switches.value[group.id]).length)
const protectionCount=computed(()=>groups.value.filter(group=>controlStatus(group).captcha).length)
const cache=ref({})
function controlStatus(row){return cache.value[row.id]||{captcha:true}}
function cleanupStatus(row){return cache.value[row.id]?.systemMessageCleanup||{ready:false,message:'正在检测机器人删除权限'}}
async function openDialog(row,type){dialog.value={open:true,type,group:row,loading:true,saving:false};try{if(type==='messages')messages.value=await api.groupMessages(row.id);else if(type==='moderation'){const d=await api.groupSettings(row.id);moderation.value=structuredClone(d.effective);policyMeta.value=d}else {controls.value=await api.groupControls(row.id);cache.value[row.id]={...cache.value[row.id],captcha:controls.value.captcha.enabled}}}finally{dialog.value.loading=false}}
function policyDiff(base,value){const out={};for(const k of Object.keys(value||{}))if(value[k]&&typeof value[k]==='object'&&!Array.isArray(value[k])){const d=policyDiff(base?.[k]||{},value[k]);if(Object.keys(d).length)out[k]=d}else if(value[k]!==base?.[k])out[k]=value[k];return out}
async function saveDialog(){dialog.value.saving=true;try{if(dialog.value.type==='messages')await api.saveGroupMessages(dialog.value.group.id,messages.value);else if(dialog.value.type==='moderation'){const tpl=policyMeta.value.templates?.[policyMeta.value.binding?.template]||{};await api.publishGroupSettings(dialog.value.group.id,{template:policyMeta.value.binding?.template||'standard',overrides:policyDiff(tpl,moderation.value),expected_version:policyMeta.value.version,change_note:'更新本群内容审核策略'})}else await api.saveGroupControls(dialog.value.group.id,controls.value);cache.value[dialog.value.group.id]={...cache.value[dialog.value.group.id],captcha:controls.value.captcha?.enabled??true};ElMessage.success('群级配置已保存');dialog.value.open=false}catch(e){ElMessage.error(e.response?.data?.error||'保存失败')}finally{dialog.value.saving=false}}
async function saveState(){const map={};for(const g of groups.value)map[g.id]=!!switches.value[g.id];try{await api.saveGroupState({groups:map});ElMessage.success('审核开关已保存')}catch(e){ElMessage.error(e.response?.data?.error||'保存失败')}}
onMounted(async()=>{try{const cfg=await api.config();groups.value=cfg.managed_groups||[];const gs=await api.groupState();for(const g of groups.value)switches.value[g.id]=gs.groups?.[g.id]===undefined?true:gs.groups[g.id];const summary=await api.controlsSummary();noBan.value=(summary.noBanGroups||[]).map(Number);for(const [id,v] of Object.entries(summary.groups||{}))cache.value[id]=v}catch{}})
</script>

<style scoped>
.groups-page{display:grid;gap:16px}.groups-card{overflow:hidden}.muted{color:var(--text-3);font-size:calc(12px * var(--ui-font-scale, 1))}.overline{display:block;font-size:calc(9px * var(--ui-font-scale, 1));color:var(--accent);letter-spacing:1.3px;font-weight:700;margin-bottom:4px}.groups-header{display:flex;align-items:center;justify-content:space-between;gap:18px;padding:17px 20px;border-bottom:1px solid var(--border)}.groups-title{display:flex;align-items:center;gap:11px;min-width:0}.groups-icon{display:inline-flex;align-items:center;justify-content:center;flex:0 0 36px;width:36px;height:36px;border-radius:10px;background:var(--accent-soft);color:var(--accent);font-size:calc(17px * var(--ui-font-scale, 1))}.groups-title h2{font-size:calc(15px * var(--ui-font-scale, 1));line-height:1.25;margin:4px 0 3px;color:var(--text)}.groups-title p{font-size:calc(10px * var(--ui-font-scale, 1));line-height:1.35;color:var(--text-3);margin:0}.groups-tools{display:flex;align-items:center;justify-content:flex-end;gap:15px;flex-wrap:wrap}.groups-summary{display:flex;align-items:center;gap:9px;white-space:nowrap}.summary-total{color:var(--text-2);font-size:calc(12px * var(--ui-font-scale, 1));font-weight:700}.summary-pill{display:inline-flex;align-items:center;gap:5px;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1))}.summary-pill i{display:inline-block;width:6px;height:6px;border-radius:50%}.active-pill i{background:var(--accent)}.guard-pill i{background:var(--green)}.safe-pill i{background:var(--amber)}.scope-tag{display:inline-flex;align-items:center;gap:4px}.scope-tag .el-icon{font-size:calc(13px * var(--ui-font-scale, 1))}.table-scroll{min-width:0;overflow-x:auto;-webkit-overflow-scrolling:touch}.group-table{min-width:1350px}.table-hint{display:none}.group-table :deep(.el-table__header-wrapper th.el-table__cell){height:42px;background:var(--surface-2);color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1));font-weight:650}.group-table :deep(.el-table__body-wrapper td.el-table__cell){padding:12px 0}.group-table :deep(.el-table__row:hover>td.el-table__cell){background:var(--accent-soft)}.group-table :deep(.el-table__inner-wrapper::before){display:none}.group-identity b,.group-identity small{display:block}.group-identity b{font-size:calc(12px * var(--ui-font-scale, 1));color:var(--text)}.group-identity small{margin-top:4px;font-size:calc(10px * var(--ui-font-scale, 1));font-family:ui-monospace,SFMono-Regular,Menlo,monospace;color:var(--text-3)}.module-action{display:flex;align-items:center;justify-content:center;gap:8px}.cleanup-status{display:grid;justify-items:center;gap:4px}.cleanup-status small{max-width:205px;color:var(--text-3);font-size:calc(9px * var(--ui-font-scale, 1));line-height:1.35}.table-action{font-size:calc(11px * var(--ui-font-scale, 1))!important}.policy-normal{display:inline-flex;align-items:center;gap:5px;color:var(--text-3);font-size:calc(11px * var(--ui-font-scale, 1))}.policy-normal i{width:6px;height:6px;border-radius:50%;background:var(--green)}.groups-foot{display:flex;align-items:center;gap:8px;background:var(--surface-2);padding:12px 18px;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1));line-height:1.4}.groups-foot .el-icon{flex:0 0 auto;color:var(--accent);font-size:calc(14px * var(--ui-font-scale, 1))}.dialog-loading{text-align:center;color:var(--text-3);padding:50px}.dialog-grid{display:grid;grid-template-columns:1fr 1fr;gap:14px}.form-section{border:1px solid var(--border);border-radius:9px;padding:16px;background:var(--surface-2)}.form-section p{font-size:calc(11px * var(--ui-font-scale, 1));line-height:1.6;color:var(--text-3);margin:8px 0 12px}.section-head{display:flex;align-items:center;justify-content:space-between;gap:10px}.section-head b{font-size:calc(13px * var(--ui-font-scale, 1))}.inline-fields{display:flex;gap:14px}.inline-fields label{display:grid;gap:6px;font-size:calc(11px * var(--ui-font-scale, 1));color:var(--text-2)}.lock-grid{display:grid;grid-template-columns:repeat(4,1fr);gap:9px}.filter-line{display:grid;grid-template-columns:1fr 120px auto;gap:8px;margin-top:8px;align-items:center}code{background:var(--accent-soft);padding:2px 4px;border-radius:4px}@media(max-width:900px){.groups-header{align-items:flex-start;flex-direction:column}.groups-tools{width:100%;justify-content:space-between}.table-scroll{padding-bottom:3px}}@media(max-width:700px){.groups-summary{gap:7px}.groups-tools{gap:9px}.dialog-grid{grid-template-columns:1fr}.lock-grid{grid-template-columns:repeat(2,1fr)}.inline-fields{flex-direction:column}}@media(max-width:600px){.groups-header{padding:16px}.groups-title{align-items:flex-start}.groups-title p{max-width:270px}.groups-summary{flex-wrap:wrap}.scope-tag{margin-left:auto}.group-table{min-width:1350px}.filter-line{grid-template-columns:minmax(0,1fr) auto}.filter-line .el-input:first-child{grid-column:1/-1}}
.group-mobile-list{padding:14px 16px 2px}.group-mobile-status{display:grid;gap:8px;margin-top:13px;padding-top:11px;border-top:1px solid var(--border)}.group-mobile-status .mobile-field{padding:0 0 8px;border-bottom:1px solid var(--border)}.group-mobile-status .mobile-field:last-child{padding-bottom:0;border-bottom:0}.group-mobile-status .mobile-field-column{display:grid;gap:4px;justify-items:start}.group-mobile-status .mobile-field-column small{color:var(--text-3);line-height:1.45}.mobile-inline-control{display:flex;align-items:center;gap:8px}.mobile-inline-control b{font-size:calc(11px * var(--ui-font-scale, 1));font-weight:600;color:var(--text-2)}.group-mobile-card .mobile-card-actions{margin-top:12px}.group-mobile-card .mobile-card-actions .el-button{min-height:36px}
</style>
