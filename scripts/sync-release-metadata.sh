#!/bin/bash
# 从**实际部署的二进制**推导并写入版本元数据，消除手工维护导致的漂移。
#
# 背景：管理台曾长期显示 r94-review61-9dd9e655，而主机上实际运行的是 R96
# 二进制（a51c0b94…）。原因是三处元数据各由人手维护、互不校验：
#   1. /opt/tg-bot-admin/release-manifest.json 的 botVersion / botBinarySha256
#   2. /opt/tg-bot-admin/VERSION                  （dashboard 版本）
#   3. systemd drop-in 的 BOT_VERSION
# 本脚本只信任一件事——运行中二进制的自述身份（tg-bot --version），
# 其余全部由它推导，并在写完后回读 /api/release 做端到端断言。
#
# 用法:
#   sync-release-metadata.sh [--check] [--no-restart]
#     --check       只校验，不写任何文件
#     --no-restart  写文件但不重启管理台（用于分阶段执行）
#
# 安全说明：调用目标二进制时固定 CONFIG_PATH=/nonexistent 并加 timeout。
# 若目标二进制**不支持** --version（即本次修复之前的旧版本），它会在加载
# 配置阶段立即失败退出，而不会真的启动一个争抢 Telegram 更新的机器人。
set -euo pipefail

BOT_BINARY="${BOT_BINARY:-/opt/tg-unban-bot/tg-bot}"
ADMIN_DIR="${ADMIN_DIR:-/opt/tg-bot-admin}"
ADMIN_SERVICE="${ADMIN_SERVICE:-tg-bot-admin}"
DASHBOARD_VERSION="${DASHBOARD_VERSION:-}"
CHECK_ONLY=0
DO_RESTART=1

for arg in "$@"; do
	case "$arg" in
	--check) CHECK_ONLY=1 ;;
	--no-restart) DO_RESTART=0 ;;
	-h | --help)
		sed -n '2,20p' "$0"
		exit 0
		;;
	*)
		echo "未知参数: $arg" >&2
		exit 2
		;;
	esac
done

fail() {
	echo "!! $*" >&2
	exit 1
}

[ -x "$BOT_BINARY" ] || fail "找不到可执行文件: $BOT_BINARY"

echo "==> 读取二进制自述身份: $BOT_BINARY"
# CONFIG_PATH 故意指向不存在的文件：旧二进制会在此处失败退出而非启动机器人。
VERSION_OUT="$(CONFIG_PATH=/nonexistent/sync-release-metadata.json timeout 15 "$BOT_BINARY" --version 2>&1)" ||
	fail "「$BOT_BINARY --version」执行失败（退出码 $?）。该二进制可能不支持 --version——继续执行会让它启动一个真实机器人实例，已中止。"

BOT_VERSION="$(printf '%s\n' "$VERSION_OUT" | sed -n 's/^version:[[:space:]]*//p' | head -1)"
BOT_REVISION="$(printf '%s\n' "$VERSION_OUT" | sed -n 's/^revision:[[:space:]]*//p' | head -1)"
BOT_SHA256="$(printf '%s\n' "$VERSION_OUT" | sed -n 's/^sha256:[[:space:]]*//p' | head -1)"

[ -n "$BOT_VERSION" ] || fail "无法从 --version 输出解析 version 字段"
[ -n "$BOT_REVISION" ] || fail "无法从 --version 输出解析 revision 字段"
[ -n "$BOT_SHA256" ] || fail "无法从 --version 输出解析 sha256 字段"

# 独立复算一次，防止二进制自述与文件实际内容不符。
ACTUAL_SHA256="$(sha256sum "$BOT_BINARY" | cut -d' ' -f1)"
[ "$BOT_SHA256" = "$ACTUAL_SHA256" ] ||
	fail "二进制自述 sha256 ($BOT_SHA256) 与文件实际哈希 ($ACTUAL_SHA256) 不一致"

echo "    version:  $BOT_VERSION"
echo "    revision: $BOT_REVISION"
echo "    sha256:   $BOT_SHA256"

MANIFEST="$ADMIN_DIR/release-manifest.json"
[ -f "$MANIFEST" ] || fail "找不到 $MANIFEST"

# dashboard 版本：未显式指定时沿用 VERSION 文件现值，避免脚本擅自改写它。
DASHBOARD_VERSION_EXPLICIT=0
if [ -n "$DASHBOARD_VERSION" ]; then
	DASHBOARD_VERSION_EXPLICIT=1
elif [ -f "$ADMIN_DIR/VERSION" ]; then
	DASHBOARD_VERSION="$(tr -d '[:space:]' <"$ADMIN_DIR/VERSION")"
fi
DASHBOARD_VERSION="${DASHBOARD_VERSION:-unknown}"

echo "==> 当前元数据"
python3 - "$MANIFEST" <<'PY'
import json, sys
m = json.load(open(sys.argv[1]))
for k in ("botVersion", "botCommit", "botBinarySha256", "dashboardVersion", "dashboardCommit", "releaseId"):
    print(f"    {k}: {m.get(k)}")
PY
echo "    (dashboard VERSION 文件: $DASHBOARD_VERSION)"

if [ "$CHECK_ONLY" = "1" ]; then
	echo "==> --check 模式：不写入"
	CUR="$(python3 -c "import json,sys;print(json.load(open(sys.argv[1])).get('botBinarySha256',''))" "$MANIFEST")"
	if [ "$CUR" = "$BOT_SHA256" ]; then
		echo "OK: manifest 与运行中二进制一致"
		exit 0
	fi
	echo "DRIFT: manifest 声明 $CUR，实际二进制 $BOT_SHA256" >&2
	exit 1
