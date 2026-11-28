#!/bin/bash
# tg-go-bot 版本化构建（仓库二进制命名规范：bot-<版本标识>）
# 用法: ./scripts/build.sh [版本号]
# 默认读取 VERSION 文件；版本标识由 scripts/version-id.sh 归一（裸数字或 R116 都得到 R116）。
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
cd "$SCRIPT_DIR/.."
. "$SCRIPT_DIR/version-id.sh"

VERSION="$(version_id "${1:-$(cat VERSION 2>/dev/null || echo 36)}")" || {
	echo "!! VERSION 为空，无法确定版本标识" >&2
	exit 1
}
OUT="bot-${VERSION}"

TARGET_GOOS="${TARGET_GOOS:-linux}"
TARGET_GOARCH="${TARGET_GOARCH:-amd64}"

# 注入构建溯源：版本号来自 VERSION，revision 优先取显式传入的 BUILD_REVISION，
# 其次 git，最后 unknown。
#
# 为什么需要 BUILD_REVISION：正式发布是把 source/ 用 tar 同步到目标机再构建
# （不含 .git），此时 `git rev-parse HEAD` 只能得到 unknown，会让部署/验收脚本
# （tools/deploy-bot-61.sh、tools/verify-*.sh）的"revision 为真实 commit"断言失败。
# 发布流程应显式传入被测源码的 commit：
#   BUILD_REVISION=771564e… ./scripts/build.sh R116
REVISION="${BUILD_REVISION:-$(git rev-parse HEAD 2>/dev/null || echo unknown)}"
echo "==> 构建 ${OUT}（${TARGET_GOOS}/${TARGET_GOARCH}, CGO_ENABLED=0, revision=${REVISION}）"
CGO_ENABLED=0 GOOS="$TARGET_GOOS" GOARCH="$TARGET_GOARCH" go build -trimpath \
	-ldflags "-s -w -X main.buildVersion=${VERSION} -X main.buildRevision=${REVISION}" \
	-o "${OUT}" ./cmd/bot

HOST_GOOS="$(go env GOOS)"
HOST_GOARCH="$(go env GOARCH)"
if [ "$TARGET_GOOS" = "$HOST_GOOS" ] && [ "$TARGET_GOARCH" = "$HOST_GOARCH" ]; then
	# 本机构建时验证 --version 在不加载配置的前提下成功退出。若标志处理
	# 失效，CONFIG_PATH 缺失会让自检失败，而不会启动第二个 Telegram 实例。
	echo "==> 自检 --version（CONFIG_PATH 故意指向不存在的文件）"
	VERSION_OUT="$(CONFIG_PATH=/nonexistent/tg-go-bot-selftest.json "${PWD}/${OUT}" --version)" || {
		echo "!! 自检失败：${OUT} --version 未能独立退出（标志处理可能失效）" >&2
		exit 1
	}
	echo "${VERSION_OUT}"
	# 自述必须等于注入的版本标识（防止有人再改前缀却默默生成版本号对不上的二进制）。
	REPORTED="$(printf '%s\n' "$VERSION_OUT" | sed -n 's/^version:[[:space:]]*//p' | head -1)"
	if [ "$REPORTED" != "$VERSION" ]; then
		echo "!! 自检失败：注入的版本标识是 ${VERSION}，二进制自述却是 ${REPORTED}" >&2
		exit 1
	fi
else
	echo "==> 交叉编译目标 ${TARGET_GOOS}/${TARGET_GOARCH}，跳过本机执行；需在目标机验证 --version"
fi

echo "==> 完成: ${OUT}"
md5sum "${OUT}"
sha256sum "${OUT}"
