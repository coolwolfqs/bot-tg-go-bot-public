package moderation

import (
	"testing"
	"time"
)

func resetCrossDup() {
	crossDupMu.Lock()
	crossDupCount = map[int64]map[string]*crossDupEntry{}
	crossDupMu.Unlock()
}

// crossDup (08-09 P2): 同文案 1 小时内 ≥3 个**不同用户**发送 → 触发刷屏
func TestCrossUserDupWindow(t *testing.T) {
	resetCrossDup()

	chatID := int64(-1000001)
	text := "有人知道附近哪家修车好" // ≥8 字符

	// 同一用户连发 3 次 → 不应触发（P2 修复：不再按纯次数计数）
	if markCrossUserDup(chatID, 1001, text) {
		t.Fatal("同用户第 1 次不应触发")
	}
	if markCrossUserDup(chatID, 1001, text) {
		t.Fatal("同用户第 2 次不应触发")
	}
	if markCrossUserDup(chatID, 1001, text) {
		t.Fatal("同用户第 3 次不应触发（同一用户重复发送≠跨用户刷屏）")
	}

	// 第二个用户 → 仍未触发
	if markCrossUserDup(chatID, 1002, text) {
		t.Fatal("2 个不同用户不应触发")
	}

	// 第三个**不同**用户 → 触发
	if !markCrossUserDup(chatID, 1003, text) {
		t.Fatal("3 个不同用户应触发")
	}

	// 模拟窗口过期：置旧时间戳，再发应重置（从当前用户重新计数）不触发
	crossDupMu.Lock()
	e := crossDupCount[chatID][text]
	for uid := range e.users {
		e.users[uid] = time.Now().Unix() - crossDupWindow - 1
	}
	crossDupCount[chatID][text] = e
	crossDupMu.Unlock()

	if markCrossUserDup(chatID, 1004, text) {
		t.Error("窗口外应重置，1 个用户不触发")
	}
}

func TestCrossUserDupExpiresParticipantsIndividually(t *testing.T) {
	resetCrossDup()
	chatID := int64(-1000088)
	text := "多人重复转发但要按小时过期"
	now := time.Now().Unix()
	crossDupMu.Lock()
	crossDupCount[chatID] = map[string]*crossDupEntry{text: {
		users: map[int64]int64{1: now - crossDupWindow - 5, 2: now - 10}, lastTs: now - 10,
	}}
	crossDupMu.Unlock()
	if markCrossUserDup(chatID, 3, text) {
		t.Fatal("窗口外的旧参与者不应与窗口内用户共同触发")
	}
}

// crossDup: 2 个不同用户 + 其中一个重复发送 → 不触发（只有 2 个不同用户）
func TestCrossUserDupSameUsersNoTrigger(t *testing.T) {
	resetCrossDup()

	chatID := int64(-1000002)
	text := "今晚八点老地方集合出发去爬山"

	if markCrossUserDup(chatID, 2001, text) {
		t.Fatal("1 用户不应触发")
	}
	if markCrossUserDup(chatID, 2002, text) {
		t.Fatal("2 用户不应触发")
	}
	// 2001 重复发送：仍是 2 个不同用户
	if markCrossUserDup(chatID, 2001, text) {
		t.Fatal("重复用户不算新用户，仍不应触发")
	}
	// 第三个用户触发
	if !markCrossUserDup(chatID, 2003, text) {
		t.Fatal("3 个不同用户应触发")
	}
}

// crossDup: 短文本不计入（防误伤）
func TestCrossUserDupMinLen(t *testing.T) {
	resetCrossDup()
	if markCrossUserDup(-1000001, 1, "哈哈哈") {
		t.Error("短文本不应计入")
	}
}
