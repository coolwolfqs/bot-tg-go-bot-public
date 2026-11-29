<template>
  <div class="wizard-pane">
    <section class="card">
      <div class="card-head">
        <div class="section-heading">
          <span class="section-icon"><el-icon><Guide /></el-icon></span>
          <div>
            <b>4 步极简接入向导</b>
            <small>部署完成后无需修改命令行或 .env，按步骤完成机器人连接、群组纳管、模型配置与自检上线。</small>
          </div>
        </div>
        <div class="head-actions">
          <el-button size="small" @click="exportSanitized">导出脱敏配置包</el-button>
          <el-button size="small" :loading="loading" @click="refreshStatus">
            <el-icon><Refresh /></el-icon>刷新自检
          </el-button>
        </div>
      </div>

      <div v-if="checks.length" class="readiness-band">
        <RingGauge
          :value="readyPct"
          :tone="blockingCount ? 'danger' : readyPct === 100 ? 'ok' : 'warn'"
          :size="46"
          :stroke-width="5"
          label="接入进度"
        />
        <div class="readiness-meta">
          <div class="readiness-head">
            <b>已通过 {{ passedCount }} / {{ checks.length }} 项接入检查</b>
            <el-tag size="small" :type="blockingCount ? 'danger' : readyPct === 100 ? 'success' : 'warning'" effect="light">
              {{ blockingCount ? `${blockingCount} 项阻塞` : readyPct === 100 ? '全部就绪' : '可上线' }}
            </el-tag>
          </div>
          <SegmentBar :segments="checkSegments" :height="6" />
        </div>
      </div>

      <div class="card-body">
        <div class="wizard-grid">
          <div class="step-card" :class="checkOk('bot_token') ? 'is-done' : 'is-pending'">
            <div class="step-head">
              <span class="step-num">01</span>
              <b>连接机器人（@BotFather）</b>
              <el-tag size="small" :type="checkOk('bot_token') ? 'success' : 'warning'" effect="plain" style="margin-left: auto">
                {{ checkOk('bot_token') ? '已连接' : '待配置' }}
              </el-tag>
            </div>
            <ol class="step-tips">
              <li>在 Telegram 搜索 <code>@BotFather</code> 发送 <code>/newbot</code> 获取 Token</li>
              <li>发送 <code>/setprivacy</code> 选择机器人并设为 <code>Disable</code>（否则收不到群消息）</li>
            </ol>
            <el-input v-model="botToken" size="small" type="password" show-password placeholder="粘贴 BOT_TOKEN（数字:密钥）" />
            <el-input v-model="alertChatId" size="small" placeholder="可选：告警通知 Chat ID" />
            <div class="step-actions">
              <el-button size="small" :loading="testing" @click="testBot">测试连接</el-button>
              <el-button size="small" type="primary" :loading="saving" @click="saveBot">安全保存凭据</el-button>
            </div>
            <el-alert v-if="botMsg" :title="botMsg" :type="botOk ? 'success' : 'error'" :closable="false" show-icon />
          </div>

          <div class="step-card" :class="checkOk('managed_group') ? 'is-done' : 'is-pending'">
            <div class="step-head">
              <span class="step-num">02</span>
              <b>纳管电报群组</b>
              <el-tag size="small" :type="checkOk('managed_group') ? 'success' : 'warning'" effect="plain" style="margin-left: auto">
                {{ checkOk('managed_group') ? '已纳管' : '待纳管' }}
              </el-tag>
            </div>
            <p class="step-desc">将机器人拉入目标群并授予「删消息 / 禁言 / 封禁」管理员权限。</p>
            <div class="step-actions">
              <el-button size="small" @click="loadGroups">刷新已发现群组 ({{ discovered.length }})</el-button>
              <el-button size="small" plain @click="$router.push('/groups')">前往群组管理</el-button>
            </div>
            <div class="group-tags">
              <el-tag v-for="g in discovered" :key="g.chatId" size="small" effect="plain" type="info">
                {{ g.name || g.chatId }} · {{ g.template }}
              </el-tag>
            </div>
          </div>

          <div class="step-card">
            <div class="step-head">
              <span class="step-num">03</span>
              <b>配置自己的模型（可跳过）</b>
              <el-tag size="small" type="info" effect="plain" style="margin-left: auto">可选增强</el-tag>
            </div>
            <p class="step-desc">支持任意 OpenAI 兼容接口或本地推理服务，也可先以纯规则模式运行，后续随时补配。</p>
            <div class="step-actions">
              <el-button size="small" type="primary" plain @click="$router.push({ path: '/system', query: { tab: 'models' } })">前往模型中心配置</el-button>
              <el-button size="small" @click="$router.push({ path: '/calibration', query: { tab: 'samples' } })">进入观察标注</el-button>
            </div>
          </div>

          <div class="step-card" :class="ready ? 'is-done' : 'is-pending'">
            <div class="step-head">
              <span class="step-num">04</span>
              <b>终态自检与上线</b>
              <el-tag size="small" :type="ready ? 'success' : 'danger'" effect="plain" style="margin-left: auto">
                {{ ready ? '全部就绪' : '存在阻塞项' }}
              </el-tag>
            </div>
            <div class="check-rows">
              <div v-for="c in checks" :key="c.key" class="check-row">
                <el-icon :class="c.ok ? 'ico-ok' : 'ico-bad'">
                  <CircleCheckFilled v-if="c.ok" />
                  <WarningFilled v-else />
                </el-icon>
                <span>{{ c.label }}</span>
                <el-tag size="small" :type="c.ok ? 'success' : c.blocking ? 'danger' : 'warning'" effect="plain" style="margin-left: auto">
                  {{ c.ok ? '通过' : c.blocking ? '阻塞' : '建议' }}
                </el-tag>
              </div>
            </div>
          </div>
        </div>
      </div>
    </section>
  </div>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { CircleCheckFilled, Guide, Refresh, WarningFilled } from '@element-plus/icons-vue'
