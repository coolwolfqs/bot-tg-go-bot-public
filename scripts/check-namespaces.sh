#!/usr/bin/env bash
# ── 两条线的命名空间守卫 ───────────────────────────────────────────────
# 同一份脚本跑在两条线上，身份由控制台版本号自己声明：
#   C<数字> = 正式服务群管控制台        L<数字> = laya 决策引擎控制台
# 已经发生过的污染事故：控制台两边都到过 C16/C17（不同界面同号）；机器人 R143/R144/R145
# 也是同号不同物（laya 的 R143 是 message semantics，正式线的 R143 是 beijing 词表核验）。
# 本脚本把这些「靠人记得」的约定变成机器判。
#
# 可选环境变量：
#   NS_PRODUCTION_REF  正式线 ref（默认 origin/master）
#   NS_LAYA_REF        laya 线 ref（默认 origin/feature/laya-decision-parallel）
#   NS_BASE_REF        增量比对的基准 ref（默认 HEAD^，拿不到就跳过增量项）
#   NS_STRICT_RATCHET=1 把「laya 新增 R 序列发布说明」从告警升级为失败
set -uo pipefail
cd "$(dirname "$0")/.."

fail=0
good() { printf '  \033[32m✓\033[0m %s\n' "$*"; }
bad()  { printf '  \033[31m✗\033[0m %s\n' "$*" >&2; fail=1; }
warn() { printf '  \033[33m!\033[0m %s\n' "$*"; echo "::warning::$*"; }
first_line() { if [ -f "$1" ]; then head -1 "$1" | tr -d '[:space:]'; fi; }

CONSOLE_VERSION="$(first_line dashboard/VERSION)"
BOT_VERSION="$(first_line VERSION)"
BRANCH="${GITHUB_REF_NAME:-$(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo unknown)}"

echo "== 命名空间守卫（分支 ${BRANCH}）=="
echo "   控制台版本 ${CONSOLE_VERSION:-<缺失>} / 机器人版本 ${BOT_VERSION:-<缺失>}"

LINE=unknown
case "$CONSOLE_VERSION" in
  L[0-9]*) LINE=laya;       echo "   判定：laya 决策引擎控制台（L 序列）" ;;
  C[0-9]*) LINE=production; echo "   判定：正式服务群管控制台（C 序列）" ;;
  *) bad "dashboard/VERSION='${CONSOLE_VERSION}' 不属于任何命名空间，必须是 C<数字> 或 L<数字>" ;;
esac

# ── 1. 本分支自身版本号 ────────────────────────────────────────────────
if [ "$LINE" = production ]; then
  if [[ "$BOT_VERSION" =~ ^R[0-9]+$ ]]; then
    good "机器人版本 ${BOT_VERSION} 在正式线 R 序列内"
  else
    bad "正式线根 VERSION='${BOT_VERSION}' 必须是 R<数字>（裸数字、L/LR 前缀都是跨线串线）"
  fi
  if [ -f dashboard/scripts/deploy-61.sh ]; then
    good "正式线发布脚本 deploy-61.sh 在位"
    if grep -q 'if \[\[ "\$CONSOLE_VERSION" == L\* \]\]; then' dashboard/scripts/deploy-61.sh; then
      good "deploy-61.sh 保留拒绝 L 序列的闸门"
    else
      bad "deploy-61.sh 丢失了拒绝 L 序列的闸门（正式服务不得发布 laya 控制台版本）"
    fi
  else
    bad "正式线缺少 dashboard/scripts/deploy-61.sh"
  fi
  [ -f dashboard/scripts/deploy-laya-console.sh ] && bad "正式线混入了 laya 专用发布脚本 dashboard/scripts/deploy-laya-console.sh" || good "未混入 laya 专用发布脚本"
  if ls RELEASE_NOTES_LR*.md >/dev/null 2>&1; then
    bad "正式线出现了 LR 序列发布说明（laya 命名空间）：$(ls RELEASE_NOTES_LR*.md | head -3 | tr '\n' ' ')"
  else
    good "正式线无 LR 序列发布说明（laya 命名空间未泄入）"
  fi
  for f in LAYA_DEVELOPMENT.md LAYA_ARCHITECTURE.md LAYA_EVALUATION_PROTOCOL.md; do
    [ -e "$f" ] && bad "正式线出现了 laya 专属文档 $f（两条线不得 merge）"
  done
  notes_clean=1
  for f in RELEASE_NOTES_R*.md; do
    [ -f "$f" ] || continue
    if head -1 "$f" | grep -qi '^# *laya '; then
      bad "$f 的标题写着 Laya，却躺在正式线的 R 序列里（同号不同物）"
      notes_clean=0
    fi
  done
  [ "$notes_clean" = 1 ] && good "发布说明标题无 Laya / 正式线串线"
