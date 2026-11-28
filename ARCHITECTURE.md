# 系统架构（当前有效版）

> **适用环境**：生产 `198.51.100.61` ｜ 机器人 **R134**（`a0c257d`） ｜ 控制台 **C8**
> **最后更新**：2026-10-29 ｜ 源码权威：群晖 Git `master`（发布制品由干净提交构建，二进制可核验 SHA/revision）

---

## 1. 运行拓扑

```
                 ┌─────────────────────── 198.51.100.61 (CT111, 4C/4G) ───────────────────────┐
Telegram ─长轮询─▶│ tg-bot-go (R134)                                                        │
 (api.telegram.org)│   ├ 判定链：registry → moderation → risk/scoring → punish              │
                  │   ├ 副作用：action_outbox / delete_outbox（持久化队列，失败重试 + DLQ） │
                  │   ├ 控制面：/control/v1（仅 127.0.0.1:18081）                            │
                  │   └ 状态/事件：/opt/tg-unban-bot/{*.json,*.jsonl}                        │
管理员浏览器 ─HTTPS─▶│ tg-bot-admin (C8) node :8099                                             │
                  │   ├ Vue 3 SPA（浅色/深色）+ Express BFF（鉴权、TLS、静态托管、文档）      │
                  │   └ 上游：Control API / 数据目录直读 / journalctl                        │
                  └──────────────────────────────────────────────────────────────────────────┘
```

| 组件 | 形态 | 端口/路径 |
|---|---|---|
| 机器人 | Go 单进程（systemd `tg-bot-go`） | `:18081` 仅本机 |
| 控制台 | Node/Express + SPA（systemd `tg-bot-admin`） | `:8099` 原生 TLS（HTTP→308） |
| 数据目录 | `/opt/tg-unban-bot` | 状态、事件、台账、二进制备份 |
| 发布目录 | `/opt/tg-bot-admin` | `dist server docs VERSION` + `previous-*` 回滚 |

## 2. 代码分层（依赖自上而下）

| 层 | 目录 | 职责 |
|---|---|---|
| 入口/装配 | `cmd/bot` | 启动、长轮询、worker 池、优雅关闭（断点/台账 flush） |
| 路由 | `internal/registry` | Stage 优先级分发，首个返回 `true` 短路 |
| 平台 | `internal/platform` | 平台命令、入群/退群生命周期、命令自动删除（R130） |
| 审核 | `internal/moderation` | 判定链：规则/评分/投票/裁决/警告升级/画像 |
| 处罚 | `internal/punish` | 处罚执行所有者：限制/封禁/冷却/跨群同步/台账 |
| 申诉 | `internal/appeal` | 申诉会话、解除执行、对账、遥测 |
| 管理 | `internal/admin` | 管理员命令、验证码、统计、对账 |
| 白名单 | `internal/whitelist` | 管理员同步与手工豁免（全局旁路） |
| 控制面 | `internal/controlapi` | `/control/v1`（health/runtime/metrics/capabilities/config/change-sets/reconciliation） |
| 遥测 | `internal/telemetry` | `events.jsonl` 写入（decision/action/appeal/model/scoring） |
| 副作用队列 | `internal/tgapi` | action/delete/send 持久化 outbox、限流、熔断 |
| 公共 | `internal/common` | 配置/设置/策略解析/状态持久化/数据护栏 |
| 风险模型 | `internal/risk` | 统一 0–100 评分与分档（Warn 40 / Review 50 / Restrict 85） |
| 模型路由 | `internal/model` | 多渠道/模型选择与降级 |
| 入群审核 | `internal/admission` | 跨群待审状态（验证码门禁） |

> 架构约束由 `scripts/check_architecture.sh` 强制（tgapi 仅依赖 telemetry/safego；whitelist/common/risk 无内部依赖），纳入发布门禁。

## 3. 控制面（Control API）

