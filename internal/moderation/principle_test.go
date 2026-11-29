package moderation

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"tg-go-bot/internal/common"
)

// ═══ 原理级验证：以计算机原理视角构造样本 ═══

// ── 1. UTF-8 边界：无效字节/截断/代理对/组合字符 ──

func TestUTF8Boundary(t *testing.T) {
	cases := []string{
		"\xff\xfe",           // 无效 UTF-8
		string([]byte{0x80}), // 孤立续字节
		"\u200b\u200c\u200d", // 零宽（已覆盖）
		"👍🏽",                 // emoji + 肤色修饰符（组合）
		"👨‍👩‍👧‍👦",            // ZWJ 家庭 emoji
		"𐍈𐍉𐍊",                // 补充平面字符（4 字节）
		"a\u0300\u0301b",     // 组合音标
		"שלום",               // RTL 希伯来语
		"一二三四五六七八九十百千万亿",                // 全中文
		"a" + strings.Repeat("b", 5000), // 超长
	}
	for _, s := range cases {
		// 所有核心函数不能 panic
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("panic on %q: %v", truncate(s, 20), r)
				}
			}()
			_ = simhash(s)
			_ = textBigrams(s)
			BayesScore(s)
			_, _, _ = contentScore(s, nil, 0, false)
			_ = isGarbageText(s)
			_ = containsZeroWidth(s)
			_ = containsTraditional(s)
			_ = isShortSensitive(s)
			_, _ = usernameScore(s)
			_ = common.SearchKeywords(s)
		}()
	}
}

// ── 2. 极长输入：100KB 消息不崩溃、不超时 ──

func TestExtremeLongInput(t *testing.T) {
	long := strings.Repeat("广告链接 t.me/spam 在线滴滴 上门服务 ", 5000) // ~100KB
	start := time.Now()
	_ = simhash(long)
	_ = textBigrams(long)
	BayesScore(long)
	_, _, _ = contentScore(long, nil, 0, false)
	_ = common.SearchKeywords(long)
	cost := time.Since(start)
	t.Logf("100KB 输入全链路: %v", cost)
	if cost > 2*time.Second {
		t.Errorf("极长输入处理太慢: %v", cost)
	}
}

// ── 3. 哈希冲突：SimHash 指纹库大量相似文本 ──

func TestSimHashCollisionStress(t *testing.T) {
	s := newSpamFingerprintStore(512)
	// 512 条相似垃圾变体（模拟群发变体刷屏）
	base := "本群停用，来这里搜索想要的资源@xxx"
	for i := 0; i < 600; i++ {
		v := fmt.Sprintf("%s%d", base, i)
		s.add(simhash(v))
	}
	// 容量限制：不超 512
	if len(s.fps) > 512 {
		t.Errorf("指纹库超容量: %d", len(s.fps))
	}
	// 新变体应命中
	if !s.match(simhash(base+"999"), 8) {
		t.Error("容量满后新变体应命中")
	}
}

// ── 4. 判定缓存：容量/淘汰/并发 ──

func TestVerdictCacheStress(t *testing.T) {
	c := newVerdictCache(64, time.Hour)
	// 写 1000 条超容量
	for i := 0; i < 1000; i++ {
		c.put(fmt.Sprintf("消息%d", i), "ad", 0.9)
	}
	if len(c.items) > 64 {
		t.Errorf("缓存超容量: %d", len(c.items))
	}
	// 并发读写（race 检测）
	done := make(chan bool, 20)
	for i := 0; i < 20; i++ {
		go func(n int) {
			for j := 0; j < 100; j++ {
				c.put(fmt.Sprintf("消息%d", n*100+j), "normal", 0.9)
				c.get(fmt.Sprintf("消息%d", j))
			}
			done <- true
		}(i)
	}
	for i := 0; i < 20; i++ {
		<-done
	}
}

// ── 5. goroutine 泄漏：连续处理大量任务后 goroutine 数稳定 ──

