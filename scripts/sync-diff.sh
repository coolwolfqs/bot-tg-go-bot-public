#!/usr/bin/env bash
# 查看正式线（origin/master）自上次同步基线（.sync-baseline）以来新增的待同步共性提交。
# 用法:
#   bash scripts/sync-diff.sh            # 查看待同步清单
#   bash scripts/sync-diff.sh --mark     # 将 .sync-baseline 更新到当前 origin/master HEAD
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPO_ROOT"

SOURCE_REF="${SYNC_SOURCE_REF:-origin/master}"
BASELINE_FILE=".sync-baseline"

if [ "${1:-}" = "--mark" ]; then
  git fetch origin master --quiet 2>/dev/null || true
  HEAD_SHA="$(git rev-parse "$SOURCE_REF")"
  printf '%s\n' "$HEAD_SHA" > "$BASELINE_FILE"
  echo "已更新 ${BASELINE_FILE} -> ${HEAD_SHA} ($(git log -1 --format='%h %s' "$HEAD_SHA"))"
  exit 0
fi

if [ ! -s "$BASELINE_FILE" ]; then
  echo "未找到 ${BASELINE_FILE}；请先在 laya 分支执行: bash scripts/sync-diff.sh --mark" >&2
  exit 1
fi

BASE_SHA="$(tr -d '[:space:]' < "$BASELINE_FILE")"
git fetch origin master --quiet 2>/dev/null || true
TARGET_SHA="$(git rev-parse "$SOURCE_REF")"

echo "== 双线共性同步检查 (${BASE_SHA:0:7}..${TARGET_SHA:0:7}) =="
if [ "$BASE_SHA" = "$TARGET_SHA" ]; then
  echo "✓ 已与 ${SOURCE_REF} 完全对齐，无新增待同步提交。"
  exit 0
fi

echo
echo "【新增提交（已排除仅改动正式线专属文件的提交）】"
count=0
while IFS= read -r sha; do
  [ -z "$sha" ] && continue
  # 过滤纯正式线个性文件（VERSION、RELEASE_NOTES_R*、dashboard/VERSION、deploy-61.sh、extensions.js）
  shared_files="$(git diff-tree --no-commit-id --name-only -r "$sha" | grep -Ev '^(VERSION|RELEASE_NOTES_R[0-9]+\.md|dashboard/VERSION|dashboard/scripts/deploy-61\.sh|dashboard/src/extensions\.js|dashboard/server/extensions\.js)$' || true)"
  if [ -n "$shared_files" ]; then
    count=$((count + 1))
    subject="$(git log -1 --format='%h %ad %s' --date=short "$sha")"
    echo "  - $subject"
    echo "$shared_files" | sed 's/^/      /'
  fi
done < <(git rev-list --reverse "${BASE_SHA}..${TARGET_SHA}")

if [ "$count" -eq 0 ]; then
  echo "  (无共性文件改动，仅含正式线专属文件；可执行 bash scripts/sync-diff.sh --mark 推进基线)"
else
  echo
  echo "共 ${count} 个含共性改动的提交待评估/移植。完成移植并验证后执行:"
  echo "  bash scripts/sync-diff.sh --mark"
fi
