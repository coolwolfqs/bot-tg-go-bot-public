# tg-go-bot 后台管理面板（Vue3）

基于 Vue3 + Vite + Element Plus 的机器人后台管理页面。梳理了 bot 现有管理模块、记录消息处理判定链与规则、并提供配置编辑能力。

## 功能页面

| 页面 | 说明 |
|---|---|
| 总览 | 托管群/词表统计、关键词分类与置信度分布图、各群审核开关 |
| 管理模块 | 12 个管理模块清单（代码位置/入口/命令/持久化） |
| 处理路径 | 32 层消息判定链 + Mermaid 流程图 + 关键阈值表 |
| 规则库 | 关键词模式（分类/置信档筛选）、短敏感词、试探词、简介评分词 |
| 词表管理 | wordlists.json 四节 CRUD，保存后机器人 30s 热加载 |
| 配置中心 | Control API（托管群/owner）、环境变量、群审核开关 |
| 状态数据 | probe_state / spam_model / appeal_state / msglog |
| 运行日志 | journalctl tail（需 BOT_HOST） |
| 规则文档 | MODERATION_RULES / MECE_TAXONOMY / ARCHITECTURE 在线渲染 |

## 技术栈

- 前端：Vue 3.4 + Vite 5 + Element Plus + ECharts + Mermaid + marked
- 后端：Node Express（静态托管 + 认证 BFF + SSH 日志代理）

## 目录

```
dashboard/
├── src/            # Vue3 前端
│   ├── views/      # 9 个页面
│   ├── data/       # 模块清单 / 判定链 / 阈值 / 环境变量（静态梳理数据）
│   └── components/ # TagEditor 等
├── server/index.js # Express API（读/写 bot 配置 JSON + tail 日志）
├── data/           # 运行时数据快照（仅本地开发，默认不提交）
```

## 开发

```bash
npm install
npm run dev          # vite 开发服务器 :5188（/api 代理到 :8099）
node server/index.js # API 服务器 :8099（读 ./data 快照）
```

## 生产部署（61 上直连 bot 数据目录）

```bash
npm run build
BOT_DATA_DIR=/var/lib/tg-go-bot BOT_HOST=<ssh-host> PORT=8099 node server/index.js
```

生产模式要点：
- `BOT_DATA_DIR`：用于兼容快照、草稿、审计和只读数据；群组、策略、开关、词表等权威写入统一经机器人 Control API
- `BOT_HOST`：可选的 SSH 主机别名，日志页通过 ssh 执行 journalctl
- 群组、策略和审核开关通过 Control API/ChangeSet 发布；不再直接修改 config.json / group_state.json。词表仍由机器人热加载。

## 安全提示

开发环境如需无登录运行，必须显式设置 `DASHBOARD_ALLOW_INSECURE_LOCAL=1`。生产环境必须配置 `DASHBOARD_AUTH_TOKEN`，服务会在缺少令牌时拒绝启动；令牌只放在 systemd EnvironmentFile、容器 secret 或反向代理环境中，不要提交到 Git。机器人 `BOT_TOKEN` 不允许通过面板修改，面板也不要直接暴露公网。

```ini
Environment=DASHBOARD_AUTH_TOKEN=替换为高强度随机令牌
Environment=CONTROL_API_TOKEN=与 tg-bot-go 的 CONTROL_API_TOKEN 相同
```

## 数据快照同步

```bash
bash scripts/sync-data.sh   # 从 61 拉取最新 config/wordlists/state 到 ./data
```