func TestGoroutineLeak(t *testing.T) {
	before := runtime.NumGoroutine()
	// 大量 AI 任务提交（队列会满，走降级）
	for i := 0; i < 500; i++ {
		submitAITask(&aiTask{bot: nil, msg: nil, chatID: -1000001, userID: int64(i), userName: "t", text: fmt.Sprintf("在线滴滴%d", i)})
	}
	time.Sleep(500 * time.Millisecond)
	after := runtime.NumGoroutine()
	t.Logf("goroutine: before=%d after=%d", before, after)
	// 允许合理增长（AI worker 池 4 + 队列降级），不应爆炸
	if after-before > 100 {
		t.Errorf("goroutine 泄漏嫌疑: %d -> %d", before, after)
	}
}

// ── 6. 计数溢出：跨用户重复计数上限（08-09 P2：按用户去重） ──

func TestCrossDupOverflow(t *testing.T) {
	crossDupMu.Lock()
	crossDupCount = map[int64]map[string]*crossDupEntry{}
	crossDupMu.Unlock()
	// 同一用户发 1000 次 → 不应触发（P2 修复：同用户重复≠跨用户刷屏，防误伤核心）
	triggered := 0
	for i := 0; i < 1000; i++ {
		if markCrossUserDup(-1000001, 777, "有人知道附近哪家修车好") {
			triggered++
		}
	}
	if triggered != 0 {
		t.Errorf("同一用户重复发送不应触发，实际触发 %d 次", triggered)
	}
	// 不同用户 1000 次（去重后仅 1000 个不同用户 → 触发多次）
	triggered = 0
	for i := 0; i < 1000; i++ {
		if markCrossUserDup(-1000001, int64(10000+i), "有人知道附近哪家修车好") {
			triggered++
		}
	}
	if triggered == 0 {
		t.Error("1000 个不同用户应触发")
	}
}

// ── 7. 纯符号/空输入：评分不崩溃 ──

func TestWeirdInputs(t *testing.T) {
	weird := []string{
		"", " ", "。", "...", "!!!!", "🔞🔞🔞", "@", "#", "*", "----",
		"ｱｲｳｴｵ", "１２３４５", "①②③", "㍿", "々〆", "\t\n\r",
	}
	for _, s := range weird {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("panic on %q: %v", s, r)
				}
			}()
			BayesScore(s)
			_, _, _ = contentScore(s, nil, 0, false)
			_ = isGarbageText(s)
			_ = simhash(s)
		}()
	}
}

// ── 8. 极端昵称 ──

func TestExtremeNicknames(t *testing.T) {
	names := []string{
		strings.Repeat("长", 100),         // 超长昵称
		"🎉🎉🎉🎉🎉",                          // 纯 emoji 昵称
		"\u200b\u200c\u200d\u200b\u200c", // 全零宽昵称
		"a",                              // 单字符
		"123456789012345678901234567890", // 纯数字
		"口暴口暴口暴口暴",                       // 重复色情词
	}
	for _, n := range names {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("昵称 panic %q: %v", truncate(n, 20), r)
				}
			}()
			score, reasons := usernameScore(n)
			t.Logf("昵称 %q → U=%d %v", truncate(n, 15), score, reasons)
		}()
	}
}

// ── 9. UTF-8 统计一致性（模拟日志截断场景） ──

func TestTruncateUTF8Safe(t *testing.T) {
	s := "中文测试" + strings.Repeat("啊", 100)
	r := truncate(s, 10)
	if !utf8.ValidString(r) {
		t.Errorf("truncate 产生无效 UTF-8: %q", r)
	}
	// 截断不改变语义边界
	runes := []rune(r)
	if len(runes) != 11 { // 10 + …
		t.Errorf("截断长度错误: %d", len(runes))
	}
}

// ── 10. 纯函数幂等性（重复调用结果一致） ──

func TestDeterminism(t *testing.T) {
	texts := []string{"在线滴滴", "专业姆狗", "今天天气不错"}
	for _, text := range texts {
		h1, h2 := simhash(text), simhash(text)
		if h1 != h2 {
			t.Errorf("simhash 不确定: %s", text)
		}
		s1, s2 := BayesScore(text), BayesScore(text)
		if s1 != s2 {
			t.Errorf("BayesScore 不确定: %s %.4f vs %.4f", text, s1, s2)
		}
	}
}
