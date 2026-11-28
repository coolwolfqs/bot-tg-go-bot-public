# TG-Go-bot（公开脱敏快照版）

<img width="1672" height="941" alt="TG-Go-bot Console Preview" src="https://github.com/user-attachments/assets/97c75a89-a900-4511-bfe7-9183cd0ce505" />

Telegram 群组治理机器人、本机 Control API 与 Vue 3 管理控制台（当前快照版本：`R179`）。

> 本仓库为公开脱敏快照仓库（与私有研发库历史独立）。所有生产凭据、内网主机地址、真实群组 ID、真实群组/用户链接及运行时聊天数据均已排除或替换为合成样例。

## 项目组成

- **Go 机器人执行面**（`cmd/bot`、`internal/`）：消息审核、规则判定、入群验证与突袭防护、投票、处罚、申诉解封、白名单、跨群风险记忆和 Agent 对话。
- **本机 Control API**（`internal/controlapi`）：默认仅监听本机回环地址，提供模块能力契约、策略配置、运行状态、审核评估摘要（`/control/v1/moderation/eval-summary`）、模型中心和 Agent 接口。
- **Vue 3 管理控制台**（`dashboard/`）：通过认证 BFF（默认端口 `8099`）统一管理群组、规则、词表、申诉、模型渠道与运行观测。

## 核心特性

- **分层审核管线**：文本归一化、规则/词表、行为特征、相似度、文本与视觉多模态 AI 审核及人工复核协同工作，支持降级保护与反例回归护栏。
- **入群防护与突袭护盾**：支持按群短窗突袭防护（burst-raid shield）以及入群验证超时自助解封引导、申诉遥测分流。
- **可观测与评估闭环**：记录结构化审核事件（含 `messageId`、上下文快照、`message_allow`、视觉触发与延迟遥测），配套 `/control/v1/moderation/eval-summary` 与离线评估/回放脚本（`scripts/phase1-eval.py`、`scripts/phase2-replay.py`、`scripts/phase3-feedback.py`）。
- **有界并发与可靠执行**：有界 worker、持久化副作用队列、重试机制与健康探针，避免 Telegram API 波动阻塞收包。
- **严格凭据与认证边界**：模型渠道、Agent 场景与服务端密钥全部由服务端配置注入，密钥不进入前端或 Git；管理控制台默认强制认证。

## 快速开始

环境要求：Go 1.22+、Node.js 20+、npm。

### 1. 启动机器人执行面

```bash
git clone https://github.com/coolwolfqs/bot-tg-go-bot-public.git
cd bot-tg-go-bot-public
cp .env.example .env
# 编辑 .env，填入 BOT_TOKEN 和其他本地配置
set -a
. ./.env
set +a
go run ./cmd/bot
```

### 2. 构建并启动管理控制台（8099）

```bash
cd dashboard
npm ci
npm run build
BOT_DATA_DIR=../data DASHBOARD_ALLOW_INSECURE_LOCAL=1 node server/index.js
```

> 生产环境必须设置 `DASHBOARD_AUTH_TOKEN` 与 `CONTROL_API_TOKEN`，并通过 systemd `EnvironmentFile`、容器 Secret 或其他受控密钥系统注入凭据。切勿将 `.env`、运行时 JSON、日志、聊天数据或模型密钥提交到 Git。

## 配置边界

- 常用环境变量模板见 [.env.example](.env.example)。
- 默认数据目录为 `/var/lib/tg-go-bot`，可通过 `CONFIG_PATH`、`DATA_PATH`、`WORDLISTS_PATH`、`GROUP_STATE_PATH` 等环境变量覆盖。
- AI 网关通过 `API_BASE` 和 `API_KEY` 配置，默认不绑定任何具体内网地址。
- Control API 默认只监听本机回环地址；如需通过控制台访问，请使用认证 BFF 或受控反向代理，切勿直接将 Control API 暴露到公网。

## 文档索引

- [ARCHITECTURE.md](ARCHITECTURE.md)：系统架构、模块边界与发布流程
- [MODERATION_RULES.md](MODERATION_RULES.md)：审核分层规则与处置策略
- [CONTROL_API.md](CONTROL_API.md)：本机 Control API 契约说明
- [MECE_TAXONOMY.md](MECE_TAXONOMY.md)：违规分类体系
- [OPEN_SOURCE_OPERATIONS.md](OPEN_SOURCE_OPERATIONS.md)：开源交付与群管控制台运维规范

## 开发与测试

```bash
go test ./...
go test -race ./...
cd dashboard
npm ci
npm test
npm run build
```

## 第三方代码与许可证

本项目自有代码采用 MIT License（见 [LICENSE](LICENSE)）。项目内的 Telegram Bot API 本地 fork 保留了上游许可证；前端及其他依赖的来源、许可证与锁定版本见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)、`go.mod`、`go.sum` 和 `dashboard/package-lock.json`。

## 安全问题

请先阅读 [SECURITY.md](SECURITY.md)。请勿在 Issue、PR 或日志中提交 Bot Token、API Key、Telegram 聊天数据、真实群组标识或生产配置。
