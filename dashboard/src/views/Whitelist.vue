<template>
  <section class="whitelist-page">
    <section class="card intro-card module-hero">
      <div class="module-hero-main">
        <span class="module-icon"><el-icon><CircleCheck /></el-icon></span>
        <div>
          <span class="module-kicker">GLOBAL EXEMPTION</span>
          <h2>白名单用户完全旁路</h2>
          <p>白名单用户的群聊发言、回调和申诉操作不会进入审核、删除或处罚链；私聊普通文本仍可进入 Agent 对话。现有托管群管理员由机器人每周自动同步。</p>
        </div>
      </div>
      <el-tag type="success" effect="plain">{{ entries.length }} 人</el-tag>
    </section>

    <section class="card manual-card">
      <div class="manual-header">
        <div class="manual-title">
          <span class="manual-icon"><el-icon><Plus /></el-icon></span>
          <div>
            <span class="overline">MANUAL ENTRY</span>
            <h3>添加手工白名单</h3>
            <p>保护不在托管群管理员列表中的固定用户。</p>
          </div>
        </div>
        <el-tag class="manual-badge" effect="plain"><el-icon><CircleCheck /></el-icon>即时生效</el-tag>
      </div>

      <div class="manual-body">
        <div class="manual-primary">
          <label class="field-label" for="whitelist-user-id">Telegram 用户 ID <span>必填</span></label>
          <el-input id="whitelist-user-id" v-model="form.userId" class="id-input" size="large" placeholder="例如 12345" clearable @keyup.enter="add">
            <template #prefix><span class="input-prefix">ID</span></template>
          </el-input>
          <p class="field-help">可在 Telegram 用户信息或 /id 命令中查看。</p>
        </div>

        <div class="manual-optional">
          <div class="optional-head"><span>可选资料</span><small>仅用于后台识别，不影响白名单判定</small></div>
          <div class="optional-grid">
            <div class="form-field">
              <label class="field-label" for="whitelist-name">姓名</label>
              <el-input id="whitelist-name" v-model="form.name" placeholder="例如 张三" clearable @keyup.enter="add" />
            </div>
            <div class="form-field">
              <label class="field-label" for="whitelist-username">用户名</label>
              <el-input id="whitelist-username" v-model="form.username" placeholder="不含 @" clearable @keyup.enter="add">
                <template #prefix><span class="username-prefix">@</span></template>
              </el-input>
            </div>
          </div>
        </div>

        <div class="manual-actions">
          <el-button class="add-button" type="primary" size="large" :loading="saving" @click="add"><el-icon><Plus /></el-icon>加入白名单</el-button>
        </div>
      </div>

      <div class="manual-note"><el-icon><InfoFilled /></el-icon><span>管理员自动条目由每周扫描维护；手工条目可在列表中移除。</span></div>
    </section>

    <section class="card table-card">
      <div class="table-header">
        <div class="table-title">
          <span class="table-icon"><el-icon><List /></el-icon></span>
          <div>
            <span class="overline">CURRENT ENTRIES</span>
            <h3>当前白名单</h3>
            <p>统一查看手工豁免和机器人自动维护的管理员条目。</p>
          </div>
        </div>
        <div class="table-tools">
          <div class="entry-summary">
            <span class="summary-total">{{ entries.length }} 条</span>
            <span class="summary-pill manual-pill"><i></i>手工 {{ manualCount }}</span>
            <span class="summary-pill auto-pill"><i></i>自动 {{ autoCount }}</span>
          </div>
          <el-button class="table-refresh" text @click="load"><el-icon><Refresh /></el-icon>刷新</el-button>
        </div>
      </div>
      <div class="table-scroll">
        <el-table v-loading="loading" class="entries-table" :data="entries" size="small" stripe>
          <el-table-column prop="userId" label="用户 ID" width="150" />
          <el-table-column label="身份" min-width="190">
            <template #default="scope">
              <div class="identity"><b>{{ scope.row.name || '未命名用户' }}</b><small v-if="scope.row.username">@{{ scope.row.username }}</small></div>
            </template>
          </el-table-column>
          <el-table-column label="来源" width="170">
            <template #default="scope">
              <div class="source-tags"><el-tag v-if="scope.row.manual" size="small" type="warning">手工</el-tag><el-tag v-if="scope.row.adminGroups?.length" size="small" type="success">群管理员 {{ scope.row.adminGroups.length }} 群</el-tag></div>
            </template>
          </el-table-column>
          <el-table-column label="管理员群组" min-width="280">
            <template #default="scope"><span class="muted">{{ scope.row.adminGroups?.length ? scope.row.adminGroups.join('、') : '—' }}</span></template>
          </el-table-column>
          <el-table-column label="更新于" width="190"><template #default="scope"><span class="muted">{{ formatTime(scope.row.updatedAt) }}</span></template></el-table-column>
          <el-table-column label="维护方式" width="154" fixed="right">
            <template #default="scope">
              <div v-if="scope.row.manual" class="entry-control">
                <span class="entry-state manual-state"><el-icon><EditPen /></el-icon>手工</span>
                <el-button class="entry-remove" text type="danger" :loading="saving" @click="remove(scope.row.userId)"><el-icon><Delete /></el-icon>移除</el-button>
              </div>
              <span v-else class="entry-state auto-state"><el-icon><Refresh /></el-icon>自动维护</span>
            </template>
          </el-table-column>
          <template #empty><div class="empty">暂无白名单条目；下一次管理员扫描后会自动出现。</div></template>
        </el-table>
      </div>
    </section>
  </section>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { api } from '../api'

