package moderation

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// ── 生僻字试探规则（L2）单元测试 ────────────────────────

func TestRareProbeLevel_Probes(t *testing.T) {
	// 垃圾号试探：全生僻字超短组合，应触发
	probes := []string{
		"轲抈",   // 上轮实锤
		"偭复",   // 变体组合
		"仩復",   // 生僻+繁体
		"偭復仩",  // 3 字全生僻
		"仩復偭",  // 3 字变序
		"轲抈🥵",  // 生僻字 + emoji（CJK 部分全生僻）
		"偭復仩🥵", // 3 字生僻 + emoji
		"轲",    // 单生僻字
	}
	for _, s := range probes {
		level, ok := rareProbeLevel(s)
		if !ok {
			t.Errorf("%q: 期望触发试探，实际未触发", s)
		} else if level < 1 {
			t.Errorf("%q: 期望 level>=1，实际 %d", s, level)
		}
	}
}

func TestRareProbeLevel_Legit(t *testing.T) {
	// 正常消息/名字/白名单词：不得触发（误伤防护 R9）
	legit := []string{
		"邂逅",           // 白名单：正常生僻成语
		"璀璨星河",         // 白名单词在句中
		"饕餮盛宴",         // 白名单
		"王垚",           // 人名：1/2 常用字比例，不触发
		"张曦",           // 人名：1/2，不触发
		"在吗",           // 常用字
		"上门",           // 敏感短词（优先级让位给短词规则）
		"反差",           // 敏感短词
		"可箹",           // 敏感短词（可约变体）
		"我们",           // 常用字
		"好的",           // 常用字
		"主动",           // 常用字（上轮用户待确认项，非生僻试探）
		"啦啦",           // 常用字
		"哈哈",           // 常用字
		"hello",        // 非中文
		"12345",        // 数字
		"在吗😊",          // 常用字 + emoji
		"今天天气不错适合出去走走", // 长句
	}
	for _, s := range legit {
		if level, ok := rareProbeLevel(s); ok {
			t.Errorf("%q: 期望放行，实际触发试探 L%d", s, level)
		}
	}
}

// TestRareProbeLevel_AcceptableHits 可接受的误伤面（R9：仅警告可申诉）：
// 叠字生僻昵称（垚垚/曦曦）触发试探，但只会删+警告，不封禁。
func TestRareProbeLevel_AcceptableHits(t *testing.T) {
	for _, s := range []string{"垚垚", "曦曦", "淼淼"} {
		if _, ok := rareProbeLevel(s); !ok {
			t.Errorf("%q: 期望触发（警告级），实际未触发", s)
		}
	}
}

// TestRareProbeLevel_WhitelistQuality 白名单词本身必须是"全生僻"才有意义：
// 若某词含常用字，它本来就不会触发，属于冗余白名单（无害但应清理）。
func TestRareProbeLevel_WhitelistQuality(t *testing.T) {
	for _, w := range legitRareWords {
		cjk := 0
		rare := 0
		for _, r := range w {
			if !isCJK(r) {
				continue
			}
			cjk++
			if !isCommonChar(r) {
				rare++
			}
		}
		if cjk > 0 && cjk == rare {
			// 全生僻词 → 白名单必要（验证其确实会被 rareProbeLevel 命中而白名单放行）
			if lv, ok := rareProbeLevel(w); ok {
				t.Errorf("白名单词 %q 自身触发 L%d —— 白名单失效!", w, lv)
			}
		}
	}
}

