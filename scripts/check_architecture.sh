#!/bin/bash
# 架构约束检查（R89：评分叶子 + 处罚门面 + 分层无环 + 全局入群审核）
# 用法: ./scripts/check_architecture.sh
# 失败时退出码非 0。校验规则 = 只允许「白名单依赖边」，其余一律禁止：
#  - appeal/platform 不得依赖 moderation 引擎；admin 仅允许只读管理员缓存边
#  - 业务模块不得互相纠缠（唯一合法边：platform → appeal 命令门面）
#  - risk（纯评分叶子）零内部依赖；punish（领域包）只依赖 common/tgapi
#  - moderation 不得直接调用 Telegram 封禁/禁言 API，必须交给 punish
#  - 基础设施(common/safego/telemetry/registry) 零内部依赖
#  - tgapi 只允许依赖 telemetry + safego（R116：panic 恢复原语从 common 下沉到
#    中立的 safego，tgapi 不再依赖 common；此检查已纳入 scripts/gate.sh 防止再静默腐烂）
#  - 无 import 环
set -u
cd "$(dirname "$0")/.."
FAIL=0

if ! command -v go >/dev/null 2>&1; then
  echo "⚠️ 未找到 Go 工具链，跳过架构依赖检查（需要安装 Go 1.22+ 后重跑）" >&2
  exit 2
fi

# deps <pkg> 列出该包依赖的 tg-go-bot 内部包（仅内部，去前缀去空）
deps() {
  go list -f '{{join .Imports " "}}' "tg-go-bot/internal/$1" 2>/dev/null \
    | tr ' ' '\n' | grep '^tg-go-bot/internal/' | sed 's|tg-go-bot/internal/||' | sort -u
}

# check <pkg> <允许依赖的白名单...>
check() {
  local pkg="$1"; shift
  for d in $(deps "$pkg"); do
    if ! echo "$@" | grep -qw "$d"; then
      echo "❌ ${pkg} 存在未授权依赖: ${d}（允许: $*）"
      FAIL=1
    fi
  done
}

echo "==> 架构约束检查（R89）"

# 白名单依赖边（分层单向）
check common          # 基础设施：零内部依赖
check safego          # 基础设施：goroutine panic 恢复原语（叶子，零内部依赖）
check whitelist       # 全局用户豁免：持久化存储 + 热路径判定
check risk            # 评分函数必须是纯叶子，无运行时/Telegram/配置依赖
check registry whitelist
check tgapi          telemetry safego
check admission      common tgapi
check punish   common tgapi
check model     common
check moderation common admission model moderation/message punish registry risk safego tgapi telemetry whitelist
# admin bot admission consults the moderation-owned admin cache; this is a
# read-only identity edge, not a moderation decision dependency.
check admin     common admission moderation punish registry tgapi
check appeal    common punish registry tgapi telemetry
check platform  appeal common registry tgapi
check agent     common model registry tgapi
check controlapi admin agent common model risk telemetry whitelist

# 显式禁止未获豁免的门面依赖引擎（防回退到重构前）
for f in appeal platform; do
  if deps "$f" | grep -qx moderation; then
    echo "❌ 门面 $f 重新依赖了 moderation 引擎（R38 违反）"
    FAIL=1
  fi
done

# Automatic score outcomes must cross the punishment facade.  Comments and
# tests are excluded so this catches only executable production call sites.
DIRECT_ENFORCEMENT=$(grep -RE '^[[:space:]]*tgapi\.(EnqueueBan|EnqueueRestrict|RestrictUser|BanUser)\(' internal/moderation --include='*.go' --exclude='*_test.go' || true)
if [ -n "$DIRECT_ENFORCEMENT" ]; then
	echo "❌ moderation 直接调用 Telegram 封禁/禁言，必须经 punish 门面："
	echo "$DIRECT_ENFORCEMENT"
	FAIL=1
fi

# 环检测（go list 有环会报错；其他构建错误不能误报成 import 环）
LIST_OUTPUT=$(go list ./... 2>&1) || {
	echo "❌ go list 失败，未能完成依赖/环检测:"
	echo "$LIST_OUTPUT"
	FAIL=1
}

if [ "$FAIL" = "0" ]; then
  echo "✅ 架构约束全部通过（无环、分层单向、受限门面依赖和数据所有权边界清晰）"
else
  exit 1
fi
