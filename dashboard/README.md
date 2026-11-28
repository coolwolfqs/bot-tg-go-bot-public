# tg-go-bot 后台管理面板（Vue3）

基于 Vue 3 + Vite + Element Plus 的机器人控制台。浏览器只负责交互与展示，Node 服务只负责认证、静态资源和 Control API 适配；机器人仍是业务规则、版本冲突与 ChangeSet 历史的唯一权威。

## 功能页面

| 页面 | 说明 |
|---|---|
| 总览 | 托管群/词表统计、关键词分类与置信度分布图、各群审核开关 |
| 管理模块 | 12 个管理模块清单（代码位置/入口/命令/持久化） |
| 处理路径 | 32 层消息判定链 + Mermaid 流程图 + 关键阈值表 |
| 规则库 | 关键词模式（分类/置信档筛选）、短敏感词、试探词、简介评分词 |
| 词表管理 | wordlists.json 四节 CRUD，保存后机器人 30s 热加载 |
| 配置中心 | Control API（托管群/owner）、环境变量、群审核开关 |
| 状态数据 | probe_state / spam_model / appeal_state |
| 运行日志 | journalctl tail（需 BOT_HOST） |
| 规则文档 | MODERATION_RULES / MECE_TAXONOMY / ARCHITECTURE 在线渲染 |

## 技术栈

- 前端：Vue 3 + Pinia + Vue Router + Vite 5；Element Plus 组件与样式按需加载
- 后端：Node Express（服务端会话认证 + 同源写保护 + Control API BFF + 静态托管 + SSH 日志代理）

## 目录

```
dashboard/
├── src/            # Vue3 前端
│   ├── views/      # 9 个页面
│   ├── data/       # 模块清单 / 判定链 / 阈值 / 环境变量（静态梳理数据）
│   └── components/ # TagEditor 等
├── server/index.js # Express BFF（认证、Control API 适配、只读兼容数据、tail 日志）
├── data/           # 开发环境的只读兼容快照
└── scripts/        # 同步快照 / 部署脚本
```

## 开发

```bash
pnpm install
pnpm run dev         # vite 开发服务器 :5188（/api 代理到 :8099）
node server/index.js # API 服务器 :8099（读 ./data 快照）

# 发布前完整检查
pnpm run check
```

## 生产部署（61 上直连 bot 数据目录）

```bash
pnpm run build
BOT_DATA_DIR=/opt/tg-unban-bot BOT_HOST=61 PORT=8099 node server/index.js
# 或使用脚本一键部署（systemd 常驻）：
bash scripts/deploy-61.sh
```

生产模式要点：
- `BOT_DATA_DIR=/opt/tg-unban-bot`：仅用于兼容只读快照；群组、策略、开关、词表以及配置版本历史等权威写入统一经机器人 Control API
- `BOT_HOST=61`：日志页通过 ssh 执行 journalctl（58 部署时用；直接部署在 61 上则无需）
- 群组、策略和审核开关通过 Control API/ChangeSet 发布；不再直接修改 config.json / group_state.json。词表仍由机器人热加载。

## 安全提示

开发环境如需无登录运行，必须显式设置 `DASHBOARD_ALLOW_INSECURE_LOCAL=1`。生产环境必须配置 `DASHBOARD_AUTH_TOKEN`，服务会在缺少令牌时拒绝启动。登录成功后浏览器只持有随机、HttpOnly、SameSite=Strict 的会话标识，不持有管理令牌；会话默认空闲 30 分钟、绝对 12 小时过期。所有令牌只放在权限为 0600 的 systemd EnvironmentFile、容器 secret 或反向代理密钥存储中，不要写入 unit/drop-in 或提交到 Git。机器人 `BOT_TOKEN` 不允许通过面板修改，面板也不要直接暴露公网。

```ini
EnvironmentFile=/etc/tg-bot-admin.env
EnvironmentFile=/etc/tg-bot-control.env
```

## 数据快照同步

```bash
bash scripts/sync-data.sh   # 从 61 拉取最新 config/wordlists/state 到 ./data
```
