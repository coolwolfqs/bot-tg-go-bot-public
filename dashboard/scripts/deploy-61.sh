#!/bin/bash
# 分阶段部署 8099：本地构建/检查 -> 远端隔离安装/预检 -> 原子目录切换 -> 服务回归。
# 用法: bash scripts/deploy-61.sh [host]
set -euo pipefail

HOST="${1:-61}"
DEST="/opt/tg-bot-admin"
DEPLOY_ROOT="/opt/tg-bot-admin-releases"
REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
DASHBOARD_COMMIT="$(git -C "$REPO_ROOT" rev-parse HEAD)"
RELEASE_ID="$(date -u +%Y%m%dT%H%M%SZ)-${DASHBOARD_COMMIT:0:12}"
STAGE="$DEPLOY_ROOT/$RELEASE_ID"
PREVIOUS="$DEPLOY_ROOT/previous-$RELEASE_ID"
DEPLOYED_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
DOC_FILES=(MODERATION_RULES.md MECE_TAXONOMY.md ARCHITECTURE.md OPEN_SOURCE_OPERATIONS.md)

cd "$(dirname "$0")/.."

# ── 控制台独立版本号（SPEC-PRODUCT-SEMANTICS-R114 §4）──
# dashboard/VERSION（`C<数字>`，控制台自有序列）是 dashboardVersion 与发布 stage 的
# VERSION 文件的唯一来源；缺失时回退仓库根 VERSION（`R<版本>`）并打印告警，兼容旧流程。
# 命名空间：`C` = 正式服务群管控制台（本分支）；`L` = laya 决策引擎控制台（另一条线）。
# 两线曾各自走到 C16/C17 而号不同物，laya 已于 2026-11-24 整体改为 L 前缀。
# 说明：脚本已 cd 到 dashboard/，因此相对路径就是 `VERSION`（控制台）与 `../VERSION`（仓库根）。
resolve_console_version() {
  CONSOLE_VERSION_SRC="VERSION"
  if [ -s "$CONSOLE_VERSION_SRC" ]; then return 0; fi
  CONSOLE_VERSION_SRC="../VERSION"
  if [ -s "$CONSOLE_VERSION_SRC" ]; then
    echo "[deploy] 警告: 未找到 dashboard/VERSION，回退仓库根 VERSION（$(cat "$CONSOLE_VERSION_SRC")）——控制台版本号将继承机器人序列" >&2
    return 0
  fi
  return 1
}
# 版本校验：`C` 开头必须是控制台序列 `C<数字>`（1-6 位）；非 C 开头走仓库根旧形式
# （`R113`/`R113-hotfix`/`v1.0.1`）；空值与占位值 unknown 一律拒绝。
# 用 bash 正则做整串匹配（grep 是逐行匹配，多行值会被首行误判为合法）。
version_is_valid() {
  case "$1" in ''|unknown) return 1 ;; esac
  if [[ "$1" == C* ]]; then
    [[ "$1" =~ ^C[0-9]{1,6}$ ]]
  else
    [[ "$1" =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$ ]]
  fi
}

echo "==> 本地发布检查"
# 冻结校验：工作区位于 iCloud Drive 同步目录，并发写会产生 "name 2.ext" 冲突副本，
# 而下面 `tar -C . … server` 会把整个 server/ 目录打走 → 冲突副本会被误发布。
if git -C "$REPO_ROOT" status --porcelain | grep -qE '^\?\? '; then
  echo "!! 工作树存在未跟踪文件（含可能的 iCloud 冲突副本），拒绝发布；请先 git add 纳入版本控制：" >&2
  git -C "$REPO_ROOT" status --porcelain | grep -E '^\?\? ' >&2
  exit 1
fi
# B-7：本机无 pnpm，统一走 npm scripts（check = test + build + check:bundle）。
npm run check
for doc in "${DOC_FILES[@]}"; do
  test -s "../$doc"
done
# B-3 + §4：控制台版本号来源与格式必须在上传前确定并拦住非法值。
if ! resolve_console_version; then
  echo "!! 未找到 dashboard/VERSION，且仓库根 VERSION 也不可用（旧流程回退失败）" >&2
  exit 1
fi
CONSOLE_VERSION="$(cat "$CONSOLE_VERSION_SRC")"
if ! version_is_valid "$CONSOLE_VERSION"; then
  echo "!! 控制台版本格式无效: '${CONSOLE_VERSION}'（期望 C<数字>；回退兼容 R<版本>）" >&2
  exit 1
