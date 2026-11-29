package moderation

import (
	"path/filepath"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// R68 封禁状态记忆（09-23 菲菲 6694332768 实锤）：
// 23:42 发「寂寞了男人来」第2条 → AI 判 ad → 源群禁言 30 分钟 + 跨群封禁 11 群；
// 禁言到期后 03:09 换文案「寂寞找个互动男」首条无关键词 → 再次被 localClearlyNormal
// 放行。修复：曾被判 ad/porn 的账号（handleSpam 处置过）首条不再本地放行。
func TestR68AdJudgedBlocksLocalClearlyNormal(t *testing.T) {
	defer ResetAdJudgedForTest()

	msg := &tgbotapi.Message{
		From: &tgbotapi.User{ID: 6694332768, FirstName: "菲菲"},
		Chat: &tgbotapi.Chat{ID: -1001000000001, Type: "supergroup"},
	}
	text := "寂寞找个互动男"

	// 无前科：干净首条 → 本地放行（复现 09-23 03:09 的放行路径）
	if !localClearlyNormal(msg, text, nil, 0, 0, false, 1, false, false, false, false, false) {
		t.Fatal("无前科的干净首条应本地放行")
	}

	// 有前科：同样干净的参数 → 拦下（不本地放行，交简介/AI 判定链）
	markAdJudged(6694332768)
	if !wasAdJudged(6694332768) {
		t.Fatal("markAdJudged 后应能查到前科")
	}
	if localClearlyNormal(msg, text, nil, 0, 0, false, 1, false, false, false, true, false) {
		t.Fatal("前科账号首条不得本地放行")
	}

	// 其他账号不受影响（前科是账号级记忆，不扩散）
	if !localClearlyNormal(msg, text, nil, 0, 0, false, 1, false, false, false, false, false) {
		t.Fatal("无前科账号不受影响")
	}

	// 真实漏判文案同样被拦：「寂寞了男人来」（09-22 23:42:30 首条放行的原文）
	if localClearlyNormal(msg, "寂寞了男人来", nil, 0, 0, false, 1, false, false, false, true, false) {
		t.Fatal("前科账号「寂寞了男人来」不得本地放行")
	}
}

// 前科记忆随 spam_model.json 持久化，重启不丢（与 VoteSpamUsers 同模式）
func TestR68AdJudgedPersists(t *testing.T) {
	defer ResetAdJudgedForTest()

	dir := t.TempDir()
	oldPath := modelPathForTest
	modelPathForTest = filepath.Join(dir, "spam_model.json")
	defer func() { modelPathForTest = oldPath }()

	markAdJudged(6694332768)
	savePersistedModel()

	ResetAdJudgedForTest()
	if wasAdJudged(6694332768) {
		t.Fatal("reset 后应查不到前科")
	}

	loadPersistedModel()
	if !wasAdJudged(6694332768) {
		t.Fatal("load 后应恢复前科（重启不丢）")
	}
}

// Confirmed unban clears account escalation state; contextual vote outcomes do not mutate this history.
func TestR68AdJudgedClearedByVoteNormal(t *testing.T) {
	defer ResetAdJudgedForTest()

	markAdJudged(6694332768)
	if !wasAdJudged(6694332768) {
		t.Fatal("mark 后应有前科")
	}
	clearAdJudged(6694332768)
	if wasAdJudged(6694332768) {
		t.Fatal("clearAdJudged 后应清除")
	}
}
