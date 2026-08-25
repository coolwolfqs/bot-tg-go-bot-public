# TG 群管机器人架构

> 架构 v11（R81）：审核状态机 + 人工门禁学习 + 有界并发 + 统一运行观测 + 持久化副作用队列 + 全局白名单旁路 + 统一 ChangeSet + 全局模型中心/Harness + Agent 三场景
> 源码：本仓库 ｜ 部署：由部署者自行配置（systemd 或容器）
> 变更：R38 提取惩罚域 `internal/punish`，审核开关归一到 `common`（含持久化），
> 消除 appeal/platform → moderation 的跨域耦合；admin 仅保留读取 moderation 管理员身份缓存的窄依赖。

## 一、依赖分层（低耦合）

R61 起增加 `internal/controlapi` 作为本机控制适配器。它只调用各领域公开接口；8099 通过版本化 HTTP 契约读取能力、群组聚合状态并发布 ChangeSet，不再直接拥有机器人领域校验。R64 起群审核开关也通过 system ChangeSet 进入 common 数据所有者，8099 兼容接口不再直接写 `group_state.json`。

```
Layer 0 基础设施（叶子，零内部依赖）
  common     配置 / 词表+AC自动机 / 群控制状态(审核开关+持久化) / 群组配置(NoBanGroups)
  tgapi      Telegram API 封装（共享 client+超时/熔断；删除、处罚、通知持久化队列）
  telemetry  运行观测（Telegram 调用延迟/错误分类、动作结果、管理员缓存、学习指标）
  whitelist  全局用户白名单（手工条目 + 托管群管理员自动同步；统一更新入口）
  registry   注册表分发框架

Layer 1 领域包
  punish     处罚域：封禁冷却(banCooldown) + 自动警告计数(warnCount) + 跨群同步封禁(SyncBan)
             ── 处罚状态唯一持有者；仅依赖 common + tgapi

Layer 2 业务引擎
  moderation 审核引擎：本地判定状态机 + AI worker + 人工复核 + 两小时学习提案
             ── 依赖 common + model + punish + registry + tgapi + telemetry + whitelist；门面不得依赖其审核决策，admin 仅可读取管理员身份缓存

Layer 3 门面（对外交互层，只依赖下层）
  admin      群内管理命令（/ban /kick /warn /config…）→ common + moderation（管理员身份缓存只读）+ punish + registry + tgapi
  appeal     私聊解封申诉（/start 流程）→ common + punish + registry + tgapi + telemetry
  platform   平台级命令（/modon /modoff /target…）→ appeal + common + registry + tgapi
  model      统一模型中心（多渠道、服务端模型发现、Secret Store、路由和协议归一化 Runtime）→ common
  agent      Agent 对话模块（私聊/群聊触发）→ common + model + registry + tgapi；只持有全局三场景、受控模式和 Harness 引用
  controlapi 本机 Control API（模块/规则/Profile/ChangeSet/Runtime/Model/Agent completion）→ common + admin + agent + model + telemetry + whitelist；运行时快照由组合根注入接口

组合根
  cmd/bot    boot（配置/worker池）→ 注册 → 主循环（不丢更新）
```

```
依赖图（go list 实测）：
  common/whitelist/telemetry ─────────► (leaf)
  registry → whitelist
  tgapi   → telemetry
  punish   → common, tgapi
  model      → common
  moderation → common, model, punish, registry, tgapi, telemetry, whitelist
  admin    → common, moderation, punish, registry, tgapi
  appeal   → common, punish, registry, tgapi
  platform → appeal, common, registry, tgapi
  agent    → common, model, registry, tgapi
  controlapi → admin, agent, common, model, telemetry, whitelist
  cmd/bot  → 全部（组合根）
```

**原则**：依赖只朝下（高层→低层），无环；业务模块不互相依赖对方的决策/可变状态。
公共能力下沉到领域包（punish）或基础设施（common），而非互相调用；admin → moderation 是受架构检查约束的只读身份缓存例外。

## 二、数据所有权（数据内聚）

每份数据**只有一个持有者**，由持有者决定读写接口与持久化：

