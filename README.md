# tg-go-bot

Telegram 群组治理机器人、Control API 和 Vue 3 管理控制台。

项目包含三部分：

- Go 机器人执行面：消息审核、规则判定、投票、处罚、申诉、白名单和 Agent 对话。
- 本机 Control API：提供模块能力、配置、运行状态、模型中心和 Agent 契约。
- Vue 3 管理控制台：通过认证 BFF 管理群组、规则、模型和运行观测。

## 特性

- 分层审核管线：归一化、规则、行为、相似度、模型和人工复核协同工作。
- 有界并发、持久化副作用队列、重试和运行观测，避免 Telegram API 波动阻塞收包。
- 群组策略、白名单、申诉和处罚状态统一由机器人与 Control API 管理。
- 模型渠道、Agent 场景和服务端密钥通过服务端配置管理；密钥不进入前端或 Git。
- 管理控制台默认要求认证，开发时也可以显式启用本地不安全模式。

## 快速开始

要求：Go 1.22+、Node.js 20+、npm。

```bash
git clone https://github.com/coolwolfqs/tg-go-bot.git
cd tg-go-bot
cp .env.example .env
# 编辑 .env，填入 BOT_TOKEN 和其他本地配置
set -a
. ./.env
set +a
go run ./cmd/bot
```

构建并启动控制台：

```bash
cd dashboard
npm ci
npm run build
BOT_DATA_DIR=../data DASHBOARD_ALLOW_INSECURE_LOCAL=1 node server/index.js
```

生产环境必须设置 `DASHBOARD_AUTH_TOKEN`、`CONTROL_API_TOKEN`，并通过 systemd EnvironmentFile、容器 Secret 或其他受控密钥系统注入凭据。不要把 `.env`、运行时 JSON、日志、聊天数据或模型密钥提交到 Git。

## 配置边界

常用环境变量见 [.env.example](.env.example)。默认数据目录为 `/var/lib/tg-go-bot`，可通过 `CONFIG_PATH`、`DATA_PATH`、`WORDLISTS_PATH` 和相关环境变量覆盖。AI 网关通过 `API_BASE` 和 `API_KEY` 配置，默认不绑定任何具体内网地址。

Control API 默认只监听本机回环地址；如需通过控制台访问，应使用认证 BFF 或受控反向代理，不要直接将 Control API 暴露到公网。

## 开发与测试

```bash
go test ./...
go test -race ./...
cd dashboard
npm test
npm run build
```

## 第三方代码与许可证

本项目自有代码采用 MIT License。项目内的 Telegram Bot API 本地 fork 保留了上游许可证；前端和其他依赖的来源、许可证及锁定版本见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)、`go.mod`、`go.sum` 和 `dashboard/package-lock.json`。

## 安全问题

请先阅读 [SECURITY.md](SECURITY.md)。不要在 Issue 或日志中提交 Bot Token、API Key、Telegram 聊天数据或生产配置。
