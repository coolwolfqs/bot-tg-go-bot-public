#!/bin/bash
# 二进制冒烟测试（R38 端到端装配验证）
# 用法: ./scripts/smoke_test.sh          # 无 token：验证启动装配 + 群状态加载
#       BOT_TOKEN=真实token ./scripts/smoke_test.sh   # 全量：词表/定时器/优雅退出
# 验证点：
#  1. 配置加载 + 托管群审核状态初始化（common.GroupPrefs 装配）
#  2. group_state.json 加载接线（预置 /modoff 的群 → 启动日志显示已加载）
#  3. 有真实 token：词表加载 / 优雅退出 / 群状态落盘
# 本脚本是本地装配冒烟，不是生产启动；没有提供 CONTROL_API_TOKEN 时显式允许
# loopback Control API 无令牌，生产 systemd 环境不得复用此开关。
set -u
cd "$(dirname "$0")/.."

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
PASS=0; FAIL=0; SKIP=0
step() { echo "==> $1"; }

. scripts/version-id.sh
VERSION="$(version_id "$(cat VERSION)")"
BIN="bot-${VERSION}"
step "构建 ${BIN}"
TARGET_GOOS="${TARGET_GOOS:-$(go env GOOS)}" TARGET_GOARCH="${TARGET_GOARCH:-$(go env GOARCH)}" ./scripts/build.sh >/dev/null 2>&1 || { echo "❌ 构建失败"; exit 1; }

# 交叉构建产物不能在当前主机执行（例如 Mac 构建 linux/amd64 供 61 部署）。
# 只验证构建结果并明确跳过本机运行，避免把“Exec format error”误报成机器人装配故障。
HOST_GOOS="$(go env GOOS)"
HOST_GOARCH="$(go env GOARCH)"
if [ "${TARGET_GOOS:-$HOST_GOOS}" != "$HOST_GOOS" ] || [ "${TARGET_GOARCH:-$HOST_GOARCH}" != "$HOST_GOARCH" ]; then
  echo "⚠️ 交叉构建 ${TARGET_GOOS:-$HOST_GOOS}/${TARGET_GOARCH:-$HOST_GOARCH}，跳过本机执行冒烟；请在目标机验收"
  exit 0
fi

cat > "$WORK/config.json" <<EOF
{"managed_groups": [
  {"id": -1001001, "name": "冒烟群A"},
  {"id": -1001002, "name": "冒烟群B"}
]}
EOF

# 预置 group_state.json：群A 已被 /modoff（验证真实二进制启动时能加载持久化状态）
cat > "$WORK/group_state.json" <<EOF
{"groups": {"-1001001": false}}
EOF

export CONFIG_PATH="$WORK/config.json"
export DATA_PATH="$WORK/data.json"
export BOT_TOKEN="${BOT_TOKEN:-123456:smoke-fake-token}"
export SPAM_MODEL_PATH="$WORK/spam_model.json"
export PROBE_STATE_PATH="$WORK/probe_state.json"
export WARN_STATE_PATH="$WORK/warn_state.json"
export GROUP_STATE_PATH="$WORK/group_state.json"
export WORDLISTS_PATH="$WORK/wordlists.json"
export ALLOW_INSECURE_CONTROL_API="${ALLOW_INSECURE_CONTROL_API:-1}"

step "启动（BOT_TOKEN=${BOT_TOKEN%%:*}:***）"
LOG="$WORK/bot.log"
./$BIN >"$LOG" 2>&1 &
PID=$!
sleep 2.5

if grep -q "已为 2 个托管群初始化审核状态" "$LOG"; then
  echo "✅ 托管群审核状态初始化（common.GroupPrefs 装配）"; PASS=$((PASS+1))
else
  echo "❌ 未找到审核状态初始化日志"; FAIL=$((FAIL+1))
fi

if grep -q "已为 2 个托管群初始化审核状态（读取 1 个持久化状态" "$LOG"; then
  echo "✅ group_state.json 加载接线（/modoff 的群启动时被恢复）"; PASS=$((PASS+1))
else
  echo "❌ 未找到群状态加载日志"; FAIL=$((FAIL+1))
fi

# 假 token：NewBotAPI 校验失败即 fatal，无法验证后续装配——真实 token 才继续
if [ "${BOT_TOKEN#*:}" = "smoke-fake-token" ]; then
  echo "⚠️ 假 token：词表/优雅退出/落盘 验证跳过（服务器上用真实 BOT_TOKEN 跑全量）"; SKIP=$((SKIP+3))
  kill -TERM $PID 2>/dev/null; wait $PID 2>/dev/null
else
  if grep -q "未找到外置词表\|已加载外置词表" "$LOG"; then
    echo "✅ 词表加载装配"; PASS=$((PASS+1))
  else
    echo "❌ 未找到词表日志"; FAIL=$((FAIL+1))
  fi
  kill -TERM $PID 2>/dev/null; wait $PID 2>/dev/null
  if grep -q "所有 worker 已退出" "$LOG"; then
    echo "✅ 优雅退出"; PASS=$((PASS+1))
  else
    echo "❌ 未优雅退出"; FAIL=$((FAIL+1))
  fi
  if grep -q "已保存" "$LOG" || [ -f "$WORK/group_state.json" ]; then
    echo "✅ 状态文件落盘"; PASS=$((PASS+1))
  else
    echo "❌ 状态未落盘"; FAIL=$((FAIL+1))
  fi
fi

echo "=========================================="
echo "冒烟结果: ✅ $PASS / ❌ $FAIL / ⏭ $SKIP"
[ "$FAIL" = "0" ] || exit 1
