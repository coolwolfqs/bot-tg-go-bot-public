#!/bin/bash
# tg-go-bot 版本化构建（08-09 P8：仓库二进制命名规范 bot-R<版本>）
# 用法: ./scripts/build.sh [版本号]
# 默认读取 VERSION 文件；产物输出到 repo 根目录 bot-R<版本>
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION="${1:-$(cat VERSION 2>/dev/null || echo 36)}"
VERSION="${VERSION#R}"
OUT="bot-R${VERSION}"

TARGET_GOOS="${TARGET_GOOS:-linux}"
TARGET_GOARCH="${TARGET_GOARCH:-amd64}"
echo "==> 构建 ${OUT}（${TARGET_GOOS}/${TARGET_GOARCH}, CGO_ENABLED=0）"
CGO_ENABLED=0 GOOS="$TARGET_GOOS" GOARCH="$TARGET_GOARCH" go build -trimpath -ldflags "-s -w" -o "${OUT}" ./cmd/bot
echo "==> 完成: ${OUT}"
md5sum "${OUT}"