| 数据 | 持有者 | 持久化 | 谁读写 |
|------|--------|--------|--------|
| 托管群配置 / 不封禁群 / 审核开关 | common | config.json / **group_state.json**（R38：/modoff 重启不丢） | platform(modon/modoff) / admin(config) / moderation(执行) |
| 关键词词表 + AC 自动机 | common | wordlists.json（热加载） | moderation 只读 |
| 封禁冷却 / 自动警告计数 / 跨群同步封禁 | **punish** | warn_state.json（冷却内存态） | moderation(封禁时记) / appeal(申诉前查) / admin(/ban 触发同步) |
| 检测状态（history/crossDup/fwd/rot/跨群/试探/首次见到） | moderation | probe_state.json（试探+首次见到） | moderation 自洽 |
| 人工裁决学习事件 / 两小时规则提案 | moderation | learning_events.jsonl / learning_proposals.json | 人工裁决写入；AI 分析；ChangeSet 发布 |
| 学习模型（贝叶斯/指纹/管理员判定） | moderation | spam_model.json | 只有人工最终裁决可持久化训练 |
| 简介缓存 / 判定缓存 / 指纹库 | moderation | 内存（TTL/容量限制） | moderation 自洽 |
| 管理员缓存 | moderation | 内存 + `admin_cache.json`（启动预热、每周全量刷新；成员事件即时更新） | moderation / voting |
| 全局白名单 | **whitelist** | `whitelist.json`（0600，原子写；手工来源 + 管理员群来源） | registry 只读；admin_cache 自动同步；controlapi 通过 ChangeSet 更新 |
| 管理数据（警告记录/过滤规则/欢迎/验证码/统计） | admin | data.json | admin 自洽 |
| 模型渠道、发现目录、路由 | **model** | `model-registry.json`（0600，原子写） | 模型中心配置；审核、Agent 和学习循环只提交模型引用 |
| 模型 Token | **model** | `model-secrets.json`（0600，独立原子写） | 仅模型 Runtime 读取；Control API、8099、Agent 配置和审计均不回显 |
| Agent 全局三场景、受控模式、Harness 引用 | **agent** | `agent-profiles.json`（0600，原子写；新格式 `scenarios`） | 8099 通过 Control API 配置；不保存群组、渠道、Token 或提示词 |
| Harness 模板、模型路由、输出协议 | **model** | `model-registry.json`（0600，原子写） | 模型中心统一维护；审核、Agent 和后续模块只引用 Harness/Route |
| 申诉状态（次数/冷却/流程） | appeal | appeal_data.json | appeal 自洽 |
| 删除/处罚副作用 | tgapi | delete_outbox.jsonl / action_outbox.jsonl | moderation/punish/admin 只入队；tgapi 执行 |
| 更新断点 | cmd/bot | update_offset.txt | main 自洽 |

**内聚检查**：无跨包共享的可变状态（每个 map/mutex 都有唯一 owner）；
跨域需要的能力通过领域包公共 API 调用，不直接摸他人状态。

## 三、审核检测管线（moderation，R1-R37）

```
群消息
  ├─ registry 全局白名单旁路（第一步；群聊内容/命令/回调旁路，私聊 Agent 例外）
  ├─ 管理员硬豁免（审核模块内的第二道保护；身份未确认按普通成员继续审核）
  ├─ 首次见到记录（仅观察时长弱信号，不冒充 Telegram 注册时间）
  ├─ 群管帮助意图（怎么解封/解禁/申诉）明确放行
  ├─ 特殊词（导航→回复 / 签到·在·箜闲→删+警告）【R30/P4】
  ├─ 转发回复者监测 / 联系人名片 → 直封【R31】
  ├─ 转发刷屏/同源/同文本【R10/R25】
  ├─ 管理员判定记忆（> 判定缓存）【R26/R28】
  ├─ 跨用户重复（≥3 不同用户）【R8/P2】
  ├─ SimHash 近似垃圾（8 分块索引）【5.3】
  ├─ 历史/重复/轮换统计（群内 + 跨群聚合）【5.2】
  ├─ 本地关键词 AC ≥0.85 封 / 0.5-0.85 转投票【R6】
  ├─ 联合评分 U×C×persona → ban/vote/warn【R3/R5/R14】
  ├─ 生僻字试探 L2（新号+试探→直封）【R12/5.1】
  ├─ 短词块：敏感词/变体字/无意义/孤立短词/单字拆分/上下文守卫【R7/R19-R22】
  ├─ 乱码 → 删+警告；贝叶斯 → 拦/警告【R11】
  ├─ 简介分级（≥75 投票 / ≥50 警告 / 新号≥50 直封）【R24/5.1】
  ├─ 本地明确正常 → 直接放行，不占 AI 队列
  └─ 本地有疑点但无法定案 → AI worker 池（6 并发；512 主队列 + 64 降级队列）
       进入 AI 一律先删 → 高置信违规封禁 / 不确定或模型失败交人工 / normal 不追加处罚

人工垃圾裁决才回灌贝叶斯、指纹和 few-shot；人工正常裁决形成反例。每两小时 AI 对最近
500 条人工裁决做分类分析，但仅生成 `pending_changeset` 提案。提案必须至少有 2 条人工垃圾
证据且没有人工正常冲突，正式词库仍由 System ChangeSet 审核发布，杜绝误判自动污染。
```