- 仅监听回环地址，61 使用 `127.0.0.1:18081`，63 使用 `127.0.0.1:18082`，Bearer Token 鉴权；
- 主要端点：`health`、`runtime`（RSS/heap/GC/goroutine）、`metrics`、`capabilities`（模块/规则/评分）、`config`、`change-sets`（带 TTL 与乐观锁的受控变更）、`reconciliation`（申诉对账，只读/定向修复需显式确认）；
- 控制台不直接写数据文件，所有写操作经 Control API 的 ChangeSet/审计通道。

## 4. 控制台（8099）

- **前端**：Vue 3 + Element Plus，浅色默认 + 深色；菜单 11 项（运行概览、运行日志、Agent 场景、群组管理、审核词表、全局白名单、申诉与解封、模型配置、设置中心、接入向导、规则文档）；
- **BFF**：Express，Token 鉴权、原生 TLS、`/api/*` 代理 Control API 与数据目录读取、静态托管 + SPA fallback；
- **文档页**：`/api/doc/:name` 服务本文档与审核规则/词库/运维发布规范，随发布自动同步；
- **版本**：控制台 `C<n>`、机器人 `R<n>` 独立；BFF 实时解析机器人版本（TTL 60s），发机器人无需重启控制台。61 正式和 63 预发统一使用群晖 `master` 的 R / C 序列，先在 63 验收，再同步 61。

## 5. 数据与保留

| 文件 | 用途 | 保留/治理 |
|---|---|---|
| `events.jsonl` | 决策/动作/申诉/AI/评分遥测 | 追加写，保留上限 **128MB（约 30 天）**；控制台**流式聚合**（不整体载入） |
| `automatic_bans.json` | 跨群扇出封禁台账 | 30 天裁剪 + 去抖 2 秒落盘（R132） |
| `captcha_state.json` | 待验证用户状态 | 通过即清；超时 8 分钟（R133） |
| `probe_state.json` | 试探计数（72h）+ firstSeen | firstSeen 上限 10 万（R132） |
| `action_outbox` / `delete_outbox` | 副作用持久化队列 | 完成即终结，失败进 DLQ |
| `wordlists.json` / `settings.json` / `config.json` | 词表/设置/群配置 | 版本化 + 审计 |

## 6. 发布与质量体系

| 环节 | 机制 |
|---|---|
| 门禁 `scripts/gate.sh` | 6 步：构建+vet → 架构约束 → `-count=1` → `-count=2` 抖动哨兵 → `-race` → 黑盒 kw50 |
| 机器人发布 | `tools/deploy-bot-61.sh`：干净树 → 冻结 revision 隔离构建 → 自述校验 → 备份+原子替换 → 复验（失败自动回滚）→ 版本 drop-in |
| 控制台发布 | `dashboard/scripts/deploy-61.sh`：`npm run check` → 文档/版本校验 → 隔离目录 `npm ci` + 预检 → 原子切换 + 回滚目录 |
| 数据护栏 | 测试二进制写生产数据路径 fail-closed；`tools/remote-go.sh` 隔离 11 个数据路径 |
| 回滚 | 二进制备份 `tg-bot.pre-RXXX-*`；控制台 `previous-*` 目录 |

## 7. 运行基线（2026-10-29 实测）

| 指标 | 值 |
|---|---|
| 托管群 | 12 个（含 1 个 NoBan 群） |
| 事件量 | 约 12k 行/天（events.jsonl） |
| 内存 | RSS 约 200–330MB（R132 治理后；此前曾 772MB/峰值 1.18GB） |
| 主机 | load ≈ 0.9，可用内存 ≈ 3.6GB，磁盘 41% |
| 队列 | action_outbox/delete_outbox 常态 < 100 行，DLQ 0 |

---

> 规则与阈值清单见《审核规则》；处理路径与关键阈值可在控制台「规则文档 → 处理路径」查看（由 Control API 实时返回）。