const entries = ref([]), loading = ref(false), saving = ref(false)
const form = ref({ userId: '', name: '', username: '' })
const manualCount = computed(() => entries.value.filter(item => item.manual).length)
const autoCount = computed(() => entries.value.filter(item => item.adminGroups?.length).length)
function formatTime(value) { if (!value) return '—'; const date = new Date(value); return Number.isNaN(date.getTime()) ? value : date.toLocaleString('zh-CN', { hour12: false }) }
async function load() { loading.value = true; try { entries.value = (await api.whitelist()).entries || [] } catch (error) { ElMessage.error(error.response?.data?.error || '白名单读取失败') } finally { loading.value = false } }
async function add() {
  const userId = Number(String(form.value.userId).trim())
  if (!Number.isInteger(userId) || userId <= 0) return ElMessage.warning('请输入正整数 Telegram 用户 ID')
  if (entries.value.some(item => Number(item.userId) === userId && item.manual)) return ElMessage.info('该用户已在手工白名单中')
  saving.value = true
  try { await api.saveWhitelist({ add: [{ userId, name: form.value.name, username: form.value.username }], note: `手工加入白名单 ${userId}` }); form.value = { userId: '', name: '', username: '' }; ElMessage.success('已加入白名单'); await load() } catch (error) { ElMessage.error(error.response?.data?.error || '白名单保存失败') } finally { saving.value = false }
}
async function remove(userId) {
  try { await ElMessageBox.confirm(`确认移除用户 ${userId} 的手工白名单？如果他仍是群管理员，自动保护仍会保留。`, '移除白名单', { type: 'warning' }) } catch { return }
  saving.value = true
  try { await api.saveWhitelist({ remove: [userId], note: `移除手工白名单 ${userId}` }); ElMessage.success('已移除手工白名单'); await load() } catch (error) { ElMessage.error(error.response?.data?.error || '白名单保存失败') } finally { saving.value = false }
}
onMounted(load)
</script>