### 三级处理（防误伤降级）

| 级别 | 场景 | 动作 |
|------|------|------|
| 🔨 ban | 实锤（关键词≥0.85 / 双高分 / 新号+试探 / AI≥0.70 / 管理员一票） | 删+禁言+**punish.SyncBan 跨群同步**+冷却记录 |
| 🗳️ vote | 低置信（0.55-0.70 / 试探词首次 / 孤立白名单短词） | 临时禁言+3 票，超时禁言 3h；管理员一票定案 |
| ⚠️ warn | 中等风险（乱码/短敏感/贝叶斯中分/简介中分） | 删+警告提醒，不禁言不同步；72h 3 次升级封禁 |
| ✅ 放行 | normal / 白名单 / 有上下文 | 记录日志可复盘 |

## 四、注册表分发（registry）

`Handler{Name, Priority, Match, Handle}` 按优先级分发，第一个消费的 handler 停止分发。
- `Registry.Dispatch` 在 handler 之前调用 `whitelist.ShouldBypass`；白名单用户的群聊更新统一丢弃，私聊 Agent 文本作为控制面例外，新模块无需重复写豁免判断。
- 群命令：`admin:group-command(pri2)` → `platform:group-command(pri3)`（admin 未命中才落 platform）
- 群消息：`moderation:group-message(pri6)` 消费
- 私聊：`moderation:pm-special-word(pri0)` → `appeal:private-message(pri1)`
- 回调/成员事件：`moderation:vote-callback(pri10)` / `moderation:chat-member(pri1)`

新模块 = 新建 `internal/xxx/` + `xxx.Register(router)`，平台零改动。

## 五、可靠性保障

| 措施 | 说明 |
|------|------|
| panic 恢复 | 统一 `common.RecoverGoroutine`（全仓后台 goroutine 兑底） |
| 不丢更新 | 队列阻塞投递（Telegram offset 已确认）+ 断点续拉（update_offset.txt）|
| 网络超时/熔断 | Telegram transport 统一记录 method、状态、P50/P95/max 和 EOF/timeout/5xx/429；连续失败按方法短暂熔断，轮询仍由自身指数退避恢复 |
| 删除可靠性 | 所有审核/投票/机器人提示消息进入 `delete_outbox.jsonl`；按 chat+message 去重，由 6 个独立 worker 重试（审核删除优先、审核失败退避≤30s、最长 72h），重启自动重放；删除不占用消息审核 worker |
| 处罚可靠性 | 禁言/封禁/解禁/跨群同步进入 `action_outbox.jsonl`，4 worker 按禁言→封禁→解禁优先级执行，失败分类后退避重试，重启自动重放 |
| 通知隔离 | 审核提示进入有界发送队列（2 worker）；通知失败不阻塞审核，发送成功后再登记删除任务 |
| 并发隔离 | 普通更新按群分片到 8 个 worker；回调独立 4 worker；投票 action/send/ack 分别为 4/2/2 个有界队列，队列深度和容量通过 Control API 暴露 |
| AI 故障 | 主备模型回退 + 连续失败 10 次降级模式（短/转投票）+ 告警（P5）|
| 内存边界 | 每张状态表有容量上限 + TTL/定时清扫（history 48h / 冷却 30min / 缓存半衰期）|
| 优雅退出 | 信号后等 worker 收尾 + 落盘（断点/学习样本/群状态/管理数据）|
| 快速回滚 | 版本化二进制 `bot-R<版本>`（archive/ 保留旧版）|

### 运行时识别与降级观测（R60+）