import { api } from '../../api'
import RingGauge from '../../components/viz/RingGauge.vue'
import SegmentBar from '../../components/viz/SegmentBar.vue'

const loading = ref(false)
const testing = ref(false)
const saving = ref(false)
const botToken = ref('')
const alertChatId = ref('')
const botMsg = ref('')
const botOk = ref(true)
const discovered = ref([])
const checks = ref([])
const ready = ref(false)

const checkOk = (key) => !!checks.value.find(c => c.key === key)?.ok
const passedCount = computed(() => checks.value.filter(c => c.ok).length)
const blockingCount = computed(() => checks.value.filter(c => !c.ok && c.blocking).length)
const readyPct = computed(() => (checks.value.length ? Math.round((passedCount.value / checks.value.length) * 100) : 0))
const checkSegments = computed(() => [
  { value: passedCount.value, color: 'var(--vi-success)' },
  { value: blockingCount.value, color: 'var(--vi-danger)' },
  { value: Math.max(0, checks.value.length - passedCount.value - blockingCount.value), color: 'var(--vi-warning)' },
])

async function refreshStatus() {
  loading.value = true
  try {
    const res = await api('/api/setup/status')
    checks.value = res?.checks || []
    ready.value = !!res?.ready
  } finally {
    loading.value = false
  }
}
async function loadGroups() {
  const res = await api('/api/groups/discover')
  discovered.value = res?.groups || []
}
async function testBot() {
  testing.value = true
  botMsg.value = ''
  try {
    const res = await api('/api/setup/bot/test', { method: 'POST', body: { token: botToken.value } })
    botOk.value = true
    botMsg.value = `连接成功：@${res.bot.username} (ID: ${res.bot.id})，隐私关闭=${res.bot.canReadAllGroupMessages}`
  } catch (e) {
    botOk.value = false
    botMsg.value = e?.message || '连接失败'
  } finally {
    testing.value = false
  }
}
async function saveBot() {
  saving.value = true
  try {
    const res = await api('/api/setup/bot/save', { method: 'POST', body: { token: botToken.value, alertChatId: alertChatId.value } })
    botOk.value = true
    botMsg.value = res?.message || '已保存'
    await refreshStatus()
  } catch (e) {
    botOk.value = false
    botMsg.value = e?.message || '保存失败'
  } finally {
    saving.value = false
  }
}
async function exportSanitized() {
  const data = await api('/api/setup/export-sanitized')
  const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `tg-go-bot-portable-${new Date().toISOString().slice(0, 10)}.json`
  a.click()
  URL.revokeObjectURL(url)
}
onMounted(() => { refreshStatus(); loadGroups() })
</script>

<style scoped>
.wizard-pane { display: flex; flex-direction: column; gap: 14px; }
.readiness-band {
  display: flex; align-items: center; gap: 14px; padding: 12px 18px;
  border-bottom: 1px solid var(--vi-border); background: var(--vi-surface-2);
}
.readiness-meta { flex: 1; display: flex; flex-direction: column; gap: 8px; }
.readiness-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; font-size: 13px; }
.wizard-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(300px, 1fr)); gap: 14px; }
.step-card {
  position: relative; overflow: hidden;
  display: flex; flex-direction: column; gap: 10px;
  padding: 14px 16px; border-radius: var(--vi-radius-md, 10px);
  border: 1px solid var(--vi-border); background: var(--vi-surface-2);
  transition: border-color 0.2s ease, transform 0.2s ease;
}
.step-card:hover { border-color: var(--vi-border-strong); }
.step-card::before { content: ""; position: absolute; inset: 0 0 auto 0; height: 2px; background: var(--vi-border); }
.step-card.is-done::before { background: var(--vi-success); }
.step-card.is-pending::before { background: var(--vi-warning); }
.step-head { display: flex; align-items: center; gap: 8px; }
.step-num {
  font-family: var(--vi-font-mono, monospace); font-size: 11px; font-weight: 700;
  padding: 2px 6px; border-radius: 6px; background: var(--vi-brand-soft); color: var(--vi-brand);
}
.step-head b { font-size: 13.5px; color: var(--vi-text); }
.step-tips { margin: 0; padding-left: 18px; font-size: 12px; color: var(--vi-text-2); line-height: 1.6; }
.step-tips code { background: var(--vi-surface); color: var(--vi-brand); padding: 1px 5px; border-radius: 4px; border: 1px solid var(--vi-border); }
.step-desc { margin: 0; font-size: 12.5px; color: var(--vi-text-2); line-height: 1.5; }
.step-actions { display: flex; gap: 8px; flex-wrap: wrap; }
.group-tags { display: flex; gap: 6px; flex-wrap: wrap; }
.check-rows { display: flex; flex-direction: column; gap: 6px; }
.check-row {
  display: flex; align-items: center; gap: 8px; padding: 6px 10px;
  border-radius: 6px; border: 1px solid var(--vi-border); background: var(--vi-surface); font-size: 12.5px;
}
.ico-ok { color: var(--vi-success); }
.ico-bad { color: var(--vi-danger); }
</style>
