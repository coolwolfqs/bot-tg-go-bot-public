#!/bin/bash
# ============================================================
#  verify-all.sh —— 薄调度器（R117 改写；不再做任何环境假设）
# ============================================================
# 【先存问题，非本轮回归】原脚本是 R97 时代的 347 行"全面验收"：
#   * BASE=http://127.0.0.1:8099 走**明文 HTTP** → 被 TLS 嗅探层 308 重定向
#     （task-6 F15），登录与全部路由断言连带失败；
#   * 硬编码 R96 回滚二进制（连 sha256 一起）、R97 发布快照、旧 dist 制品与
#     "单版本" release-manifest 语义 —— 这些资产与语义都已轮换（现在机器人 R* /
#     控制台 C* 独立版本演进）。
# 因此不再"重写为又一个会过期的环境脚本"，而是改为**薄调度器**：
#   * 仓库侧门禁（含架构约束/全量测试/race/关键词隔离锁）→ scripts/gate.sh
#   * 生产只读验收                                    → tools/verify-*.sh（verifier 维护）
#                                                       与部署脚本自带门禁
#   * 控制台侧部署与验收                              → dashboard/scripts/deploy-61.sh
# 理由与取舍见 docs/CHANGES-BOT.md 的 R117 段。
set -u
cd "$(dirname "$0")/.."

if command -v go >/dev/null 2>&1; then
	echo "==> verify-all: 本地检测到 Go，转交仓库侧门禁 scripts/gate.sh"
	exec bash scripts/gate.sh
fi

# 无 Go：不能在这里假装验收通过（避免假绿灯），打印可执行路径并以 2 退出
# （与 scripts/check_architecture.sh 在缺少 Go 时的约定一致）。
cat <<'MSG'
⚠️  verify-all: 本地未找到 Go 工具链，无法执行仓库侧门禁。
    请改用以下任一方式（本脚本不代为执行）：

    有 Go 的机器：
        bash scripts/gate.sh
    61 上（本仓库约定的远程执行方式）：
        ./tools/remote-go.sh boteng 'bash scripts/gate.sh'
    生产只读验收（不依赖 Go，verifier 维护）：
        bash tools/verify-*.sh
    控制台侧部署与验收：
        bash dashboard/scripts/deploy-61.sh
MSG
exit 2
