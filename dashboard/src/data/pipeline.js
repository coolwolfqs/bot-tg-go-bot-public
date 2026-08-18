// 规则文档页的静态回退数据。
// 正常情况下由 Control API Rules() 返回；该回退必须与当前对外契约保持一致。
export const pipeline = [
  {
    n: 0,
    name: '全局白名单旁路',
    desc: '命中全局白名单的用户不进入群组内容审核，也不触发自动处罚。',
    signal: 'whitelist',
    act: 'allow',
  },
  {
    n: 10,
    name: '管理员身份放行',
    desc: '确认的群管理员跳过群组内容审核；未知身份不能按管理员处理。',
    signal: 'administrator',
    act: 'allow',
  },
  {
    n: 20,
    name: '转发与联系人',
    desc: '检查联系人卡片、转发来源、转发关键词和洪泛行为。',
    signal: 'forward / contact',
    act: 'ban',
  },
  {
    n: 30,
    name: '信誉与历史记忆',
    desc: '结合历史、重复、SimHash、轮换、跨用户和跨群组活动。',
    signal: 'history / repeat / simhash',
    act: 'ban / vote / warn',
  },
  {
    n: 40,
    name: '关键词 AC',
    desc: '使用共享热加载词表和 AC 匹配计算关键词置信度。',
    signal: 'keyword confidence',
    act: 'ban / vote',
  },
  {
    n: 50,
    name: '联合评分',
    desc: '将内容、账号、简介、上下文和行为证据合并决策。',
    signal: 'content / persona / behavior',
    act: 'ban / vote / warn',
  },
  {
    n: 60,
    name: '本地兜底',
    desc: '处理稀有字、短文本、垃圾文本、Bayes、简介和服务意图。',
    signal: 'rare / short / garbage / bayes / bio',
    act: 'ban / vote / warn / allow',
  },
  {
    n: 70,
    name: 'AI 最终判断',
    desc: '本地证据不足时先删除消息，再由统一模型中心完成判断或降级。',
    signal: 'model confidence',
    act: 'ban / vote / allow',
  },
]

export const thresholds = [
  { group: '控制契约', key: 'AI auto_ban_confidence', value: '默认 0.70；达到高置信度才进入自动封禁路径' },
  { group: '控制契约', key: 'AI vote_confidence', value: '默认 0.55；中间区间进入人工投票' },
  { group: '关键词', key: 'AC confidence', value: '默认 >= 0.85 作为高置信本地命中参考；中间区间结合上下文' },
  { group: 'Bayes', key: 'ban / warn / evidence', value: '默认 >1.0 / >0.3 / >=3' },
  { group: '行为', key: 'newcomer / probe / cross-user', value: '7 天 / 2 次 / 3 个不同用户' },
  { group: '简介', key: 'bio score', value: '探针用户名参考 60；简介高风险参考 75；必须结合上下文' },
  { group: '投票', key: 'limit / timeout / timeout mute', value: '3 票 / 10 分钟 / 3 小时' },
  { group: '警告', key: 'window / threshold', value: '72 小时内 3 次警告升级封禁（NoBan 除外）' },
  { group: '历史', key: 'HistoryMax', value: '每用户最多保留 8 条近期历史' },
  { group: '副作用', key: 'DeleteDelay', value: '默认 20 秒；删除和群组动作走持久化 outbox' },
  { group: '转发', key: 'flood window', value: '单群 10 分钟：5 用户或 12 条或同用户 4 条；正文/来源 1 小时 3 用户' },
  { group: '审核 AI', key: 'worker / queues', value: '6 个主 Worker、512 主队列、64 兜底队列、2 个兜底 Worker' },
  { group: '模型 Runtime', key: 'slots / queue / circuit', value: '8 槽位、32 排队；连续 3 次失败熔断 20 秒' },
]

export const flowMermaid = `flowchart TD
  A[收到消息] --> B[全局白名单旁路]
  B --> C[管理员与群组边界]
  C --> D[标准化与特殊规则]
  D --> E[账号与行为证据]
  E --> F[本地规则阶段]
  F --> G{明显正常?}
  G -- 是 --> H[放行并记录]
  G -- 否 --> I[先删除再进入简介/AI]
  I --> J{最终处置}
  J -- 封禁 --> K[动作队列与跨群策略]
  J -- 投票 --> L[临时限制与三票投票]
  J -- 警告 --> M[删除并增加警告]
`
