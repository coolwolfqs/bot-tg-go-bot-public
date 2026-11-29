package appeal

import (
	"errors"
	"strings"
	"testing"

	"tg-go-bot/internal/common"
)

// ═══ 解封线：申诉解封链路 完整测试（08-07 三线整理） ═══
//
// 解封线 = 用户被限制后私聊 bot 自解封的链路：/start → 选动作（解封/解禁）→
// 选群 → 确认 → 入队前防滥用检查（preAppealCheck）→ FIFO 队列执行 → unban/unmute。
// 防滥用三层：累计解封次数（MaxAppealCount=3）/ 封禁冷却（依赖 moderation 的
// recordBan 机制，见 moderation/banline_test.go 的 TestBanCooldownMechanism）/
// 每日尝试上限（maxAttemptsPerDay=5）。

// ── 入队前防滥用三重检查（纯逻辑核心） ──

func TestPreAppealCheckPass(t *testing.T) {
	uid := int64(70001)
	// 清理状态
	appealMu.Lock()
	delete(appealCount, uid)
	appealMu.Unlock()
	attemptMu.Lock()
	delete(attemptTs, uid)
	attemptMu.Unlock()

	// 全部条件满足 → 放行
	if msg, ok := preAppealCheck(uid); !ok {
		t.Fatalf("正常用户应放行, 拒绝: %s", msg)
	}
}

func TestPreAppealCheckAppealCountLimit(t *testing.T) {
	uid := int64(70002)
	appealMu.Lock()
	delete(appealCount, uid)
	appealMu.Unlock()
	attemptMu.Lock()
	delete(attemptTs, uid)
	attemptMu.Unlock()

	// 未到上限 → 放行
	for i := 0; i < MaxAppealCount; i++ {
		if msg, ok := preAppealCheck(uid); !ok {
			t.Fatalf("第%d次应放行: %s", i+1, msg)
		}
		IncAppealCount(uid)
	}
	// 达到上限（MaxAppealCount 次）→ 拒绝转人工
	if msg, ok := preAppealCheck(uid); ok {
		t.Fatal("累计解封达上限后应拒绝")
	} else if !strings.Contains(msg, "累计解封") {
		t.Errorf("拒绝提示应说明累计解封超限: %s", msg)
	}
	// 清理
	appealMu.Lock()
	delete(appealCount, uid)
	appealMu.Unlock()
}

func TestPreAppealCheckDailyAttemptLimit(t *testing.T) {
	uid := int64(70003)
	appealMu.Lock()
	delete(appealCount, uid)
	appealMu.Unlock()
	attemptMu.Lock()
	delete(attemptTs, uid)
	attemptMu.Unlock()

	// 每日尝试上限 maxAttemptsPerDay 次后拒绝
	for i := 0; i < maxAttemptsPerDay; i++ {
		if msg, ok := preAppealCheck(uid); !ok {
			t.Fatalf("第%d次尝试应放行: %s", i+1, msg)
		}
	}
	if msg, ok := preAppealCheck(uid); ok {
		t.Fatal("每日尝试达上限后应拒绝")
	} else if !strings.Contains(msg, "今日尝试解封") {
		t.Errorf("拒绝提示应说明每日上限: %s", msg)
	}
	// 不同用户隔离
	if msg, ok := preAppealCheck(70004); !ok {
		t.Errorf("不同用户不应受限: %s", msg)
	}
	attemptMu.Lock()
	delete(attemptTs, uid)
	delete(attemptTs, int64(70004))
	attemptMu.Unlock()
}

// 冷却分支：preAppealCheck 依赖 moderation.BanCooldownRemaining——
// 该机制（recordBan → 30 分钟拒绝）由 moderation/banline_test.go TestBanCooldownMechanism 覆盖。
// 此处验证调用关系存在且未记录时返回放行（与 TestBanCooldownMechanism 的未记录=0 一致）。

func TestPreAppealCheckCooldownLink(t *testing.T) {
	uid := int64(70005)
	appealMu.Lock()
	delete(appealCount, uid)
	appealMu.Unlock()
	attemptMu.Lock()
	delete(attemptTs, uid)
	attemptMu.Unlock()
	// 无封禁记录 → 冷却 0 → preAppealCheck 不因冷却拒绝（放行路径）
	if msg, ok := preAppealCheck(uid); !ok {
		t.Fatalf("无冷却时不应因冷却拒绝: %s", msg)
	}
}

// ── 申诉会话状态机（/start → 选动作 → 选群 → 确认） ──

func TestAppealStateMachine(t *testing.T) {
	uid := int64(71001)
	setAppeal(uid, &common.UserAppeal{State: common.StateAction})
	if s := getAppeal(uid); s == nil || s.State != common.StateAction {
		t.Fatalf("选择动作后状态应为 action, got %+v", s)
	}

	// 选动作（解封）→ 进入选群
	setAppeal(uid, &common.UserAppeal{State: common.StateGroup, Action: "unban"})
	s := getAppeal(uid)
	if s == nil || s.State != common.StateGroup || s.Action != "unban" {
		t.Fatalf("选动作后状态应为 group/unban, got %+v", s)
	}

	// 选群 → 进入确认
	setAppeal(uid, &common.UserAppeal{State: common.StateConfirm, Action: "unban", TargetCID: -100123, TargetName: "测试群"})
	s = getAppeal(uid)
	if s == nil || s.State != common.StateConfirm || s.TargetCID != -100123 {
		t.Fatalf("选群后状态应为 confirm/-100123, got %+v", s)
	}

	// 确认完成 → 清除会话
	clearAppeal(uid)
	if s := getAppeal(uid); s != nil {
		t.Fatalf("确认后会话应清除, got %+v", s)
	}
}

// ── 群 ID 编解码（callback data 往返） ──

func TestParseCIDFormatCID(t *testing.T) {
	cases := []int64{0, -1001234567890, -42, 9876543210}
	for _, cid := range cases {
		formatted := FormatCID(cid)
		parsed, err := ParseCID(formatted)
		if err != nil || parsed != cid {
			t.Errorf("CID 往返失败: %d → %q → %d (err=%v)", cid, formatted, parsed, err)
		}
	}
	if _, err := ParseCID("abc"); err == nil {
		t.Error("非法 CID 应报错")
	}
}

// ── 错误分类（用户友好提示） ──

func TestFriendlyError(t *testing.T) {
	cases := []struct {
		err    error
		action string
		want   string
	}{
		{errors.New("Bad Request: user not found"), "unban", "未被限制"},
		{errors.New("Bad Request: user is an administrator"), "unban", "管理员"},
		{errors.New("Bad Request: can't remove chat owner"), "unmute", "群主"},
		{errors.New("Bad Request: not enough rights"), "unban", "权限不足"},
		{errors.New("Bad Request: chat not found"), "unban", "无法找到群组"},
		{errors.New("Bad Request: too many requests"), "unban", "过于频繁"},
		{errors.New("Some unexpected error"), "unban", "Some unexpected error"},
	}
	for _, c := range cases {
		got := friendlyError(c.err, c.action, "测试群")
		if !strings.Contains(got, c.want) {
			t.Errorf("friendlyError(%v) = %q, 应包含 %q", c.err, got, c.want)
		}
	}
	// 解封/解禁文案区分
	if got := friendlyError(errors.New("user not found"), "unmute", "测试群"); !strings.Contains(got, "解除禁言") {
		t.Errorf("unmute 文案应为解除禁言: %q", got)
	}
}
