// 规则文档页「处理路径」的静态回退数据。
// 正常由 Control API 的 Rules() 提供（含中文 name）；本回退必须与当前对外契约保持一致。
// 最后同步：2026-10-29（R133）。
export const pipeline = [
  { n: 0, name: '全局白名单旁路', desc: '命中全局白名单的用户不进入群组内容审核，也不触发自动处罚。', signal: 'whitelist', act: 'allow' },
  { n: 10, name: '管理员身份放行', desc: '已确认的群管理员/群主跳过群组内容审核；身份未知不按管理员处理。', signal: 'administrator', act: 'allow' },
  { n: 20, name: '转发与联系人名片', desc: '检查联系人卡片、转发来源、转发关键词与转发洪泛。', signal: 'forward / contact', act: 'ban' },
  { n: 30, name: '信誉与历史记忆', desc: '结合历史、重复、相似(SimHash)、账号轮换、跨用户与跨群协同。', signal: 'history / repeat / simhash', act: 'ban / vote / warn' },
  { n: 40, name: '关键词（AC 自动机）', desc: '使用外置热加载词表（v5：464 词 / 56 短敏感）计算置信度。', signal: 'keyword confidence', act: 'ban / vote' },
  { n: 45, name: '多机器人提及（R133）', desc: '单条消息点名 ≥2 个不同 @xxxbot 账号 → 邀请刷屏特征直接处置。', signal: 'bot-invite', act: 'restrict' },
  { n: 50, name: '账号-内容联合评分', desc: '合并内容、昵称人设、简介、上下文与行为证据。', signal: 'content / persona / behavior', act: 'ban / vote / warn' },
  { n: 60, name: '本地兜底规则', desc: '生僻字、短文本、垃圾文本、Bayes、简介与服务意图。', signal: 'rare / short / garbage / bayes / bio', act: 'ban / vote / warn / allow' },
  { n: 70, name: 'AI 最终判断', desc: '本地证据不足时先删除消息，再由统一模型中心判断或降级。', signal: 'model confidence', act: 'ban / vote / allow' },
]

// 关键阈值：与 settings.json 有效值 / 代码常量保持一致（最后核对 2026-10-29）。
export const thresholds = [
  { group: '评分档位', key: 'warn / review / restrict', value: '40 / 50 / 85（0–100 统一评分；Warn 删除+警告，Review 复核，Restrict 直接处置）' },
  { group: '评分档位', key: '复核档开票门槛（R126）', value: '≥80 分才开票；<80 分删除+警告（弱证据不再占人工投票）' },
  { group: '控制契约', key: 'AI auto_ban_confidence', value: '默认 0.70；≥0.70 进入直接处置，≥0.55 进入复核' },
  { group: '控制契约', key: 'AI vote_confidence', value: '默认 0.55' },
  { group: '关键词', key: 'AC confidence（词表 v5）', value: '≥0.85 为高置信直接处置参考；0.70–0.84 结合上下文；<0.70 需其它信号' },
  { group: '多机器人提及', key: '不同 @xxxbot 数（R133）', value: '≥2 个 → 85 分直接处置（删除+禁言+跨群同步；NoBan 群降级为删除+通知）' },
  { group: 'Bayes', key: 'ban / warn / min evidence', value: '默认 >1.0 / >0.3 / ≥3' },
  { group: '行为', key: 'newcomer / probe / cross-user', value: '7 天 / 2 次 / 3 个不同用户' },
  { group: '简介', key: 'bio score', value: '探针用户名参考 60；简介高风险参考 75（须结合上下文）' },
  { group: '账号签名', key: 'U / B 分档', value: 'U≥50 或 B≥35 或 B≥20&U≥20 或 B≥20 → 85 分直封（新号+首条/次条孤立广播）' },
  { group: '投票', key: 'limit / timeout', value: '3 票 / 10 分钟' },
  { group: '投票', key: '超时分级（R121 P1）', value: '零票不处罚；偏 spam 禁言 60 分钟；偏 clean 不处罚' },
  { group: '投票', key: '发起侧护栏（R121 P2）', value: '同人同群冷却 60 秒；单群 300 秒内最多 5 张（超限改走删除+警告）' },
  { group: '警告', key: '阈值 / 窗口 / 闩锁', value: '3 次升级；72 小时窗口；触发后计数归零 + 10 分钟冷却（R121 P3）' },
  { group: '验证码', key: '超时 / 待验证状态', value: '超时 3 → 8 分钟（R133）；待验证期间禁言，通过后解除' },
  { group: '命令消息', key: '自动删除（R130）', value: '群内以 / 开头的命令消息 5 秒后自动删除（私聊不删）' },
  { group: '跨群同步', key: '通知 / 台账', value: '仅处理群通知，被同步群不发消息（R131）；台账保留 30 天、去抖 2 秒落盘（R132）' },
  { group: '副作用', key: 'DeleteDelay / outbox', value: '机器人消息 20 秒自动删除；删除与群组动作走持久化 outbox（失败重试，永久失败进 DLQ）' },
  { group: '历史', key: 'HistoryMax', value: '每用户最多保留 8 条近期历史' },
  { group: '转发', key: 'flood window', value: '单群 10 分钟：5 用户或 12 条或同用户 4 条；正文/来源 1 小时 3 用户' },
  { group: '审核 AI', key: 'worker / queues', value: '6 个主 Worker、512 主队列、64 兜底队列、2 个兜底 Worker' },
  { group: '模型 Runtime', key: 'slots / queue / circuit', value: '8 槽位、32 排队；连续 3 次失败熔断 20 秒' },
]
