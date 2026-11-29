#!/bin/sh
set -eu
ROOT=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
PORT=${PORT:-18109}
CONTROL_PORT=${CONTROL_PORT:-18110}
DATA=$(mktemp -d)
PID=; CONTROL_PID=
trap 'kill "$PID" "$CONTROL_PID" 2>/dev/null || true' EXIT INT TERM
NODE_BIN=${NODE_BIN:-node}
if ! command -v "$NODE_BIN" >/dev/null 2>&1 && [ -n "${NODE_PATH:-}" ] && [ -x "$NODE_PATH/node" ]; then
  NODE_BIN="$NODE_PATH/node"
fi
CONTROL_PORT="$CONTROL_PORT" "$NODE_BIN" "$ROOT/dashboard/test/control-mock.js" >/dev/null 2>&1 &
CONTROL_PID=$!
for _ in $(seq 1 20); do
  if curl -fsS "http://127.0.0.1:$CONTROL_PORT/control/v1/health" >/dev/null 2>&1; then break; fi
  sleep .1
done
PORT="$PORT" BOT_DATA_DIR="$DATA" BOT_CONTROL_URL="http://127.0.0.1:$CONTROL_PORT/control/v1" DASHBOARD_ALLOW_INSECURE_LOCAL=1 "$NODE_BIN" "$ROOT/dashboard/server/index.js" >/dev/null 2>&1 &
PID=$!
for _ in $(seq 1 20); do
  if curl -fsS "http://127.0.0.1:$PORT/api/health" >/dev/null 2>&1; then break; fi
  sleep .1
done
BASE="http://127.0.0.1:$PORT/api"
test "$(curl -fsS "$BASE/health")" = '{"ok":true}'
curl -fsS "$BASE/setup/status" | grep -q '"ready":false'
curl -fsS "$BASE/modules" | grep -q '内容审核'
curl -fsS "$BASE/agent/capabilities" | grep -q 'controlled-config-agent'
curl -fsS "http://127.0.0.1:$PORT/api/models" | grep -q '"models"'
AGENT_PLAN=$(curl -fsS -X POST "$BASE/agent/chat" -H 'content-type: application/json' -d '{"chatId":-1001,"message":"关闭本群 AI 审核"}')
printf '%s' "$AGENT_PLAN" | grep -q 'group_policy_patch'
curl -fsS "$BASE/group/-1001/controls" | grep -q '"captcha"'
curl -fsS "$BASE/group/-1001/messages" | grep -q '"welcome"'
curl -fsS -X PUT -H 'content-type: application/json' -d '{"groups":{"-1001":true}}' "$BASE/group-state" | grep -q '"ok":true'
echo 'dashboard black-box smoke: PASS'