fi
# 命名空间闸门：`L` 序列属于 laya 决策引擎控制台。从本分支发一个 L 版本会把
# 两套界面写回同一个号，因此在这里硬拦（与 laya 分支反向对称）。
if [[ "$CONSOLE_VERSION" == L* ]]; then
  echo "!! 控制台版本 '${CONSOLE_VERSION}' 属于 laya 决策引擎控制台的 L 序列；正式服务请用 C<数字>" >&2
  exit 1
fi
# 注意：变量后用 {} 包裹——紧跟全角字符时 bash 会把多字节字符并入变量名（set -u 下报 unbound）。
echo "==> 控制台版本: ${CONSOLE_VERSION}（来源: $([ "$CONSOLE_VERSION_SRC" = VERSION ] && echo dashboard/VERSION || echo 仓库根 VERSION 回退)）"

echo "==> 上传隔离发布目录 $STAGE"
ssh "$HOST" "install -d -m 0755 '$STAGE' '$STAGE/docs' /var/tmp/tg-bot-admin-deploy/npm-cache"
# AppleDouble 根因（verifier 复现 + lead 实测）：本机 bsdtar 把每个文件上的
# `com.apple.provenance` 等扩展属性写成归档里的 `LIBARCHIVE.xattr.*` PAX 记录，而 61 上的
# GNU tar 1.35 在**解包时**把这些记录实体化成 `._*` 文件（归档里本来没有 `._*` 成员，
# 所以 `--exclude '._*'` 对它无效）。`--no-xattrs --no-mac-metadata` 才是有效开关：
#   | 打包选项                          | 归档内 xattr 记录 | 远端解包 ._* |
#   | 无                                | 6                 | 3（❌）      |
#   | --no-xattrs                       | 0                 | 3（❌）      |
#   | --no-mac-metadata                 | 6                 | 0（✅）      |
#   | --no-xattrs --no-mac-metadata     | 0                 | 0（✅）      |
# 仍保留 `--exclude '._*'` 以防将来归档里真出现 `._*` 成员；上传后的硬断言继续兜底。
local_junk=$(find dist server scripts -name '._*' 2>/dev/null | wc -l | tr -d ' ')
[ "$local_junk" = 0 ] || echo "!! 本地已存在 $local_junk 个 ._* 文件（打包将排除）" >&2
# 归档内 `._*` 成员数（本地预计算，用于区分「归档成员」与「远端解包生成」两种成因）
archive_junk=$(tar -C . --no-xattrs --no-mac-metadata --exclude '._*' --exclude '*/._*' -cf - dist server scripts/release-metadata.mjs package.json package-lock.json | tar -tf - | grep -c '\._' || true)
tar -C . --no-xattrs --no-mac-metadata --exclude '._*' --exclude '*/._*' -cf - dist server scripts/release-metadata.mjs package.json package-lock.json | ssh "$HOST" "tar -xf - -C '$STAGE'"
# stage 根的 VERSION = 本次选定的控制台版本文件（dashboard/VERSION 或回退的仓库根 VERSION）
tar -C "$(dirname "$CONSOLE_VERSION_SRC")" --no-xattrs --no-mac-metadata --exclude '._*' --exclude '*/._*' -cf - "$(basename "$CONSOLE_VERSION_SRC")" | ssh "$HOST" "tar -xf - -C '$STAGE'"
tar -C .. --no-xattrs --no-mac-metadata --exclude '._*' --exclude '*/._*' -cf - "${DOC_FILES[@]}" | ssh "$HOST" "tar -xf - -C '$STAGE/docs'"
# 上传后硬断言：隔离目录里 0 个 `._*`，否则宁可不发（故障安全）。
staged_junk=$(ssh "$HOST" "find '$STAGE' -name '._*' | wc -l" | tr -d '[:space:]')
if [ "$staged_junk" != 0 ]; then
  echo "!! 发布包混入 AppleDouble 元数据：归档内成员 $archive_junk 个，stage 内解包后 $staged_junk 个；拒绝发布。" >&2
  echo "   （归档内为 0 而 stage 内 >0 ⇒ 是远端 tar 解包时把 PAX/xattr 记录物化生成；" >&2
  echo "     两者都 >0 ⇒ 是归档里真的带了 ._* 成员，检查 --exclude 是否生效）" >&2
  ssh "$HOST" "find '$STAGE' -name '._*' | head -20" >&2
  exit 1
fi
echo "==> 隔离目录校验通过（归档内 ._* 成员 $archive_junk 个，stage 内 0 个）"

