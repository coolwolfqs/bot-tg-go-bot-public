package moderation

import (
	"testing"

	"tg-go-bot/internal/common"
)

// ── 管理员点击投票 = 最终确认，立即执行（08-07 用户规则）──
// 管理员一票顶群友三票：点击 spam → 立即封禁；点击 clean → 立即解除禁言；
// 非管理员 / 无法验证身份（网络失败）→ 走普通计数，不影响原投票流程。

func TestAdminVoteAction(t *testing.T) {
	cases := []struct {
		name    string
		isAdmin bool
		ok      bool
		data    string
		want    int
	}{
		{"管理员点击spam → 立即封禁", true, true, "vote_spam", adminVoteActSpam},
		{"管理员点击clean → 立即解禁", true, true, "vote_clean", adminVoteActClean},
		{"普通群友点击spam → 普通计数", false, true, "vote_spam", adminVoteActNone},
		{"普通群友点击clean → 普通计数", false, true, "vote_clean", adminVoteActNone},
		{"身份验证失败(网络) → 不采纳走普通计数", true, false, "vote_spam", adminVoteActNone},
	}
	for _, c := range cases {
		if got := adminVoteAction(c.isAdmin, c.ok, c.data); got != c.want {
			t.Errorf("%s: adminVoteAction = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestIsChatAdminCacheHit(t *testing.T) {
	// 命中缓存：管理员 / 普通成员均走缓存，无需网络
	adminCacheInst.mu.Lock()
	adminCacheInst.byChat = map[int64]map[int64]bool{}
	adminCacheInst.mu.Unlock()
	adminCacheInst.setUser(100, 888, true)
	adminCacheInst.setUser(100, 999, false)
	if isAdmin, ok := isChatAdmin(nil, 100, 888); !ok || !isAdmin {
		t.Errorf("缓存命中管理员应返回 (true,true), got (%v,%v)", isAdmin, ok)
	}
	if isAdmin, ok := isChatAdmin(nil, 100, 999); !ok || isAdmin {
		t.Errorf("缓存命中普通成员应返回 (false,true), got (%v,%v)", isAdmin, ok)
	}
}

func TestFindVoteKeyByMsg(t *testing.T) {
	votesMu.Lock()
	votes["100:1"] = &common.VoteState{MessageID: 555, ChatID: 100}
	votesMu.Unlock()

	key := findVoteKeyByMsg(100, 555)
	if key != "100:1" {
		t.Errorf("findVoteKeyByMsg = %q, want 100:1", key)
	}
	if k := findVoteKeyByMsg(100, 999); k != "" {
		t.Errorf("找不到的 msgID 应返回空, got %q", k)
	}
}
