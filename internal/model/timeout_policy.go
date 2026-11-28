package model

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// R156（P4-4）：审核链路 AI 长尾超时熔断与快速切备胎。
// 生产观测：61 近 24h AI P50=1.88s、P95=4.87s，偶发主模型 30s 长尾阻塞。
// 当审核链路存在备用候选模型（candidateCount > 1）时，主模型单次超时上限默认收紧至 12s
// （可通过 MODERATION_PRIMARY_TIMEOUT_SEC 覆盖，范围 5–60s），超时后立即切换备胎模型，
// 避免 30s+ 长尾阻塞消息删除与队列积压。

const (
	defaultModerationPrimaryTimeout = 12 * time.Second
	moderationSlowWarnMs            = 8000
)

func moderationPrimaryTimeoutCap() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("MODERATION_PRIMARY_TIMEOUT_SEC")); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil && sec >= minTimeoutSeconds && sec <= 60 {
			return time.Duration(sec) * time.Second
		}
	}
	return defaultModerationPrimaryTimeout
}

func moderationAttemptTimeout(channelTimeoutSec int, isModerationLane bool, attemptIndex, candidateCount int) time.Duration {
	if channelTimeoutSec <= 0 {
		channelTimeoutSec = 45
	}
	timeout := time.Duration(channelTimeoutSec) * time.Second
	if isModerationLane && attemptIndex == 0 && candidateCount > 1 {
		if capDuration := moderationPrimaryTimeoutCap(); capDuration < timeout {
			return capDuration
		}
	}
	return timeout
}
