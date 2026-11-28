package moderation

// R121 P1：投票超时兜底按票数分级 —— 确定性单测。
//
// 生产证据：432 次超时全部施加 3h hold（只有 60 次人工裁决）。R121 起按票数分三档，
// 且 voteTimeout（进程内计时）与 CleanExpiredVotes（重启兜底）**共用同一实现**
// resolveExpiredVote，本文件同时验证两档语义与两条路径的接线。

import (
	"strings"
	"testing"
	"time"

	"tg-go-bot/internal/common"
)

func TestVoteExpiryTierResolution(t *testing.T) {
	cases := []struct {
		name           string
		spam, clean    int
		wantTier       voteExpiryTier
		wantHold       time.Duration
		wantTextSubstr string
	}{
		{"零票不处罚", 0, 0, voteExpiryNoVotes, 0, "无人判定"},
		{"偏 spam 部分禁言", 2, 0, voteExpiryMostlySpam, common.VotePartialMute, "部分成员判定为垃圾"},
		{"平票不处罚", 1, 1, voteExpiryMostlyClean, 0, "多数成员判定为正常"},
		{"偏 clean 不处罚", 0, 2, voteExpiryMostlyClean, 0, "多数成员判定为正常"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tier := voteExpiryTierFor(tc.spam, tc.clean)
			if tier != tc.wantTier {
				t.Fatalf("tier=%d want %d", tier, tc.wantTier)
			}
			if hold := voteExpiryHold(tier); hold != tc.wantHold {
				t.Fatalf("hold=%s want %s", hold, tc.wantHold)
			}
			if txt := voteExpiryText(tier, "用户"); !strings.Contains(txt, tc.wantTextSubstr) {
				t.Fatalf("text=%q 缺少 %q", txt, tc.wantTextSubstr)
			}
		})
	}
	// 常量语义：部分禁言必须显著短于旧 3h 兜底。
	if common.VotePartialMute != 60*time.Minute || common.VotePartialMute >= common.VoteTimeoutMute {
		t.Fatalf("VotePartialMute=%s 应为 60m 且短于 VoteTimeoutMute=%s", common.VotePartialMute, common.VoteTimeoutMute)
	}
}

