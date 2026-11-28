#!/bin/bash
# ============================================================
#  verify-release.sh —— 已废弃（superseded），不再执行任何检查
# ============================================================
# 【先存问题，非本轮回归】本脚本是 R97 时代的端到端验收脚本，环境假设已全部失效：
#   * 用**明文 HTTP** 打 8099 → 被 TLS 嗅探层 308 重定向（task-6 F15），
#     登录与全部路由断言连带失败；
#   * 硬编码 R96 二进制备份（连具体 sha256 一起）与 /opt/tg-go-bot-source/releases/*-r97
#     发布快照 —— 这些资产早已轮换，回滚资产应由**部署脚本在部署时**创建与校验；
#   * 期待旧 dist 制品与"单版本" release-manifest 语义 —— 现在机器人（R*）与控制台（C*）
#     独立版本演进。
# 实测 27 PASS / 15 FAIL，失败全部来自上述环境假设。R116 决定：**显式废弃**而不是留一个
# 恒 FAIL 的脚本（决策理由见 docs/CHANGES-BOT.md「R116 工具链先存问题」段）。
#
# 等价替代（只读、非破坏性）：
#   bash scripts/gate.sh                仓库侧门禁：build/vet/架构约束/全量测试/race/kw50
#   bash scripts/check_architecture.sh  分层与依赖守卫（已纳入 gate.sh）
#   tools/deploy-bot-61.sh              机器人部署 + 部署后健康门禁（含 "ok":true 与控制面校验）
#   tools/verify-*.sh                   verifier 的各轮独立验证脚本
#   dashboard/scripts/deploy-61.sh      控制台侧部署与验收
set -u

cat <<'EOF'
⚠️  scripts/verify-release.sh 已废弃（R97 时代脚本，环境假设失效：明文 HTTP 8099 被 308、
   R96/R97 备份与旧 dist 资产已不存在）。本脚本不执行任何检查，退出码固定 0。
   请改用：
     bash scripts/gate.sh                # 仓库侧门禁（含架构约束）
     bash scripts/check_architecture.sh  # 分层/依赖守卫
     tools/deploy-bot-61.sh              # 机器人部署 + 部署后健康门禁
     tools/verify-*.sh                   # verifier 的各轮独立验证
     dashboard/scripts/deploy-61.sh      # 控制台部署与验收
   决策记录：docs/CHANGES-BOT.md（R116 工具链先存问题）
EOF

exit 0