elif [ "$LINE" = laya ]; then
  if [[ "$BOT_VERSION" =~ ^LR[0-9]+$ ]]; then
    good "机器人版本 ${BOT_VERSION} 在 laya 的 LR 序列内"
  elif [[ "$BOT_VERSION" =~ ^C[0-9]+$ ]]; then
    bad "laya 根 VERSION='${BOT_VERSION}' 用了控制台 C 序列，命名空间串线"
  elif [[ "$BOT_VERSION" =~ ^[0-9]+$ ]]; then
    bad "laya 根 VERSION='${BOT_VERSION}' 是裸数字，会被拼成 R<数字> 与正式线重号；laya 必须用 LR<数字>"
  else
    bad "laya 根 VERSION='${BOT_VERSION}' 必须是 LR<数字>"
  fi
  if [ -f dashboard/scripts/deploy-laya-console.sh ]; then
    good "laya 发布脚本 deploy-laya-console.sh 在位"
    grep -q 'assert_laya_isolation' dashboard/scripts/deploy-laya-console.sh \
      && good "保留生产足迹闸门 assert_laya_isolation" \
      || bad "deploy-laya-console.sh 丢失 assert_laya_isolation（可能重新指向生产足迹）"
    if grep -q 'systemctl restart tg-bot-go\.service' dashboard/scripts/deploy-laya-console.sh; then
      bad "laya 发布脚本仍会重启生产机器人单元 tg-bot-go.service"
    else
      good "laya 发布脚本不碰生产机器人单元"
    fi
    bash -n dashboard/scripts/deploy-laya-console.sh && good "laya 发布脚本语法通过"
  else
    bad "laya 线缺少 dashboard/scripts/deploy-laya-console.sh（不得退回 deploy-61.sh 直接发生产机）"
  fi
  [ -f dashboard/scripts/deploy-61.sh ] && bad "laya 线仍保留 deploy-61.sh，应改名 deploy-laya-console.sh" || good "无遗留 deploy-61.sh"
  # 发布说明命名空间：laya 一律用 LR，否则每个 R 号都会与正式线同号不同物（R143/144/145 已经撞过）。
  stray_r="$(ls RELEASE_NOTES_R*.md 2>/dev/null | head -3)"
  if [ -n "$stray_r" ]; then
    bad "laya 线存在 R 序列发布说明（$(echo "$stray_r" | tr '\n' ' ')…）；laya 必须用 RELEASE_NOTES_LR<数字>.md"
  else
    lr_count="$(ls RELEASE_NOTES_LR*.md 2>/dev/null | wc -l | tr -d ' ')"
    good "laya 发布说明全部在 LR 序列（${lr_count} 份）"
  fi
fi

# ── 2. 两条线禁止 merge（只允许单向 cherry-pick）─────────────────────────
PRODUCTION_REF="${NS_PRODUCTION_REF:-origin/master}"
LAYA_REF="${NS_LAYA_REF:-origin/feature/laya-decision-parallel}"
if [ "$LINE" != unknown ]; then
  if [ "$LINE" = laya ]; then OTHER_REF="$PRODUCTION_REF"; else OTHER_REF="$LAYA_REF"; fi
  if git rev-parse --verify -q "$OTHER_REF" >/dev/null; then
    if git merge-base --is-ancestor "$OTHER_REF" HEAD 2>/dev/null; then
      bad "$OTHER_REF 被合并进本分支：两条线只允许单向 cherry-pick 移植，禁止 merge"
    else
      good "本分支未合并 ${OTHER_REF}（分叉保持）"
    fi
  else
    echo "   · 对侧 ref ${OTHER_REF} 不可见，跳过 merge 检查"
  fi
fi

# ── 3. 增量项：不许再造新的 R 号占用 ────────────────────────────────────
BASE="${NS_BASE_REF:-}"
if [ -z "$BASE" ] && git rev-parse --verify -q HEAD^ >/dev/null; then BASE=HEAD^; fi
if [ -n "$BASE" ] && git rev-parse --verify -q "$BASE" >/dev/null; then
  added="$(git diff --name-only --diff-filter=A "$BASE" HEAD 2>/dev/null | grep -E '^RELEASE_NOTES_R[0-9]+\.md$' || true)"
  if [ -n "$added" ]; then
    flat="$(echo "$added" | tr '\n' ' ')"
    if [ "$LINE" = laya ]; then
      msg="laya 新增 R 序列发布说明 ${flat}会占用正式线未来号段，laya 请改用 LR<数字>"
      if [ "${NS_STRICT_RATCHET:-0}" = 1 ]; then bad "$msg"; else warn "$msg（设 NS_STRICT_RATCHET=1 可升级为失败）"; fi
    else
      for f in $added; do
        [ -f "$f" ] && head -1 "$f" | grep -qi '^# *laya ' && bad "正式线新增的 $f 标题写着 Laya"
      done
    fi
  else
    good "无新增 R 序列发布说明"
  fi
else
  echo "   · 无增量基准（NS_BASE_REF/HEAD^ 不可用），跳过增量项"
fi

# ── 4. 已改用 LR 命名空间，这里只在对侧退回时提示 ────────────────────
if [ "$LINE" = production ] && git rev-parse --verify -q "$LAYA_REF" >/dev/null; then
  if git ls-tree --name-only "$LAYA_REF" | grep -qE '^RELEASE_NOTES_R[0-9]+\.md$'; then
    warn "$LAYA_REF 上又出现了 R 序列发布说明；正式线每发一版都会与它们同号不同物"
  fi
fi

echo
if [ "$fail" = 0 ]; then echo "命名空间守卫通过"; else echo "命名空间守卫失败" >&2; fi
exit "$fail"