// 三档都经过共享实现 resolveExpiredVote：用注入式观察点断言"分级 + 实际施加的 hold"，
// 不依赖队列投递（确定性；hold 时长语义由 TestVoteExpiryTierResolution 覆盖）。
func TestResolveExpiredVoteTiers(t *testing.T) {
	cases := []struct {
		name        string
		spam        int
		clean       int
		wantTier    voteExpiryTier
		wantApplied time.Duration
	}{
		{"零票", 0, 0, voteExpiryNoVotes, 0},
		{"偏spam", 2, 0, voteExpiryMostlySpam, common.VotePartialMute},
		{"偏clean", 0, 2, voteExpiryMostlyClean, 0},
	}
	// 单次 setup：-count 反复运行时，每次 beginR121Test 的队列排空是主要耗时来源。
	beginR121Test(t)
	mock, bot := sharedR121Bot(t)
	for i, tc := range cases {
		i, tc := i, tc
		t.Run(tc.name, func(t *testing.T) {
			mock.resetCalls()
			chatID, userID := int64(-100880001-int64(i)), int64(880001+int64(i))
			type obs struct {
				tier    voteExpiryTier
				applied time.Duration
			}
			observed := make(chan obs, 1)
			SetVoteExpiryHookForTest(func(chatID, userID int64, tier voteExpiryTier, hold, applied time.Duration) {
				select {
				case observed <- obs{tier, applied}:
				default:
				}
			})
			t.Cleanup(func() { SetVoteExpiryHookForTest(nil) })

			resolveExpiredVote(bot, chatID, userID, "用户", 7001, tc.spam, tc.clean, testActionTrace(), "vote_timeout")

			select {
			case got := <-observed:
				if got.tier != tc.wantTier {
					t.Fatalf("tier=%d want %d", got.tier, tc.wantTier)
				}
				if got.applied != tc.wantApplied {
					t.Fatalf("实际施加 hold=%s want %s", got.applied, tc.wantApplied)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("resolveExpiredVote 未触发超时处置观察点")
			}
		})
	}
}

// 路径一：进程内计时器 voteTimeout 必须走共享实现（修复前零票也会 3h hold）。
// 用注入式观察点断言语义，不依赖队列投递/mock（确定性）。
func TestVoteTimeoutUsesSharedExpiryResolution(t *testing.T) {
	beginR121Test(t)
	_, bot := sharedR121Bot(t)
	observed := make(chan voteExpiryTier, 1)
	SetVoteExpiryHookForTest(func(chatID, userID int64, tier voteExpiryTier, hold, applied time.Duration) {
		select {
		case observed <- tier:
		default:
		}
	})
	t.Cleanup(func() { SetVoteExpiryHookForTest(nil) })

	chatID, userID := int64(-100880002), int64(880002)
	key := voteKey(chatID, userID)
	votesMu.Lock()
	votes[key] = &common.VoteState{
		ChatID: chatID, UserID: userID, UserName: "零票用户", MessageID: 7101,
		SpamVotes: map[int64]bool{}, CleanVotes: map[int64]bool{}, AdminVoters: map[int64]bool{},
		ExpiresAt: time.Now().Add(-time.Second), TickerStopCh: make(chan struct{}),
	}
	votesMu.Unlock()

	voteTimeout(bot, key)

	select {
	case tier := <-observed:
		if tier != voteExpiryNoVotes {
			t.Fatalf("零票超时应为 voteExpiryNoVotes, got %d", tier)
		}
	case <-time.After(3 * time.Second): // 安全网（同步靠上面的 hook）
		t.Fatal("voteTimeout 未调用共享的超时处置实现（修复前它会直接 3h hold）")
	}
	if _, ok := votes[key]; ok {
		t.Fatal("超时后应清理投票状态")
	}
}

// 路径二：重启兜底 CleanExpiredVotes 必须走共享实现（偏 spam → 60m 而非 3h）。
func TestCleanExpiredVotesUsesSharedExpiryResolution(t *testing.T) {
	beginR121Test(t)
	_, bot := sharedR121Bot(t)
	type obs struct {
		tier voteExpiryTier
		hold time.Duration
	}
	observed := make(chan obs, 4)
	SetVoteExpiryHookForTest(func(chatID, userID int64, tier voteExpiryTier, hold, applied time.Duration) {
		select {
		case observed <- obs{tier, hold}:
		default:
		}
	})
	t.Cleanup(func() { SetVoteExpiryHookForTest(nil) })

	chatID, userID := int64(-100880003), int64(880003)
	key := voteKey(chatID, userID)
	votesMu.Lock()
	votes[key] = &common.VoteState{
		ChatID: chatID, UserID: userID, UserName: "偏spam用户", MessageID: 7201,
		SpamVotes: map[int64]bool{880010: true, 880011: true}, CleanVotes: map[int64]bool{},
		AdminVoters: map[int64]bool{},
		ExpiresAt:   time.Now().Add(-time.Minute), TickerStopCh: make(chan struct{}),
	}
	votesMu.Unlock()

	CleanExpiredVotes(bot)

	select {
	case o := <-observed:
		if o.tier != voteExpiryMostlySpam {
			t.Fatalf("偏 spam 超时应为 voteExpiryMostlySpam, got %d", o.tier)
		}
		if o.hold != common.VotePartialMute {
			t.Fatalf("偏 spam 部分禁言应为 %s, got %s", common.VotePartialMute, o.hold)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("CleanExpiredVotes 未调用共享的超时处置实现（重启兜底不得回退旧 3h 语义）")
	}
}
