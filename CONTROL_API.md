# Bot Control API v1

`tg-bot-go` 是模块、规则、配置和运行状态的权威来源。8099 是认证后的产品适配器，不直接拥有机器人领域规则。

## 本地接口

默认只监听 `127.0.0.1:18081`：

- `GET /control/v1/health`
- `GET /control/v1/metrics`
- `GET /control/v1/runtime`
- `GET /control/v1/capabilities`
- `GET /control/v1/config`
- `GET /control/v1/resources`
- `GET /control/v1/system/profile`
- `GET /control/v1/groups/{chatId}/profile`
- `GET /control/v1/models`
- `POST /control/v1/models/channels`
- `PATCH /control/v1/models/channels/{id}`
- `DELETE /control/v1/models/channels/{id}`
- `PUT /control/v1/models/channels/{id}/secret`
- `POST /control/v1/models/channels/{id}/discover`
- `POST /control/v1/models/channels/{id}/test`
- `GET /control/v1/models` reads the versioned model registry; `PATCH /control/v1/models/routes/{id}` updates only built-in `moderation`/`moderation-observer` routes with `expectedVersion`. Moderation has no semantic fallback; observer must use the identical moderation primary with an empty fallback list.
- `POST /control/v1/models/harnesses`
- `PATCH /control/v1/models/harnesses/{id}`
- `DELETE /control/v1/models/harnesses/{id}`
- `GET /control/v1/agent/services`
- 旧 Agent 服务写入/测试接口返回 `410 Gone`，迁移到模型渠道接口
- `GET /control/v1/agent/policy`
- `PATCH /control/v1/agent/policy`
- `GET /control/v1/agent/profiles`
- `POST /control/v1/agent/profiles`
- `PATCH /control/v1/agent/profiles/{id}`
- `DELETE /control/v1/agent/profiles/{id}`
- `GET /control/v1/agent/scenarios`
- `PATCH /control/v1/agent/scenarios/{id}`
- `DELETE /control/v1/agent/scenarios/{id}`（固定三类场景，当前返回不可删除）
- `POST /control/v1/agent/complete`
- `GET /control/v1/agent/capabilities`
- `GET /control/v1/reconciliation/appeals/{userId}`（只读对账）
- `POST /control/v1/reconciliation/appeals/{userId}`（精确群组、显式确认的定向修复）
- `POST /control/v1/agent/chat`
- `GET /control/v1/agent/plans/{id}`
- `POST /control/v1/agent/plans/{id}/approve`
- `POST /control/v1/agent/plans/{id}/reject`
- `GET /control/v1/agent/history`
- `POST /control/v1/agent/recommend`
- `POST /control/v1/change-sets`
- `GET /control/v1/change-sets/{id}`
- `POST /control/v1/change-sets/{id}/publish`
- `POST /control/v1/change-sets/{id}/reject`

可以使用 `CONTROL_API_ADDR` 修改端口，但服务会拒绝绑定非 loopback 地址。生产环境必须设置 `CONTROL_API_TOKEN`，8099 使用相同值；仅本地测试可显式设置 `ALLOW_INSECURE_CONTROL_API=1`。

`runtime` 返回 Linux 主机 CPU、内存、非 loopback 网络吞吐、机器人 RSS/Heap/Goroutine/GC、
AI 队列和 Telegram/AI 连通性，并携带采样时间与数据源。`model` 返回统一 Model Runtime 的固定并发槽位、
有限排队、请求成功/失败/回退、过载拒绝、超时、异常协议和渠道+模型短熔断计数；同时标记配置的主渠道/主模型及其当前结果，区分主模型成功、备用模型接管和全部失败；模型连接测试对推理模型使用至少 800 token 的探针预算，避免把 reasoning-only 截断误报为渠道故障。不含 URL、Token、提示词或上游正文。`engine` 同时返回消息/回调 worker 数、
投票 action/send 队列深度与容量，以及持久化删除队列的 `deletePending`、`deleteInFlight`、
`deleteSuccess`、`deleteFailures`，以及处罚动作队列的 pending/in-flight/success/failures、release/enforcement 分类和最老待处理年龄，以及 5 分钟审核窗口。
`operations.telegram` 按 Bot API method 汇总 attempts/success/failures、P50/P95/max、timeout/EOF/429/5xx；
`operations.actions`、`operations.adminCache`、`operations.learning` 和 `operations.recent` 提供副作用、
管理员缓存、自学习门禁和结构化运行事件。8099 `/api/performance` 只做认证转发，页面直接使用该快照，
不在控制台另建采集器。

`health` 返回分层组件状态：`control-api`、Telegram 探活、long polling、模型中心、发送/处罚/删除队列和
管理员缓存分别报告 `ready`、`degraded`、`failed` 或 `stopped`；`blocking` 只表示是否影响整体 readiness，
不会把所有故障压成一个“在线”徽标。

