package model

import (
	"testing"
	"time"
)

func TestModerationAttemptTimeoutFastFailover(t *testing.T) {
	// 1. 审核链路主模型且存在备胎时，30s/45s 渠道超时被收紧至 12s 快速切备胎
	if got := moderationAttemptTimeout(45, true, 0, 2); got != 12*time.Second {
		t.Fatalf("expected 12s primary cap for moderation with fallback, got %s", got)
	}
	// 2. 渠道本身配置更短（如 8s）时尊重渠道配置
	if got := moderationAttemptTimeout(8, true, 0, 2); got != 8*time.Second {
		t.Fatalf("expected channel 8s to win over 12s cap, got %s", got)
	}
	// 3. 仅有单个模型（无备胎）或已是备胎（index>0）时保留完整渠道超时
	if got := moderationAttemptTimeout(30, true, 0, 1); got != 30*time.Second {
		t.Fatalf("expected 30s when no fallback candidate exists, got %s", got)
	}
	if got := moderationAttemptTimeout(30, true, 1, 2); got != 30*time.Second {
		t.Fatalf("expected 30s for fallback attempt, got %s", got)
	}
	// 4. 非审核链路（如 Agent 对话）不受 12s 收紧影响
	if got := moderationAttemptTimeout(45, false, 0, 2); got != 45*time.Second {
		t.Fatalf("expected 45s for non-moderation lane, got %s", got)
	}
	// 5. 环境变量覆盖
	t.Setenv("MODERATION_PRIMARY_TIMEOUT_SEC", "15")
	if got := moderationAttemptTimeout(45, true, 0, 2); got != 15*time.Second {
		t.Fatalf("expected 15s from env override, got %s", got)
	}
}
