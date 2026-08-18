package moderation

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

// ═══ 投票裁决回灌规则测试（08-09 R50 用户指令：投完票裁决结果要更新规则） ═══
//
// 投票确认（管理员一票 或 群友 3 票）后，裁决沉淀为持久化规则：
//   - 判垃圾文案（VoteSpamWords）→ 同文案后续直接封禁（不再投票）
//   - 判正常文案（VoteNormalWords）→ 同文案后续直接放行
//   - 判垃圾账号（VoteSpamUsers）→ 该账号后续任何消息直接封禁
// 判正常（改判）会撤销同文案/同账号的垃圾规则。重启恢复（spam_model.json）。

func TestVoteRulesRecordAndQuery(t *testing.T) {
	ResetVoteRulesForTest()
	defer ResetVoteRulesForTest()

	// 判垃圾文案
	recordVoteSpamWord("侑课")
	recordVoteSpamWord("洗咪咪 私聊加我")
	if !isVoteSpamWord("侑课") {
		t.Error("判垃圾文案应可查询")
	}
	if !isVoteSpamWord("洗咪咪 私聊加我") {
		t.Error("判垃圾文案应可查询")
	}
	if isVoteSpamWord("没被投过票的文案") {
		t.Error("未记录文案不应命中垃圾规则")
	}
	// 幂等：重复记录不重复
	recordVoteSpamWord("侑课")
	if len(voteSpamTail) != 2 {
		t.Errorf("重复记录不应增加条目, tail=%d", len(voteSpamTail))
	}
	// 过短文本不记
	recordVoteSpamWord("一")
	if isVoteSpamWord("一") {
		t.Error("过短文本不应记录")
	}

	// 判正常文案
	recordVoteNormalWord("周末一起爬山吗")
	if !isVoteNormalWord("周末一起爬山吗") {
		t.Error("判正常文案应可查询")
	}
	if isVoteNormalWord("侑课") {
		t.Error("垃圾文案不应命中正常规则")
	}

	// 判垃圾账号
	recordVoteSpamUser(777001)
	if !isVoteSpamUser(777001) {
		t.Error("判垃圾账号应可查询")
	}
	if isVoteSpamUser(777002) {
		t.Error("未记录账号不应命中")
	}
	// 幂等
	recordVoteSpamUser(777001)
	if len(voteUserTail) != 1 {
		t.Errorf("重复记录账号不应增加条目, tail=%d", len(voteUserTail))
	}

	// 改判（判正常撤销垃圾规则）
	removeVoteSpamWord("侑课")
	if isVoteSpamWord("侑课") {
		t.Error("撤销后垃圾文案不应再命中")
	}
	removeVoteSpamUser(777001)
	if isVoteSpamUser(777001) {
		t.Error("撤销后账号不应再命中")
	}
}

func TestVoteRulesFIFOCap(t *testing.T) {
	ResetVoteRulesForTest()
	defer ResetVoteRulesForTest()

	// 灌入超过上限的条目，验证最旧被淘汰
	for i := 0; i < voteRuleMax+20; i++ {
		recordVoteSpamWord(fmt.Sprintf("垃圾文案%06d", i))
		recordVoteSpamUser(int64(1000000 + i))
	}
	if len(voteSpamWords) > voteRuleMax {
		t.Errorf("垃圾文案超过上限应淘汰, got %d", len(voteSpamWords))
	}
	if len(voteSpamUsers) > voteRuleMax {
		t.Errorf("垃圾账号超过上限应淘汰, got %d", len(voteSpamUsers))
	}
	// 最旧的被淘汰、最新的可查
	if isVoteSpamWord("垃圾文案000000") {
		t.Error("最旧条目应被淘汰")
	}
	if !isVoteSpamWord(fmt.Sprintf("垃圾文案%06d", voteRuleMax+19)) {
		t.Error("最新条目应可查询")
	}
}

func TestVoteRulesPersistRoundTrip(t *testing.T) {
	ResetVoteRulesForTest()
	dir := t.TempDir()
	oldPath := modelPathForTest
	modelPathForTest = filepath.Join(dir, "spam_model.json")
	defer func() { modelPathForTest = oldPath; ResetVoteRulesForTest() }()

	// 记录 + 落盘
	recordVoteSpamWord("侑课")
	recordVoteNormalWord("周末一起爬山吗")
	recordVoteSpamUser(777001)
	PersistNow()

	// 模拟重启：清空内存 + 重新加载
	ResetVoteRulesForTest()
	loadPersistedModel()

	// 三类规则恢复
	if !isVoteSpamWord("侑课") {
		t.Error("重启后判垃圾文案应恢复")
	}
	if !isVoteNormalWord("周末一起爬山吗") {
		t.Error("重启后判正常文案应恢复")
	}
	if !isVoteSpamUser(777001) {
		t.Error("重启后判垃圾账号应恢复")
	}
	if isVoteSpamWord("没记录过的文案") {
		t.Error("重启后未记录文案不应命中")
	}
}

// 并发安全：并发记录+查询不 panic（race 检测覆盖）
func TestVoteRulesConcurrent(t *testing.T) {
	ResetVoteRulesForTest()
	defer ResetVoteRulesForTest()

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				text := string(rune('a'+n)) + string(rune('0'+j%10)) + "文案"
				recordVoteSpamWord(text)
				isVoteSpamWord(text)
				recordVoteSpamUser(int64(100000 + n*100 + j))
				isVoteSpamUser(int64(100000 + n*100 + j))
				recordVoteNormalWord(text + "正常")
				isVoteNormalWord(text + "正常")
			}
		}(i)
	}
	wg.Wait()
}