// TestProbeState_PersistRoundTrip 账号试探计数落盘/加载往返
func TestProbeState_PersistRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "probe_state.json")
	os.Setenv("PROBE_STATE_PATH", path)
	defer os.Unsetenv("PROBE_STATE_PATH")

	// 重置全局态
	probeMu.Lock()
	probeCounts = map[string]probeEntry{}
	probeDirty = false
	probeMu.Unlock()

	// 同一账号累计 2 次 → 应达封禁阈值
	n1 := bumpProbe(10001)
	if n1 != 1 {
		t.Fatalf("第 1 次 bump 期望 1，实际 %d", n1)
	}
	n2 := bumpProbe(10001)
	if n2 != 2 {
		t.Fatalf("第 2 次 bump 期望 2，实际 %d", n2)
	}
	if probeCount(10001) != 2 {
		t.Fatalf("probeCount 期望 2，实际 %d", probeCount(10001))
	}

	saveProbeState()

	// 模拟重启：清空内存，重新加载
	probeMu.Lock()
	probeCounts = map[string]probeEntry{}
	probeDirty = false
	probeMu.Unlock()

	loadProbeState()
	if probeCount(10001) != 2 {
		t.Fatalf("重启后 probeCount 期望 2，实际 %d", probeCount(10001))
	}
}

func TestProbeState_BanThreshold(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "probe_state.json")
	os.Setenv("PROBE_STATE_PATH", path)
	defer os.Unsetenv("PROBE_STATE_PATH")

	probeMu.Lock()
	probeCounts = map[string]probeEntry{}
	probeDirty = false
	probeMu.Unlock()

	// 不同账号独立计数
	bumpProbe(20001)
	bumpProbe(20002)
	bumpProbe(20002)
	if probeCount(20001) != 1 || probeCount(20002) != 2 {
		t.Fatalf("账号计数未隔离: 20001=%d 20002=%d", probeCount(20001), probeCount(20002))
	}
	if probeCount(20002) < probeBanThreshold() {
		t.Fatalf("20002 应达封禁阈值")
	}
}

// ── AI few-shot 学习样本池（persist.go） ─────────────────

func TestRecentSamples_DedupeAndOrder(t *testing.T) {
	persistMu.Lock()
	recentSamples = nil
	persistDirty = false
	persistMu.Unlock()

	recordRecentSample("轲抈")
	recordRecentSample("偭复")
	recordRecentSample("轲抈") // 去重
	recordRecentSample("偭復仩")

	s := recentConfirmedSamples(10)
	if len(s) != 3 {
		t.Fatalf("期望去重后 3 条，实际 %d: %v", len(s), s)
	}
	// 最新在前
	if s[0] != "偭復仩" || s[2] != "轲抈" {
		t.Fatalf("顺序错误（应最新在前）: %v", s)
	}
}

func TestRecentSamples_Cap(t *testing.T) {
	persistMu.Lock()
	recentSamples = nil
	persistDirty = false
	persistMu.Unlock()

	// 超过上限
	for i := 0; i < recentSamplesMax+10; i++ {
		recordRecentSample(fmt.Sprintf("sample-%d", i))
	}
	s := recentConfirmedSamples(100)
	if len(s) != recentSamplesMax {
		t.Fatalf("期望截断到 %d 条，实际 %d", recentSamplesMax, len(s))
	}
	if s[0] != fmt.Sprintf("sample-%d", recentSamplesMax+9) {
		t.Fatalf("期望最新样本在前: %v", s[0])
	}
}

func TestRecentSamples_PersistRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "spam_model.json")
	os.Setenv("SPAM_MODEL_PATH", path)
	defer os.Unsetenv("SPAM_MODEL_PATH")

	persistMu.Lock()
	runtimeSpam = nil
	recentSamples = nil
	persistDirty = false
	persistMu.Unlock()

	recordRecentSample("轲抈")
	recordRecentSample("偭復仩")
	savePersistedModel()

	// 模拟重启
	persistMu.Lock()
	runtimeSpam = nil
	recentSamples = nil
	persistDirty = false
	persistMu.Unlock()

	loadPersistedModel()
	s := recentConfirmedSamples(10)
	if len(s) != 2 {
		t.Fatalf("重启后期望 2 条 AI 学习样本，实际 %d: %v", len(s), s)
	}
}
