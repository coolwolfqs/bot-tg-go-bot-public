#!/bin/bash
# ============================================================
#  R114 门禁（采纳 docs/CHANGES-BOT.md §7.1 的建议口径）
# ============================================================
# 为什么不是 `go test ./... -count=10`：该命令在生产 revision 84ce578 上就不绿——
#   telemetry 全局计数器/队列快照、admin bot-gate 10s 定时器、moderation AI 任务
#   过期围栏、blackbox 投票用例的跨迭代全局状态污染（见 CHANGES-BOT §7.1 基线对照）。
# 把不可达的命令当门禁会掩盖真实回归，因此门禁改为六步：
#   1) go build + go vet
#   2) scripts/check_architecture.sh（分层/依赖守卫；R116 起纳入，避免像 2026-10 那样
#      坏了三周无人发现）
#   3) go test ./... -count=1（全量单次，全绿）
#   4) go test ./... -count=2（**抖动哨兵**；R118 起纳入）
#   5) 并发相关包 go test -race -count=1
#   6) 曾偶发假失败的 internal/blackbox TestBBKeywordBan 重复 50 次
#
# 为什么哨兵用 -count=2 而不是 -count=10：R117 修掉的整类问题（跨用例/跨迭代状态污染）
# 在 **第二轮** 就必然复现（第一轮的残留状态已存在），检出率与 -count=10 等价，而耗时约为
# 1/5（本地实测：-count=2 约 2×单轮，-count=10 约 10×单轮）。-count=10 只对"概率型"抖动
# 额外有边际收益，不适合放进每次门禁；需要时用 `go test ./... -count=10` 手工复核。
#
# 用法：
#   有 Go 的机器:      ./scripts/gate.sh
#   61（本机无 Go）:   ./tools/remote-go.sh boteng 'bash scripts/gate.sh'
# 退出码：0 = 全部通过；1 = 任一步失败。
set -uo pipefail
cd "$(dirname "$0")/.."

RACE_PKGS=(
	./internal/moderation/... ./internal/controlapi/... ./internal/admin/...
	./internal/agent/... ./internal/punish/... ./internal/appeal/... ./internal/platform/...
	./internal/whitelist/... ./internal/tgapi/... ./cmd/bot/...
)

FAILED=0
step() { printf '\n=== %s ===\n' "$1"; }
run() { # $1: 描述；其余: 命令
	local desc="$1"
	shift
	if "$@"; then
		printf '  [PASS] %s\n' "$desc"
	else
		printf '  [FAIL] %s\n' "$desc"
		FAILED=1
	fi
}

step "1/6 构建与静态检查"
run "go build ./..." go build ./...
run "go vet ./..." go vet ./...

step "2/6 架构约束（分层/依赖守卫）"
run "bash scripts/check_architecture.sh" bash scripts/check_architecture.sh

step "3/6 全量测试 -count=1"
run "go test ./... -count=1" go test ./... -count=1

step "4/6 全量测试 -count=2（抖动哨兵）"
run "go test ./... -count=2（抖动哨兵）" go test ./... -count=2

step "5/6 并发相关包 -race"
run "go test -race -count=1（并发包）" go test -race -count=1 "${RACE_PKGS[@]}"

step "6/6 blackbox 关键词封禁用例重复 50 次"
run "go test ./internal/blackbox/ -run TestBBKeywordBan -count=50" \
	go test ./internal/blackbox/ -run TestBBKeywordBan -count=50

if [ "$FAILED" = "0" ]; then
	printf '\nGATE PASS\n'
else
	printf '\nGATE FAIL\n' >&2
fi
exit "$FAILED"