R116 起 `data.build` 额外返回**运行中二进制的构建自述**，与 `tg-bot --version` 同源（同一取值函数）：

```json
"build": { "version": "R116", "revision": "<40 位 sha>", "sha256": "<可执行文件 sha256>",
           "goVersion": "go1.23.4", "modified": false, "module": "tg-go-bot" }
```

- `version` / `revision` 供控制台直接展示运行版本（无需执行二进制、无需 `BOT_BIN` 路径约定）；
- `sha256` 是**运行中可执行文件**的摘要，可与 `tg-bot --version` / release manifest 对照；
- `modified` 为 `vcs.modified`（缺省 false）；`sha256`/`module` 在无法取得时**省略该子字段**；
- 该对象为 additive：机器人未注入时整个 `build` 字段**不出现**，既有字段与 `ok` 语义不变；
- 不包含任何密钥或环境变量。

`metrics` 是业务指标查询投影，基于机器人持久化的 `events.jsonl`（`EVENTS_PATH` 可覆盖）和运行时计数，
返回审核决策量、处罚动作成功率与 P50/P95、申诉成功率、模型回退率和群风险排序。人工误判复核事件尚未
接入时，`review.falsePositiveRate` 保持缺省并返回覆盖说明，禁止用运行日志伪造该比例。

R122 起 `events.jsonl` 新增 `type="appeal"` 事件，覆盖申诉生命周期（与 `action`/`decision` 同格式）：
`outcome="received"`（进入申诉流程，对应 `/start`）、`"granted"`（成功解封/解禁）、
`"rejected"`（被拒：群关闭自动处理、封禁冷却、每日尝试上限、队列满、执行失败）、
`"limit_reached"`（达累计上限被拒）。字段 `chatId`/`userId`/`action`/`outcome`/`detail`，
`detail` 只含非隐私原因码（如 `start`/`ok`/`ban_cooldown`/`max_success_count`）。
`metrics.review.appealAttempts` 只统计**终态**（`granted`/`rejected`/`limit_reached`），
`appealSuccesses` 统计 `granted`；`received` 是流程进入事件，不计入尝试数（否则会被 `/start` 次数放大）。
误伤率（假阳性）可直接按同一时间窗从 `events.jsonl` 计算：`granted` ÷（同窗内被处置用户数）。

`capabilities` 与 `system/profile` 额外返回 `scoring`（当前为 `Policy v1`）、`scoringRules`（稳定
`ruleId`、默认分数和说明）以及每个规则阶段的 `scoreBand` / `execution`。评分策略是只读运行契约：自动规则只能输出带稳定 `ruleId` 的 Signal，
由机器人共享执行器映射为 `allow / warn / review / restrict`；8099 和任何第三方不得复制阈值、在前端决定封禁或直接调用 Telegram 处罚接口。

`system/profile` 还返回 `whitelist`。每个条目包含 `userId`、显示身份、`manual` 和
`adminGroups` 来源。管理员成功全量扫描后自动加入或移除其管理员来源；手工来源不会被扫描覆盖。
8099 的 `/api/whitelist` 读写均转换为 system ChangeSet，机器人在 `registry.Dispatch` 的最前面统一
旁路白名单用户的消息、命令、回调、申诉和成员操作。

`resources` 返回统一资源目录：每个资源声明唯一 `id`、数据所有者、逻辑存储、独立版本、可写能力、
事务入口和一致性语义。它是控制台判断版本冲突与生效方式的权威来源；控制台不得根据文件名或页面模块
自行推断资源所有权。

群 profile 额外返回 `moderationEnabled` 和只读策略元数据 `noBan`；system profile 返回 `groupStates` 与
同源的 `noBanGroups`。群审核开关与欢迎、
验证码、过滤器一样属于机器人数据所有者，8099 的 `/api/group-state` 只是兼容 BFF，读写均转换为
system ChangeSet，不再直接改写 `group_state.json`。

8099 的 `/api/groups/controls-summary` 会根据 system profile 的托管群列表读取各群 profile，返回
验证码状态、`noBanGroups` 和同一 `resourceVersion`；控制台不得从 `data.json` 推导群级控制状态。

`internal/model` 是所有模型服务的唯一运行时权威。`GET /control/v1/models` 返回不含 Token 的
渠道元数据、服务端自动发现目录和路由；`PUT .../secret` 只接收新 Token，不回显旧值。发现、测试和
实际调用都在机器人进程内完成，原始上游响应不会写入日志、审计或 API 错误。

