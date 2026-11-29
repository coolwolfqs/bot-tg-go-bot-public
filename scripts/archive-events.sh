#!/usr/bin/env bash
# events.jsonl 按日压缩冷归档脚本（Sprint 1）：
#   - 每日归档当前 events.jsonl 快照至 <dir>/archives/events-YYYY-MM-DD.jsonl.gz（权限 0600）
#   - 自动清理超过 RETENTION_DAYS（默认 30 天）的旧归档
# 用法: bash archive-events.sh /path/to/events.jsonl [retention_days]
set -euo pipefail

EVENTS_FILE="${1:-/opt/tg-unban-bot/events.jsonl}"
RETENTION_DAYS="${2:-30}"

if [ ! -f "$EVENTS_FILE" ]; then
  echo "events file not found: $EVENTS_FILE" >&2
  exit 0
fi

ARCHIVE_DIR="$(dirname "$EVENTS_FILE")/archives"
mkdir -p "$ARCHIVE_DIR"
chmod 700 "$ARCHIVE_DIR"

TODAY="$(date +%Y-%m-%d)"
OUT="${ARCHIVE_DIR}/events-${TODAY}.jsonl.gz"

gzip -c "$EVENTS_FILE" > "${OUT}.tmp"
chmod 600 "${OUT}.tmp"
mv -f "${OUT}.tmp" "$OUT"

find "$ARCHIVE_DIR" -maxdepth 1 -name 'events-*.jsonl.gz' -type f -mtime +"$RETENTION_DAYS" -delete
echo "archived: $OUT ($(du -h "$OUT" | awk '{print $1}'))"