# ── F15：8099 / 18099 探针的协议自适应 ──
# 生产 /etc/tg-bot-admin.env 含 TLS_CERT/TLS_KEY → 8099 与预检实例 18099 都是 HTTPS，
# 而两者都做「同端口协议嗅探」：明文 HTTP 请求只会拿到 308 Redirecting to HTTPS，
# 于是 `grep -F '"ok":true'` 永不匹配、预检 ready 恒为 0（故障安全但发布必然失败）。
# 未启用 TLS 的部署又只有 HTTP 可用。因此探针不写死协议：优先 HTTPS(-k，自签证书)，
# 不可达再回退 HTTP；两种都不可达（服务尚未监听）时不缓存结论，下次调用重新嗅探，
# 避免启动竞态把 TLS 部署锁死在 HTTP 上。
# 用法: probe <path> <curl 参数…>    例: probe /api/health -fsS --max-time 3
# 说明：下面用 `declare -f probe version_is_valid` 把这两份定义通过 stdin 注入两个远端
# bash 会话（heredoc 保持引号形式，禁止本地展开），避免在两段远端脚本里各写一份日后漂移。
probe() {
  local path="$1"; shift
  if [ -z "${probe_base:-}" ]; then
    if curl -ksS --max-time 3 -o /dev/null "https://127.0.0.1:${probe_port}/" 2>/dev/null; then
      probe_base="https://127.0.0.1:${probe_port}"
    elif curl -sS --max-time 3 -o /dev/null "http://127.0.0.1:${probe_port}/" 2>/dev/null; then
      probe_base="http://127.0.0.1:${probe_port}"
    else
      echo "[probe] HTTPS/HTTP 均不可达: 127.0.0.1:${probe_port}" >&2
      return 1
    fi
    echo "[probe] 协议自适应: ${probe_base%%://*}://127.0.0.1:${probe_port}" >&2
  fi
  if [ "${probe_base%%:*}" = https ]; then curl -k "$@" "${probe_base}${path}"; else curl "$@" "${probe_base}${path}"; fi
}

{
  declare -f probe version_is_valid
  cat <<'REMOTE_PREPARE'
set -euo pipefail
cd "$RELEASE_STAGE"
probe_port=18099
TMPDIR=/var/tmp/tg-bot-admin-deploy npm ci --cache /var/tmp/tg-bot-admin-deploy/npm-cache --omit=dev --no-audit --no-fund
node -e "require('compression'); require('express')"
for doc in MODERATION_RULES.md MECE_TAXONOMY.md ARCHITECTURE.md OPEN_SOURCE_OPERATIONS.md; do
  test -s "docs/$doc"
done
bot_bin="${BOT_BIN:-/opt/tg-unban-bot/tg-bot}"
# B-3：bot 版本元数据只能来自运行二进制自述（不写死、不猜）。首选 `--version`
# 自述块（DEPLOY-PLAN A4.2 的验收方式，5 s 超时兜底），失败退回 Go build info 的
# vcs.revision。绝不修改/替换二进制。
bot_version=""
bot_commit=""
if [ -x "$bot_bin" ]; then
  bot_self=$(timeout 5 "$bot_bin" --version 2>/dev/null || true)
  bot_version=$(printf '%s\n' "$bot_self" | sed -n 's/^version:[[:space:]]*//p' | head -1)
  bot_commit=$(printf '%s\n' "$bot_self" | sed -n 's/^revision:[[:space:]]*//p' | head -1)
  if [ -z "$bot_commit" ]; then
    bot_commit=$(strings "$bot_bin" 2>/dev/null | awk -F= '!found && $1 == "build\tvcs.revision" { print $2; found=1 }' || true)
  fi
fi
bot_version=${bot_version:-$bot_commit}
test -n "$bot_commit"
test -s VERSION
version_is_valid "$(cat VERSION)"
echo "bot 自述: version=$bot_version revision=$bot_commit; dashboard VERSION=$(cat VERSION)"
bot_sha=$(sha256sum "$bot_bin" | cut -d' ' -f1)
bot_pid=$(systemctl show tg-bot-go -p MainPID --value)
test "$bot_sha" = "$(sha256sum "/proc/$bot_pid/exe" | cut -d' ' -f1)"
node scripts/release-metadata.mjs --bot-sha256 "$bot_sha" --out release-manifest.json --dist dist \
  --commit "$DASHBOARD_COMMIT" --release-id "$RELEASE_ID" --deployed-at "$DEPLOYED_AT" \
  --bot-commit "$bot_commit" --bot-version "$bot_version" --version-file VERSION

set -a
. /etc/tg-bot-admin.env
. /etc/tg-bot-control.env
set +a
PORT=18099 NODE_ENV=production BOT_DATA_DIR=/opt/tg-unban-bot BOT_SERVICE=tg-bot-go BOT_CONTROL_URL=http://127.0.0.1:18081/control/v1 node server/index.js >/var/tmp/tg-bot-admin-preflight.log 2>&1 &
preflight_pid=$!
trap 'kill "$preflight_pid" 2>/dev/null || true' EXIT
ready=0
for attempt in $(seq 1 20); do
  if probe /api/health -fsS --max-time 3 | grep -F '"ok":true' >/dev/null; then ready=1; break; fi
  sleep 0.25
done
if [ "$ready" != 1 ]; then
  tail -80 /var/tmp/tg-bot-admin-preflight.log >&2
  exit 1
fi
asset=$(sed -n 's/.*src="\([^"]*\.js\)".*/\1/p' dist/index.html | head -1)
test -n "$asset"
probe "$asset" -fsS -H 'Accept-Encoding: gzip' -D - -o /dev/null | grep -i '^Content-Encoding: gzip' >/dev/null
probe "$asset" -fsSI | grep -i '^Cache-Control: public, max-age=31536000, immutable' >/dev/null
for doc in MODERATION_RULES MECE_TAXONOMY ARCHITECTURE OPEN_SOURCE_OPERATIONS; do
  probe "/api/doc/$doc" -fsS --max-time 5 -H "Authorization: Bearer $DASHBOARD_AUTH_TOKEN" | node -e 'const data=JSON.parse(require("fs").readFileSync(0,"utf8")); if(typeof data.text !== "string" || !data.text.trim()) process.exit(1)'
done
kill "$preflight_pid"
wait "$preflight_pid" 2>/dev/null || true
trap - EXIT
REMOTE_PREPARE
} | ssh "$HOST" "RELEASE_STAGE='$STAGE' RELEASE_ID='$RELEASE_ID' DEPLOYED_AT='$DEPLOYED_AT' DASHBOARD_COMMIT='$DASHBOARD_COMMIT' bash -s"