`POST /control/v1/agent/complete` 是 Agent 调用入口：按全局 `scenarioId` 读取 Agent 场景的
`harnessRef`，再由模型中心解析 Harness → Route → Channel/Model。`runtimeContext` 只承载本次
群组/用户变量，不写回配置。统一 Runtime 归一化字符串/parts/output wrapper/reasoning-only 等响应，
并执行超时与备用模型回退；只返回 `scenarioId`、`serviceId`、`model`、`content` 与 `fallback`。
模型满载返回可重试的 HTTP 429；8099、Telegram 私聊、群聊
和内容审核不再各自拼接 Base URL、Token 或模型协议。

`POST /control/v1/reconciliation/appeals/{userId}` 是申诉后的定向对账入口：默认先用 GET 做只读核对，返回指定用户在托管群中的机器人权限、成员状态、申诉历史、自动封禁台账和待执行动作；POST 只有在指定精确 `chatId` 且 `confirm: true` 时才允许执行 `unban`/`unmute`。执行后必须重新读取 Telegram 成员状态收敛，成功后才清理目标群动作/台账；该接口不调用跨群自动解封，不会因为一次申诉释放其他群。8099 仅做认证 BFF 转发。

`POST /control/v1/agent/chat` 是控制台、Telegram 私聊和群聊共用的受控编排入口：先读取机器人拥有的群
profile、策略、词表和运行快照，再生成只允许落到 typed ChangeSet 的 `AgentPlan`。`approve` 只接受计划 ID，
高风险计划必须显式 `confirm: true`；计划、发布状态和审计日志由机器人 Control API 持久化。8099 的
`/api/agent/*` 仅做认证、参数转发和错误映射，不再保留第二套 prompt 解析、计划 Map 或文件写入逻辑。

更新分发器使用显式 `Stage`（exemption、membership、command、guard、observe、content、callback、fallback）
和 `EventKinds`，模块不得依赖包加载顺序决定安全闸门；旧 `Priority` 仅作为迁移期同阶段排序的兼容字段。

`GET /control/v1/models` 的 `data.harnesses` 是全局 Harness 公开投影，只包含路由、运行参数和脱敏后的行为约束，
不包含 Token。Agent 的 `/scenarios` 只返回三类场景、受控模式和 `harnessRef`，不返回模型地址、凭据或群组绑定。

## 扩展模块

新增机器人模块必须同时提供：

1. 唯一 `id` 和独立版本。
2. 范围、风险、数据所有者及生效策略。
3. 可配置字段 Schema、默认值和校验规则。
4. 模块健康状态和必要指标。
5. 处理器注册、白盒测试及黑盒场景。

模块在 `internal/controlapi/contract.go` 注册后，8099 的接入向导和规则文档页会自动展示，不需要再维护一份前端模块清单。

新增自动审核规则不是新增一个前端模块：它必须声明稳定 `ruleId`、分数、正反例、误伤风险和所属阶段，并复用共享评分执行器。白名单、管理员、入群 pending、人工裁决、申诉核验和网络降级属于安全/权威边界，不得注册为普通评分规则。

## ChangeSet

所有群级写入都使用 `expectedVersion` 乐观锁，并经过创建、预览、确认和发布。策略绑定属于高风险变更，必须在发布时提交 `confirm: true`。机器人内部的数据所有者负责验证和原子落盘；8099 不直接解释 `settings.json` 和 `data.json`。

```json
{
  "scope": "group",
  "targetId": -1001000000000,
  "expectedVersion": 12,
  "patch": {
    "protection": {
      "captcha": { "enabled": true }
    }
  },
  "note": "开启入群验证码"
}
```

白名单变更示例：

```json
{
  "scope": "system",
  "targetId": 0,
  "expectedVersion": 12,
  "patch": {
    "whitelist": {
      "add": [{ "userId": 123456789, "name": "值班管理员", "username": "operator" }],
      "remove": [987654321]
    }
  },
  "note": "加入值班管理员白名单"
}
```

`remove` 只移除手工来源；如果目标用户仍是托管群管理员，自动管理员来源继续生效。

ChangeSet 持久化状态包括 `pending`、`publishing`、`published`、`failed`、`rejected` 和
`recovery_required`。发布前先持久化 `publishing`；进程在业务写入中断后重启时，计划会进入
`recovery_required`，不会被静默重放，必须先核对各资源版本。

## 产品适配

第三方控制台只需实现 Control API 客户端，不应读取机器人数据文件。8099 对浏览器提供同构 `/api/v1` BFF，并继续保留旧页面兼容接口；旧接口内部同样转换为 ChangeSet。

## 自学习安全门禁

- 实时 AI 输出不是训练真相；只有管理员或达到票数的人工最终裁决进入学习事件。
- 每两小时 AI 按分类规范分析最近 500 条人工裁决，形成候选规则。
- 候选必须满足重复垃圾证据至少 2 条、人工正常冲突为 0。
- AI 不直接发布词库；候选状态为 `pending_changeset`，仍经 System ChangeSet 审核、确认和原子发布。