<style scoped>
.whitelist-page{display:grid;gap:16px}
.intro-card{padding:22px 24px;display:flex;align-items:flex-start;justify-content:space-between;gap:20px}
.intro-card h2{font-size:calc(18px * var(--ui-font-scale, 1));margin:7px 0 6px}
.intro-card p{max-width:760px;color:var(--text-2);font-size:calc(12px * var(--ui-font-scale, 1));line-height:1.7}
.overline{display:block;font-size:calc(9px * var(--ui-font-scale, 1));letter-spacing:1.3px;color:var(--accent);font-weight:700}
.card-head{min-height:58px}
.manual-card{overflow:hidden}
.manual-header{display:flex;align-items:center;justify-content:space-between;gap:18px;padding:18px 20px;border-bottom:1px solid var(--border)}
.manual-title{display:flex;align-items:center;gap:12px;min-width:0}
.manual-icon{display:inline-flex;align-items:center;justify-content:center;flex:0 0 38px;width:38px;height:38px;border-radius:11px;background:var(--accent-soft);color:var(--accent);font-size:calc(18px * var(--ui-font-scale, 1))}
.manual-title h3{font-size:calc(15px * var(--ui-font-scale, 1));line-height:1.25;margin:4px 0 3px;color:var(--text)}
.manual-title p{font-size:calc(11px * var(--ui-font-scale, 1));line-height:1.4;color:var(--text-3);margin:0}
.manual-badge{display:inline-flex;align-items:center;gap:4px;flex:0 0 auto;color:var(--accent)!important;background:var(--accent-soft)!important;border-color:var(--border-strong)!important}
.manual-badge .el-icon{font-size:calc(13px * var(--ui-font-scale, 1))}
.manual-body{display:grid;grid-template-columns:minmax(220px,.82fr) minmax(360px,1.55fr) auto;gap:22px;align-items:end;padding:20px}
.field-label{display:flex;align-items:center;gap:7px;margin:0 0 8px;color:var(--text-2);font-size:calc(11px * var(--ui-font-scale, 1));font-weight:650;line-height:1.2}
.field-label span{color:var(--red);font-size:calc(10px * var(--ui-font-scale, 1));font-weight:500}
.id-input :deep(.el-input__wrapper){min-height:42px;background:var(--accent-soft)!important;box-shadow:0 0 0 1px var(--accent) inset!important}
.input-prefix{color:var(--accent);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:calc(10px * var(--ui-font-scale, 1));font-weight:800;letter-spacing:.3px}
.field-help{margin:7px 0 0;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1));line-height:1.4}
.optional-head{display:flex;align-items:baseline;justify-content:space-between;gap:12px;margin:0 0 10px}
.optional-head span{color:var(--text-2);font-size:calc(11px * var(--ui-font-scale, 1));font-weight:650}
.optional-head small{color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1))}
.optional-grid{display:grid;grid-template-columns:1fr 1fr;gap:10px}
.form-field .field-label{font-weight:500}
.username-prefix{color:var(--text-3);font-size:calc(13px * var(--ui-font-scale, 1))}
.manual-actions{display:flex;justify-content:flex-end}
.add-button{min-width:136px;min-height:42px;box-shadow:0 7px 16px color-mix(in srgb,var(--accent) 18%,transparent)}
.manual-note{display:flex;align-items:center;gap:8px;padding:11px 20px;background:var(--surface-2);border-top:1px solid var(--border);color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1));line-height:1.4}
.manual-note .el-icon{flex:0 0 auto;color:var(--accent);font-size:calc(14px * var(--ui-font-scale, 1))}
.table-card{overflow:hidden}
.table-header{display:flex;align-items:center;justify-content:space-between;gap:18px;padding:17px 20px;border-bottom:1px solid var(--border)}
.table-title{display:flex;align-items:center;gap:11px;min-width:0}
.table-icon{display:inline-flex;align-items:center;justify-content:center;flex:0 0 36px;width:36px;height:36px;border-radius:10px;background:var(--accent-soft);color:var(--accent);font-size:calc(17px * var(--ui-font-scale, 1))}
.table-title h3{font-size:calc(15px * var(--ui-font-scale, 1));line-height:1.25;margin:4px 0 3px;color:var(--text)}
.table-title p{font-size:calc(10px * var(--ui-font-scale, 1));line-height:1.35;color:var(--text-3);margin:0}
.table-tools{display:flex;align-items:center;justify-content:flex-end;gap:12px;flex-wrap:wrap}
.entry-summary{display:flex;align-items:center;gap:8px;white-space:nowrap}
.summary-total{color:var(--text-2);font-size:calc(12px * var(--ui-font-scale, 1));font-weight:700}
.summary-pill{display:inline-flex;align-items:center;gap:5px;color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1))}
.summary-pill i{display:inline-block;width:6px;height:6px;border-radius:50%}
.manual-pill i{background:var(--amber)}
.auto-pill i{background:var(--green)}
.table-refresh{display:inline-flex;align-items:center;gap:4px;height:28px;padding:0 8px!important;font-size:calc(10px * var(--ui-font-scale, 1))!important}
.table-refresh .el-icon{font-size:calc(13px * var(--ui-font-scale, 1))}
.table-scroll{overflow-x:auto}
.entries-table{min-width:1120px}
.entries-table :deep(.el-table__header-wrapper th.el-table__cell){height:42px;background:var(--surface-2);color:var(--text-3);font-size:calc(10px * var(--ui-font-scale, 1));font-weight:650}
.entries-table :deep(.el-table__body-wrapper td.el-table__cell){padding:12px 0}
.entries-table :deep(.el-table__row:hover>td.el-table__cell){background:var(--accent-soft)}
.entries-table :deep(.el-table__inner-wrapper::before){display:none}
.identity b,.identity small{display:block}
.identity small{color:var(--text-3);font-size:calc(11px * var(--ui-font-scale, 1));margin-top:3px}
.source-tags{display:flex;gap:5px;flex-wrap:wrap}
.entry-control{display:flex;align-items:center;gap:7px;min-height:26px;white-space:nowrap}
.entry-state{display:inline-flex;align-items:center;gap:4px;height:24px;padding:0 7px;border:1px solid transparent;border-radius:6px;font-size:calc(10px * var(--ui-font-scale, 1));font-weight:600;line-height:1}
.entry-state .el-icon{font-size:calc(12px * var(--ui-font-scale, 1))}
.manual-state{color:var(--amber);background:color-mix(in srgb,var(--amber) 12%,transparent);border-color:color-mix(in srgb,var(--amber) 22%,var(--border))}
.auto-state{color:var(--green);background:color-mix(in srgb,var(--green) 11%,transparent);border-color:color-mix(in srgb,var(--green) 20%,var(--border))}
.entry-remove{height:24px!important;padding:0 4px!important;font-size:calc(10px * var(--ui-font-scale, 1))!important;gap:3px}
.entry-remove .el-icon{font-size:calc(12px * var(--ui-font-scale, 1))}
.muted{font-size:calc(11px * var(--ui-font-scale, 1));color:var(--text-3)}
.empty{padding:28px;color:var(--text-3);font-size:calc(12px * var(--ui-font-scale, 1))}
@media(max-width:1050px){.manual-body{grid-template-columns:1fr 1fr}.manual-actions{grid-column:1/-1;justify-content:flex-end}}
@media(max-width:900px){.intro-card{display:block}.intro-card .el-tag{margin-top:14px}}
@media(max-width:900px){.table-header{align-items:flex-start;flex-direction:column}.table-tools{width:100%;justify-content:space-between}}
@media(max-width:600px){.manual-header{align-items:flex-start;padding:16px}.manual-badge{margin-top:2px}.manual-body{grid-template-columns:1fr;gap:17px;padding:17px 16px}.manual-actions{grid-column:auto}.add-button{width:100%}.manual-note{align-items:flex-start;padding:11px 16px}.optional-head{display:block}.optional-head small{display:block;margin-top:4px}.optional-grid{grid-template-columns:1fr}.table-header{padding:16px}.table-title{align-items:flex-start}.table-title p{max-width:260px}.table-tools{gap:9px}.entry-summary{gap:7px}.table-scroll{margin:0 0 0}.entries-table{min-width:1120px}}
</style>