- 消息历史对外只提供快照副本，审核 worker 不得持有可变 slice 的底层存储。
- AI 主队列使用固定容量和固定 worker 数；队列满时进入独立的有界本地降级队列，避免在 Telegram 更新接收路径执行删除、禁言或投票等网络操作。
- 降级队列也满时才允许最后的异步兜底；队列满、AI 失败、缓存命中和处置结果通过周期统计日志汇总。
- 统一观测：机器人 Control API 输出主机/进程/引擎/学习/Telegram 调用/动作队列/管理员缓存和 Model Runtime 快照；模型 Runtime 使用固定并发槽位、有限排队和渠道+模型短熔断，过载返回可重试状态，8099 只认证适配，日志仅保留人类可读尾部和历史聚合。

## 六、运维要点

- 配置：`config.json`（托管群）；`wordlists.json`（词表外置热加载，30s 生效）
- 状态文件：`spam_model.json` / `probe_state.json` / `warn_state.json` / `group_state.json` / `data.json` / `appeal_data.json` / `msglog.jsonl` / `delete_outbox.jsonl` / `action_outbox.jsonl` / `managed_group_removals.json` / `admin_cache.json` / `whitelist.json` / `update_offset.txt`
- 环境变量：`BOT_TOKEN` `API_BASE` `API_KEY` `AI_MODEL` `AI_MODEL_FALLBACK` `ALERT_CHAT_ID`（systemd `[Service]` 段；首次启动只迁移旧审核/Agent 配置到模型中心，旧文件保留回滚，不再作为 8099 写入权威）
- 生产环境时区按部署者配置（日志排查以实际时区为准）
- 部署：`scripts/build.sh` → scp `bot-R<版本>` → 重启 → journalctl 核对
- 加词流程：`go run ./scripts/check_words.go 新词`（查覆盖）→ 编辑 `wordlists.json` → 30s 内热加载，零重启

## 七、扩展新功能（标准姿势）

1. 新建 `internal/xxx/`，**只依赖下层**（common/tgapi/registry/punish），不依赖兄弟业务模块
2. 若共享能力（处罚/开关/词表）缺失 → 先下沉到 punish/common，再使用
3. 写 `Register(r)` 注册 handler（Match + Handle + Priority）
4. `main.go` 加一行 `xxx.Register(router)`
5. 测试：单元（白盒）+ 全量 `go test -race ./...`
6. 在 Control API 注册模块 Schema、风险、生效策略、健康状态和规则阶段
7. 控制台只消费 `/api/v1/capabilities` 与 ChangeSet；不得新增直写机器人 JSON 的页面接口

### R66 运行可靠性与副作用队列（08-13）

1. Telegram 外部调用统一经过有界超时、禁用不稳定连接复用、方法级短熔断和错误分类，审核决策不再等待处罚/通知网络。
2. 删除、禁言、封禁、解禁、跨群同步和机器人提示均使用可重放队列；JSONL 事件流支持去重、重试、优先级、重启恢复和后台压缩。
3. Control API `runtime` 的 `operations` 暴露 Telegram P50/P95、错误类型、动作队列、管理员缓存和学习周期；8099 Overview 展示可靠性状态，Logs 支持网络/删除/动作/决策/学习筛选。

### R67 全局白名单旁路（08-13）

1. 白名单由 `internal/whitelist` 单独持有，手工条目和托管群管理员自动条目分别记录来源；文件使用 0600 权限和原子替换，重启不丢失。
2. `internal/registry` 在所有业务 handler 之前统一判断用户 ID。白名单用户的群消息、群命令、申诉回调、投票回调和成员操作都不进入机器人业务链；私聊普通文本允许进入 Agent 控制面，但不会进入群组审核/处罚链；出入群系统消息作为全局清理事件例外放行。
3. 管理员缓存成功全量扫描后同步白名单；每周扫描清理已降权的自动来源，但不影响手工白名单。管理员扫描失败保留上一份名单。
4. 8099 通过 system ChangeSet 管理手工白名单，system profile 同时展示自动与手工来源；控制台不直接写 `whitelist.json`。
5. 主人守卫的策略性退群先持久化 `managed_group_removals.json` 意图，再调用 Telegram `LeaveChat`；成功后立即从 `managed_groups` 发布移除。若进程或磁盘在中间失败，启动和五分钟守卫会重放未完成项。`managed_groups` 发布只通知派生状态所有者：管理员缓存与管理员自动白名单立即、启动时和定时幂等收敛；手工白名单与独立 `group_state.json` 不参与删除。

### R79 统一模型中心与 Agent 场景（08-15）