echo "==> 迁移 root-only Control API 凭据并切换发布"
{
  declare -f probe version_is_valid
  cat <<'REMOTE_ACTIVATE'
set -euo pipefail
probe_port=8099

strip_control_token() {
  target="$1"
  tmp="${target}.new"
  grep -v '^CONTROL_API_TOKEN=' "$target" >"$tmp" || true
  chown root:root "$tmp"
  chmod 0600 "$tmp"
  mv "$tmp" "$target"
}

umask 077
restart_bot=0
if ! grep -q '^CONTROL_API_TOKEN=.' /etc/tg-bot-control.env 2>/dev/null; then
  control_token=$(openssl rand -hex 32)
  printf 'CONTROL_API_TOKEN=%s\n' "$control_token" >/etc/tg-bot-control.env
  chown root:root /etc/tg-bot-control.env
  chmod 0600 /etc/tg-bot-control.env
  unset control_token
  strip_control_token /etc/tg-bot-admin.env
  strip_control_token /etc/tg-bot-go.env
  restart_bot=1
fi

install -d -m 0755 /etc/systemd/system/tg-bot-admin.service.d /etc/systemd/system/tg-bot-go.service.d
for unit in tg-bot-admin tg-bot-go; do
  dropin="/etc/systemd/system/${unit}.service.d/control-api.conf"
  if ! test -f "$dropin" || ! grep -qx 'EnvironmentFile=/etc/tg-bot-control.env' "$dropin"; then
    printf '[Service]\nEnvironmentFile=/etc/tg-bot-control.env\n' >"$dropin"
    chmod 0644 "$dropin"
    if [ "$unit" = tg-bot-go ]; then restart_bot=1; fi
  fi
done
# B-3：BOT_VERSION 必须是机器人二进制自述的版本（R<VER>），不是 commit。
bot_bin="${BOT_BIN:-/opt/tg-unban-bot/tg-bot}"
bot_version=""
bot_revision=""
if [ -x "$bot_bin" ]; then
  bot_self=$(timeout 5 "$bot_bin" --version 2>/dev/null || true)
  bot_version=$(printf '%s\n' "$bot_self" | sed -n 's/^version:[[:space:]]*//p' | head -1)
  bot_revision=$(printf '%s\n' "$bot_self" | sed -n 's/^revision:[[:space:]]*//p' | head -1)
  if [ -z "$bot_revision" ]; then
    bot_revision=$(strings "$bot_bin" 2>/dev/null | awk -F= '!found && $1 == "build\tvcs.revision" { print $2; found=1 }' || true)
  fi
fi
bot_version=${bot_version:-$bot_revision}
if [ -n "$bot_version" ]; then
  printf '[Service]\nEnvironment=BOT_VERSION=%s\n' "$bot_version" >/etc/systemd/system/tg-bot-admin.service.d/bot-version.conf
  chmod 0644 /etc/systemd/system/tg-bot-admin.service.d/bot-version.conf
fi

rollback_release() {
  trap - ERR
  # trap 现在挂在第一次 mv 之前（F15 复审项 3），因此回滚必须能区分两种状态：
  #   · PREVIOUS_DEST 不存在 → 第一次 mv 还没执行，LIVE_DEST 仍是在跑的旧版本；
  #     此时若按旧逻辑把它挪到 .failed，会把生产版本搬走且服务起不来。
  #   · PREVIOUS_DEST 存在 → 旧版本已被挪走，按「当前 LIVE 挪到 .failed、旧版本放回」回滚。
  if [ ! -e "$PREVIOUS_DEST" ]; then
    echo "[rollback] 切换尚未开始（PREVIOUS_DEST 不存在），保持现有版本与服务不动" >&2
    return 0
  fi
  systemctl stop tg-bot-admin.service || true
  if [ -e "$LIVE_DEST" ]; then mv "$LIVE_DEST" "$RELEASE_STAGE.failed"; fi
  mv "$PREVIOUS_DEST" "$LIVE_DEST"
  if [ "$restart_bot" = 1 ]; then systemctl restart tg-bot-go.service; fi
  systemctl restart tg-bot-admin.service
}

# 先挂 trap 再切换：两次 mv 与后续 daemon-reload/重启/校验中任一步失败都能回滚。
trap rollback_release ERR
if [ -e "$LIVE_DEST" ]; then mv "$LIVE_DEST" "$PREVIOUS_DEST"; fi
mv "$RELEASE_STAGE" "$LIVE_DEST"
systemctl daemon-reload
if [ "$restart_bot" = 1 ]; then systemctl restart tg-bot-go.service; fi
systemctl restart tg-bot-admin.service

ready=0
for attempt in $(seq 1 120); do
  if probe /api/health -fsS --max-time 4 | grep -F '"ok":true' >/dev/null; then ready=1; break; fi
  sleep 0.5
done
test "$ready" = 1

set -a
. /etc/tg-bot-admin.env
. /etc/tg-bot-control.env
set +a
probe /api/v1/capabilities -fsS --max-time 8 -H "Authorization: Bearer $DASHBOARD_AUTH_TOKEN" | grep -F '"schemaVersion"' >/dev/null
# B-3：核对 /api/release 的实时值与本次发布一致（历史事故：陈旧 manifest 覆盖实时值，
# 部署后控制台仍显示 R98/R110）。dashboardVersion 必须等于本次发布的 VERSION。
release_json=$(probe /api/release -fsS --max-time 8 -H "Authorization: Bearer $DASHBOARD_AUTH_TOKEN")
printf '%s' "$release_json" | EXPECTED_RELEASE_ID="$RELEASE_ID" EXPECTED_VERSION="$(cat "$LIVE_DEST/VERSION")" node -e 'const data=JSON.parse(require("fs").readFileSync(0,"utf8")); const problems=[]; if(data.releaseId!==process.env.EXPECTED_RELEASE_ID) problems.push("releaseId"); if(data.dashboardVersion!==process.env.EXPECTED_VERSION) problems.push("dashboardVersion"); if(!data.dashboardDist||!data.dashboardDist.entrySha256) problems.push("dashboardDist"); if(!data.botVersion||data.botVersion==="unknown") problems.push("botVersion"); if(problems.length){console.error("release 元数据不一致: "+problems.join(",")+" -> "+JSON.stringify(data));process.exit(1)} console.log("release 元数据校验通过: dashboard "+data.dashboardVersion+" / bot "+data.botVersion+" / "+data.releaseId)'
systemctl is-active --quiet tg-bot-go.service
systemctl is-active --quiet tg-bot-admin.service
stat -c '%a %U:%G %n' /etc/tg-bot-control.env
trap - ERR
echo "面板服务端口: 8099"
echo "回滚目录: $PREVIOUS_DEST"
REMOTE_ACTIVATE
} | ssh "$HOST" "RELEASE_STAGE='$STAGE' LIVE_DEST='$DEST' PREVIOUS_DEST='$PREVIOUS' RELEASE_ID='$RELEASE_ID' bash -s"
