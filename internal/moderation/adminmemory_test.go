package moderation

import (
	"path/filepath"
	"sync"
	"testing"
)

// ═══ 管理员投票判定长期记忆测试（08-07 用户规则：记住管理员的投票建议，以后同样直接处理） ═══
//
// 管理员一票定案（R26）后，判定持久化（spam_model.json）：
//   - 判 🚫垃圾 → 同文案以后直接封禁（handleCachedVerdict → adminVerdictOf == "spam"）
//   - 判 ✅正常 → 同文案以后直接放行（adminVerdictOf == "normal"）
// 重启恢复（loadPersistedModel）→ 记忆不丢，自我进化。

func resetAdminVerdicts() {
	adminVerdictMu.Lock()
	adminVerdicts = map[string]string{}
	adminVerdictTail = []string{}
	adminVerdictMu.Unlock()
}

func TestAdminVerdictRecordAndQuery(t *testing.T) {
	resetAdminVerdicts()
	defer resetAdminVerdicts()

	// 记录判定
	recordAdminVerdict("极品甜妹 私聊加我", "spam")
	recordAdminVerdict("周末一起爬山吗", "normal")

	if v, ok := adminVerdictOf("极品甜妹 私聊加我"); !ok || v != "spam" {
		t.Errorf("垃圾判定应可查询, got (%q,%v)", v, ok)
	}
	if v, ok := adminVerdictOf("周末一起爬山吗"); !ok || v != "normal" {
		t.Errorf("正常判定应可查询, got (%q,%v)", v, ok)
	}
	if _, ok := adminVerdictOf("没记录过的文案"); ok {
		t.Error("未记录的文案不应命中")
	}
	// 幂等：重复记录同判定不重复
	recordAdminVerdict("极品甜妹 私聊加我", "spam")
	if len(adminVerdictTail) != 2 {
		t.Errorf("重复记录不应增加条目, tail=%d", len(adminVerdictTail))
	}
	// 反方向改判：覆盖并保持单条目
	recordAdminVerdict("极品甜妹 私聊加我", "normal")
	if v, _ := adminVerdictOf("极品甜妹 私聊加我"); v != "normal" {
		t.Errorf("改判应覆盖, got %q", v)
	}
	if len(adminVerdictTail) != 2 {
		t.Errorf("改判后不应增加条目, tail=%d", len(adminVerdictTail))
	}
	// 过短文本不记
	recordAdminVerdict("一", "spam")
	if _, ok := adminVerdictOf("一"); ok {
		t.Error("过短文本不应记录")
	}
}

func TestAdminVerdictFIFOCap(t *testing.T) {
	resetAdminVerdicts()
	defer resetAdminVerdicts()

	// 灌入超过上限的条目，验证最旧被淘汰
	for i := 0; i < adminVerdictMax+20; i++ {
		recordAdminVerdict("判定文案"+string(rune('A'+i%26))+string(rune('0'+i%10)), "spam")
	}
	if len(adminVerdicts) > adminVerdictMax {
		t.Errorf("超过上限应淘汰, got %d", len(adminVerdicts))
	}
	spam, normal := adminVerdictCounts()
	if spam > adminVerdictMax {
		t.Errorf("spam 计数超上限: %d", spam)
	}
	if normal != 0 {
		t.Errorf("normal 计数应为 0, got %d", normal)
	}
}

func TestAdminVerdictPersistRoundTrip(t *testing.T) {
	resetAdminVerdicts()
	dir := t.TempDir()
	oldPath := modelPathForTest
	modelPathForTest = filepath.Join(dir, "spam_model.json")
	defer func() { modelPathForTest = oldPath; resetAdminVerdicts() }()

	// 记录判定 + 触发落盘
	recordAdminVerdict("极品甜妹 私聊加我", "spam")
	recordAdminVerdict("周末一起爬山吗", "normal")
	PersistNow()

	// 模拟重启：清空内存 + 重新加载
	resetAdminVerdicts()
	loadPersistedModel()

	// 判定恢复
	if v, ok := adminVerdictOf("极品甜妹 私聊加我"); !ok || v != "spam" {
		t.Errorf("重启后垃圾判定应恢复, got (%q,%v)", v, ok)
	}
	if v, ok := adminVerdictOf("周末一起爬山吗"); !ok || v != "normal" {
		t.Errorf("重启后正常判定应恢复, got (%q,%v)", v, ok)
	}
	// 恢复进判定缓存（同文案 O(1) 处理）
	if cat, conf, ok := verdictCacheInst.get("极品甜妹 私聊加我"); !ok || cat != "spam" || conf < 0.9 {
		t.Errorf("垃圾判定应恢复进判定缓存, got (%s,%.2f,%v)", cat, conf, ok)
	}
	if cat, conf, ok := verdictCacheInst.get("周末一起爬山吗"); !ok || cat != "normal" || conf < 0.9 {
		t.Errorf("正常判定应恢复进判定缓存, got (%s,%.2f,%v)", cat, conf, ok)
	}
	spam, normal := adminVerdictCounts()
	if spam != 1 || normal != 1 {
		t.Errorf("恢复计数应为 1/1, got %d/%d", spam, normal)
	}
}

// 投票判正常后的学习：同文案 1h 内直接放行（verdictCache normal）
func TestVoteCleanLearnsNormal(t *testing.T) {
	text := "一条被投票判正常的消息文案"
	verdictCacheInst.put(text, "normal", 0.95)
	cat, conf, ok := verdictCacheInst.get(text)
	if !ok || cat != "normal" || conf < 0.9 {
		t.Errorf("投票判正常后应缓存放行判定, got (%s,%.2f,%v)", cat, conf, ok)
	}
	// 清理（防止污染其他测试）
	verdictCacheInst.mu.Lock()
	delete(verdictCacheInst.items, text)
	verdictCacheInst.mu.Unlock()
}

// 管理员判定映射（handleCachedVerdict 的判定来源）
func TestAdminVerdictPriority(t *testing.T) {
	resetAdminVerdicts()
	defer resetAdminVerdicts()

	spamText := "管理员判过的垃圾文案"
	normalText := "管理员判过的正常文案"
	recordAdminVerdict(spamText, "spam")
	recordAdminVerdict(normalText, "normal")

	if v, ok := adminVerdictOf(spamText); !ok || v != "spam" {
		t.Errorf("spam 判定应命中, got (%q,%v)", v, ok)
	}
	if v, ok := adminVerdictOf(normalText); !ok || v != "normal" {
		t.Errorf("normal 判定应命中, got (%q,%v)", v, ok)
	}
}

// 并发安全：并发记录+查询不 panic（race 检测覆盖）
func TestAdminVerdictConcurrent(t *testing.T) {
	resetAdminVerdicts()
	defer resetAdminVerdicts()

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				text := string(rune('a'+n)) + string(rune('0'+j%10)) + "文案"
				recordAdminVerdict(text, "spam")
				adminVerdictOf(text)
			}
		}(i)
	}
	wg.Wait()
}