1. `internal/model` 是所有模型服务的唯一运行时权威：多渠道、服务端 `/models` 自动发现、Secret Store、默认/备用路由、超时和 OpenAI-compatible 响应归一化均在此完成。
2. `model-registry.json` 只保存渠道元数据、目录和路由；`model-secrets.json` 独立保存 Token，权限 0600，浏览器与 Control API 永不读取旧值。
3. 内容审核、两小时学习循环、8099 Agent、Telegram 私聊和第二阶段群聊都调用同一个模型 Runtime；错误、空内容、reasoning-only 和异常 wrapper 统一进入主备回退，不把原始协议透传给用户。
4. `internal/agent` 只持有 `agent-profiles.json` 中的场景入口和 `harnessRef`；Harness 提示词/输出约束/上下文范围/轮数/工具白名单全部归 `internal/model`，Agent 不再持有渠道地址或 Token。
5. 旧 `/agent/services` 写接口返回 410 迁移提示；旧文件和运行时回退仅保留升级兼容，不形成新的配置入口。R80 验收后活动 `agent-services.json` 已去除历史密钥字段，旧版本回滚所需原文件仅保存在 0600 的部署备份中。

### R80 Runtime 稳定性与 Agent 交互收敛（08-15）

1. `model.Complete` 是所有模型调用的唯一入口：请求先经过 8 个并发槽位和 32 个等待位，满载时返回 `model_runtime_busy`/HTTP 429；成功、失败、回退、超时、异常格式和最后成功/失败时间只通过安全快照暴露。
2. 同一渠道+模型连续 3 次可重试失败后短暂熔断 20 秒，主备链仍按候选顺序尝试健康引用；健康恢复后自动清除状态，不把上游响应正文或 Token 写入错误和观测。
3. 模型目录启动后立即刷新，之后按周期刷新；渠道和启用路由引用在配置边界校验，Agent 场景的 Harness 引用在模型中心就绪时校验，避免请求路径才发现陈旧配置。
4. Telegram 私聊、群聊命令和群聊 @ 提及都走 `internal/agent` 的同一会话与 Model Runtime；群聊仍由入口策略控制且默认关闭，`/new` 会取消活动请求并清空当前会话。
5. 8099 的 Agent Harness 高级字段、模型渠道运行参数折叠展示并附说明；总览增加 Model Runtime 并发、排队、回退、协议异常和过载状态，模型异常协议只返回安全的非执行重试提示。

### R81 全局 Agent 场景与模型中心边界（08-15）

1. `internal/model` 是渠道、自动模型目录、模型路由和 Harness 的唯一所有者；`internal/agent` 只保存固定三类全局场景：`ban-judgement`、`private-chat`、`group-chat`，场景通过 `harnessRef` 关联模型中心。
2. 群组 ID、用户 ID、群类型和控制台选中群只属于 `RuntimeContext`，请求结束即失效，不写入场景或 Harness；同一个全局场景可服务所有群组。
3. Agent 配置版本、模型中心版本和业务群组版本彼此独立，避免模型渠道变更导致 Agent 入口策略产生错误的乐观锁冲突。
4. 旧 `agent-profiles.json` 的模型引用和 Harness 首次启动时迁移到模型中心，旧 `/agent/services` 只保留读取兼容，写入/测试统一返回 410；迁移过程保持 Token 独立落盘并不进入注册表、页面或审计。
5. 8099 的“模型配置”负责渠道、发现目录、路由和 Harness；“Agent”页面只负责三类场景的启停、受控模式和 Harness 关联，复杂字段默认折叠并注明安全边界。

### R65 控制台契约收敛与首条协同文案兜底（08-13）

1. Control API 将 `noBan`/`noBanGroups` 作为机器人数据所有者的只读策略元数据；8099 总览、群组表和群控摘要统一读取这份契约，不再保留硬编码或 `data.json` 旁路。
2. 8099 运行日志入口改为“运行日志/最近审核消息”，避免把最近消息量误标为待人工审核数；BOT PROCESS 卡片同时展示删除待处理和删除失败，网络/删除异常可直接定位。
3. 规则文档、词表入口和所有 Markdown 行内代码使用主题变量，暗色模式下保持表头、单元格和代码块的可读对比度。
4. 首条经济/招募式协同文案不再走本地明确放行：原消息先进入持久化删除队列，再交 AI；AI 判定为正常也保持删除并提醒，帮助问句“怎么解封”不命中该兜底。
5. 新增首条协同文案白盒测试、Control API 不封禁群契约测试和 8099 controls-summary 黑盒测试；发布前执行全量 Go 测试、架构无环检查、BFF 测试和真实页面回归。
