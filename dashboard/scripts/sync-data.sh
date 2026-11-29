#!/bin/bash
# 从 61 拉取 bot 运行数据快照到 ./data（dev 模式用）
set -e
cd "$(dirname "$0")/.."
HOST="${1:-61}"
for f in config.json wordlists.json group_state.json data.json probe_state.json spam_model.json appeal_state.json msglog.jsonl; do
  ssh "$HOST" "cat /opt/tg-unban-bot/$f 2>/dev/null" > "data/$f" 2>/dev/null || true
  echo "  $f: $(wc -c < data/$f) bytes"
done
echo "快照已同步（host=$HOST）"
