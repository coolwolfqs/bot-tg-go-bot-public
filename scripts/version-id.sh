#!/bin/bash
# 版本标识归一（两条线共用，改动请同步）。
#
# 历史写法：VERSION 文件里是裸数字（如 145）或 R145，构建时统一拼成 R<数字>。
# laya 决策引擎线改用 LR 命名空间后，VERSION 直接写 LR879 这样的完整标识。
# 规则只有一条：**已带字母前缀的原样使用，裸数字补 R**（保持正式线旧写法行为不变）。
# 命名空间是否用对（正式线必须 R、laya 必须 LR）由 scripts/check-namespaces.sh 负责，
# 这里只做形态归一，不做策略判断。
version_id() {
  local raw
  raw="$(printf '%s' "${1:-}" | tr -d '[:space:]')"
  case "$raw" in
    '')      return 1 ;;
    [0-9]*)  printf 'R%s\n' "$raw" ;;
    *)       printf '%s\n' "$raw" ;;
  esac
}

# 读取发布号参数：允许 "879" / "R879" / "LR879" 三种写法，返回裸数字。
release_number() {
  local raw
  raw="$(printf '%s' "${1:-}" | tr -d '[:space:]')"
  raw="${raw#LR}"
  raw="${raw#R}"
  case "$raw" in
    ''|*[!0-9]*) return 1 ;;
    *)           printf '%s\n' "$raw" ;;
  esac
}
