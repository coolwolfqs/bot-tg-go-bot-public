// 环境变量 / 配置项文档
export const envVars = [
  { name: 'BOT_TOKEN', desc: 'Telegram Bot Token（必填）', source: 'systemd Environment', secret: true },
  { name: 'CONFIG_PATH', desc: '主配置路径（默认 /var/lib/tg-go-bot/config.json）', source: 'env', default: '/var/lib/tg-go-bot/config.json' },
  { name: 'DATA_PATH', desc: '管理数据路径（data.json：welcome/filters/rules）', source: 'env', default: '/var/lib/tg-go-bot/data.json' },
  { name: 'WORDLISTS_PATH', desc: '外置词表路径（30s 热加载）', source: 'env', default: '/var/lib/tg-go-bot/wordlists.json' },
  { name: 'GROUP_STATE_PATH', desc: '群审核开关持久化（/modoff）', source: 'env', default: '/var/lib/tg-go-bot/group_state.json' },
  { name: 'API_BASE', desc: 'AI 网关地址（如 http://127.0.0.1:3000/v1）', source: 'env' },
  { name: 'API_KEY', desc: 'AI 网关 Key', source: 'env', secret: true },
  { name: 'AI_MODEL', desc: 'AI 主模型（如 Hermes3.6-35B-A3B）', source: 'env', default: 'Hermes3.6-35B-A3B' },
  { name: 'AI_MODEL_FALLBACK', desc: '备用模型列表（逗号分隔，主模型失败按序回退）', source: 'env', default: 'deepseek-v4-flash' },
  { name: 'ALERT_CHAT_ID', desc: '聚合告警发送的 Telegram 聊天 ID', source: 'env' },
]

export const configJson = {
  desc: 'config.json 由机器人 Control API 管理的持久化文件（由 CONFIG_PATH 指定）',
  fields: [
    { field: 'managed_groups', type: 'array[{id,name}]', desc: '托管群白名单（13 个城市群）' },
    { field: 'owner_id', type: 'number', desc: '机器人主人 Telegram ID；0 = 仅白名单校验' },
  ],
}

export const stateFiles = [
  { file: 'config.json', desc: '主配置：托管群 + owner；控制台通过 Control API/ChangeSet 写入', writable: false },
  { file: 'wordlists.json', desc: '词表四节：keyword_patterns / short_sensitive / fwd_probe_words / known_probe_words（热加载）', writable: true },
  { file: 'group_state.json', desc: '群级审核开关（/modoff 持久化）', writable: true },
  { file: 'data.json', desc: '每群管理数据：welcome / filters / rules / warnings', writable: true },
  { file: 'probe_state.json', desc: '试探计数 + 首次见到时间（新号判定）', writable: false },
  { file: 'spam_model.json', desc: '贝叶斯模型 + 判定缓存 + 投票裁决回灌（VoteSpamWords/Users/Normal）', writable: false },
  { file: 'appeal_state.json', desc: '申诉流程状态机', writable: false },
  { file: 'msglog.jsonl', desc: '消息日志（审核轨迹）', writable: false },
]
