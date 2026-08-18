#!/bin/bash
# 清理已漏判消息（R41b：R34 已修未来消息自动删，本脚本清理历史残留）
# 用法（在 61 服务器上）:
#   ./cleanup_message.sh <chat_id> <message_id> [message_id...]
#   ./cleanup_message.sh <消息链接>          # 自动解析 t.me/c/…/msg 或 t.me/群名/msg
# chat_id = 群 ID（负值），message_id = 消息 ID（群里右键→复制消息链接可见）
# 也可直接转发残留消息给机器人私聊——机器人有「转发即删」功能会自动删原消息。
set -u

BOT_SERVICE="${BOT_SERVICE:-tg-bot.service}"
TOKEN="${BOT_TOKEN:-$(systemctl show "$BOT_SERVICE" -p Environment 2>/dev/null | grep -o 'BOT_TOKEN=[^ ]*' | cut -d= -f2-)}"
if [ -z "$TOKEN" ]; then
  echo "❌ 找不到 BOT_TOKEN（检查 systemd 环境变量或 BOT_TOKEN 环境变量）" >&2
  exit 1
fi

# 解析参数：支持 链接 或 chat_id+message_id 列表
parse_args() {
  local spec="$1"
  # t.me/c/<positive_chatid>/<msgid> 或 t.me/<name>/<msgid>
  if [[ "$spec" =~ t\.me/c/([0-9]+)/([0-9]+) ]]; then
    echo "-$((10#${BASH_REMATCH[1]})) ${BASH_REMATCH[2]}"
  elif [[ "$spec" =~ t\.me/([^/]+)/([0-9]+) ]]; then
    echo "$1" # 需先解析群名 → chat_id（见 resolve_group）
  else
    echo "$1"
  fi
}

if [ $# -lt 1 ]; then
  echo "用法: $0 <chat_id> <message_id>... 或 $0 <消息链接>" >&2
  exit 1
fi

if [ $# -eq 1 ] && [[ "$1" =~ t\.me/ ]]; then
  # 单链接：解析 chat_id + message_id
  if [[ "$1" =~ t\.me/c/([0-9]+)/([0-9]+) ]]; then
    CHAT="-$((10#${BASH_REMATCH[1]}))"
    MIDS=("${BASH_REMATCH[2]}")
  else
    # t.me/群名/msgid：先 getChat 解析群名 → chat_id
    NAME=$(echo "$1" | sed -E 's|t\.me/([^/]+)/.*|\1|')
    MID=$(echo "$1" | sed -E 's|.*/([0-9]+)/?$|\1|')
    RESP=$(curl -s "https://api.telegram.org/bot${TOKEN}/getChat?chat_id=@${NAME}")
    CHAT=$(echo "$RESP" | python3 -c "import json,sys; d=json.load(sys.stdin); print(d['result']['id'] if d.get('ok') else '')" 2>/dev/null)
    if [ -z "$CHAT" ]; then echo "❌ 无法解析群 @${NAME}（机器人不在该群？）" >&2; exit 1; fi
    MIDS=("$MID")
  fi
elif [ $# -ge 2 ]; then
  CHAT=$1; shift
  MIDS=("$@")
else
  echo "用法: $0 <chat_id> <message_id>... 或 $0 <消息链接>" >&2
  exit 1
fi

for MID in "${MIDS[@]}"; do
  code=$(curl -s -o /tmp/del_resp.json -w "%{http_code}" \
    "https://api.telegram.org/bot${TOKEN}/deleteMessage" \
    -H "Content-Type: application/json" \
    -d "{\"chat_id\": ${CHAT}, \"message_id\": ${MID}}")
  if [ "$code" = "200" ] && grep -q '"ok":true' /tmp/del_resp.json; then
    echo "✅ 已删除 chat=${CHAT} msg=${MID}"
  else
    echo "❌ 删除失败 chat=${CHAT} msg=${MID} (HTTP ${code}): $(cat /tmp/del_resp.json)" >&2
  fi
done
