package moderation

import "testing"

func TestIsShortProbeText(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"洗咪", true},
		{"好做", true},
		{"在岗", true},
		{"兼职", true},   // 08-06 实锤：裸「兼职」AI 判 normal 0.95 放行
		{"洗饯", true},   // 08-06 实锤：洗钱暗语（Sahil ×4 全放行）
		{"好", false},   // 白名单
		{"好的", false},  // 白名单
		{"收到", false},  // 白名单
		{"下班了", false}, // 白名单
		{"", false},
		{"洗咪咪", true},        // 3 字非白名单
		{"这是一条长消息测试", false}, // 超 4 字
	}
	for _, c := range cases {
		if got := isShortProbeText(c.text); got != c.want {
			t.Errorf("isShortProbeText(%q) = %v, want %v", c.text, got, c.want)
		}
	}
}

// ── 08-06 R19：白名单短词孤立首条（「在呢/我在」家族）──

func TestIsIsolatedBareWhitelist(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		histLen int
		isReply bool
		want    bool
	}{
		{"在呢 首条非回复 命中", "在呢", 1, false, true},
		{"我在 首条非回复 命中", "我在", 1, false, true},
		{"在的 首条非回复 命中", "在的", 1, false, true},
		{"兼职 非白名单不命中", "兼职", 1, false, false},
		{"好的 首条非回复 命中", "好的", 1, false, true},
		{"在呢 有历史 不命中", "在呢", 2, false, false},
		{"在呢 回复 不命中", "在呢", 1, true, false},
		{"在呢 有历史+回复 不命中", "在呢", 3, true, false},
		{"周末去哪 非白名单不命中", "周末去哪", 1, false, false},
	}
	for _, c := range cases {
		if got := isIsolatedBareWhitelist(c.text, c.histLen, c.isReply); got != c.want {
			t.Errorf("%s: isIsolatedBareWhitelist(%q,%d,%v) = %v, want %v", c.name, c.text, c.histLen, c.isReply, got, c.want)
		}
	}
}

func resetRot() {
	rotMu.Lock()
	rotStates = map[int64]*rotState{}
	rotMu.Unlock()
}

func TestRecordShortRotation(t *testing.T) {
	resetRot()
	// 2 个账号 1 种文本 → 不活跃
	recordShortRotation(1, 10, "洗咪")
	_, _, active := recordShortRotation(1, 11, "洗咪")
	if active {
		t.Fatal("2账号1文本不应活跃")
	}
	// 3 个账号 2 种文本 → 活跃
	_, _, active = recordShortRotation(1, 12, "好做")
	if !active {
		t.Fatal("3账号2文本应活跃")
	}
	// 白名单不计入：新 chat 只发"好的/收到" → 永不活跃
	_, _, active = recordShortRotation(2, 20, "好的")
	if active {
		t.Fatal("白名单不应触发轮换")
	}
	recordShortRotation(2, 21, "收到")
	recordShortRotation(2, 22, "谢谢")
	_, _, active = recordShortRotation(2, 23, "哈哈")
	if active {
		t.Fatal("纯白名单聊天不应触发轮换")
	}
}

func TestCountShortMessages(t *testing.T) {
	resetRot()
	// 同一 chat+user 的历史累计（换词也累计）
	addToHistory(3, 30, "洗咪")
	addToHistory(3, 30, "好做")
	addToHistory(3, 30, "好的") // 白名单不计
	if n := countShortMessages(3, 30); n != 2 {
		t.Fatalf("countShortMessages = %d, want 2", n)
	}
	// 不同 chat 隔离
	addToHistory(4, 30, "洗咪")
	if n := countShortMessages(3, 30); n != 2 {
		t.Fatalf("跨chat不应影响: %d", n)
	}
}

// R22：单字拆分试探（兼/职 拆两条发）
func TestIsIsolatedBareSingleCJK(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		histLen int
		isReply bool
		want    bool
	}{
		{"兼 首条", "兼", 1, false, true},
		{"职 首条", "职", 1, false, true},
		{"结 首条", "结", 1, false, true},
		{"白名单单字 在", "在", 1, false, false},
		{"白名单单字 好", "好", 1, false, false},
		{"日常语气词 啊", "啊", 1, false, false},
		{"日常语气词 哈", "哈", 1, false, false},
		{"非首条", "兼", 2, false, false},
		{"回复上下文", "兼", 1, true, false},
		{"非单字", "兼職", 1, false, false},
		{"ASCII", "y", 1, false, false},
		{"空文本", "", 1, false, false},
	}
	for _, c := range cases {
		if got := isIsolatedBareSingleCJK(c.text, c.histLen, c.isReply); got != c.want {
			t.Errorf("%s: isIsolatedBareSingleCJK(%q,%d,%v) = %v, want %v",
				c.name, c.text, c.histLen, c.isReply, got, c.want)
		}
	}
}