fi

echo "==> 写入 $MANIFEST"
python3 - "$MANIFEST" "$BOT_VERSION" "$BOT_REVISION" "$BOT_SHA256" "$DASHBOARD_VERSION" <<'PY'
import json, sys, datetime
path, version, revision, sha, dash = sys.argv[1:6]
now = datetime.datetime.now(datetime.timezone.utc)
m = json.load(open(path))
m["botVersion"] = version
m["botCommit"] = revision
m["botBinarySha256"] = sha
m["dashboardVersion"] = dash
m["dashboardCommit"] = dash
m["releaseId"] = f"{now.strftime('%Y%m%dT%H%M%SZ')}-{version.lower()}"
m["deployedAt"] = now.strftime('%Y-%m-%dT%H:%M:%SZ')
m["note"] = (
    f"Version metadata derived from the running binary by scripts/sync-release-metadata.sh "
    f"({version} / {revision[:12]}). Replaces hand-maintained values that had drifted from the deployed binary."
)
tmp = path + ".tmp"
json.dump(m, open(tmp, "w"), ensure_ascii=False, indent=2)
open(tmp, "a").write("\n")
import os
os.replace(tmp, path)
print(json.dumps({k: m[k] for k in ("botVersion", "botCommit", "botBinarySha256", "dashboardVersion", "releaseId", "deployedAt")}, ensure_ascii=False, indent=2))
PY

if [ "$DASHBOARD_VERSION_EXPLICIT" = "1" ]; then
	echo "==> 写入 $ADMIN_DIR/VERSION"
	printf '%s\n' "$DASHBOARD_VERSION" >"$ADMIN_DIR/VERSION"
fi

echo "==> 写入 systemd drop-in BOT_VERSION"
# 两个 unit 的 drop-in 文件名历史上不一致：admin 用 bot-version.conf，
# bot 用 version.conf。两种都要覆盖，否则会留下一个陈旧的 BOT_VERSION。
for unit in tg-bot-admin tg-bot-go; do
	dir="/etc/systemd/system/${unit}.service.d"
	[ -d "$dir" ] || continue
	for conf in "$dir/bot-version.conf" "$dir/version.conf"; do
		[ -f "$conf" ] || continue
		cat >"$conf" <<EOF
[Service]
Environment=BOT_VERSION=${BOT_VERSION}
EOF
		echo "    $conf -> BOT_VERSION=${BOT_VERSION}"
	done
done
systemctl daemon-reload

if [ "$DO_RESTART" = "1" ]; then
	echo "==> 重启 $ADMIN_SERVICE 以加载新的 BOT_VERSION"
	systemctl restart "$ADMIN_SERVICE"
	sleep 3
fi

echo "==> 端到端断言：回读 /api/release"
# /api/release 需要会话 Cookie（Bearer 令牌只用于 /api/auth/login），
# 因此这里先登录拿 Cookie，再回读。
# 注意：响应体写入临时文件而不是管道——python 的 stdin 已被 heredoc 占用，
# 二者同时使用会让 python 读到脚本自身而非 JSON。
TOKEN_FILE="${DASHBOARD_ENV_FILE:-/etc/tg-bot-admin.env}"
BASE_URL="${DASHBOARD_BASE_URL:-http://127.0.0.1:8099}"
ASSERT_STATUS=0
if [ -f "$TOKEN_FILE" ]; then
	TOK="$(sed -n 's/^DASHBOARD_AUTH_TOKEN=//p' "$TOKEN_FILE" | head -1 | tr -d '"'"'"'')"
	if [ -n "$TOK" ]; then
		JAR="$(mktemp)"
		BODY_FILE="$(mktemp)"
		curl -s -m 10 -c "$JAR" -X POST -H 'Content-Type: application/json' \
			-d "$(python3 -c 'import json,sys;print(json.dumps({"token":sys.argv[1]}))' "$TOK")" \
			"$BASE_URL/api/auth/login" >/dev/null 2>&1 || true
		curl -s -m 10 -b "$JAR" "$BASE_URL/api/release" -o "$BODY_FILE" || true
		rm -f "$JAR"
		if [ -s "$BODY_FILE" ]; then
			python3 - "$BOT_SHA256" "$BOT_VERSION" "$BODY_FILE" <<'PY'
import json, sys
want_sha, want_ver, path = sys.argv[1], sys.argv[2], sys.argv[3]
d = json.load(open(path))
print("    api botVersion:      ", d.get("botVersion"))
print("    api botBinarySha256: ", d.get("botBinarySha256"))
print("    api dashboardVersion:", d.get("dashboardVersion"))
ok = d.get("botBinarySha256") == want_sha and d.get("botVersion") == want_ver
print("OK: /api/release 与实际二进制一致" if ok else "MISMATCH: /api/release 与二进制不一致")
sys.exit(0 if ok else 1)
PY
			ASSERT_STATUS=$?
		else
			echo "!! 未能从 $BASE_URL/api/release 取到响应（管理台可能尚未就绪）" >&2
			ASSERT_STATUS=1
		fi
		rm -f "$BODY_FILE"
	fi
fi
if [ "$ASSERT_STATUS" != "0" ]; then
	echo "!! 端到端断言未通过（元数据已写入，请检查管理台后重跑 --check）" >&2
	exit "$ASSERT_STATUS"
fi

echo "==> 完成"
