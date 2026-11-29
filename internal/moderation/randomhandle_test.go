package moderation

import (
	"strings"
	"testing"
)

// ── 08-06 随机 handle 信号（中文显示名掩盖随机串的漏洞修复） ──

// 实锤案例：糖糖(@n527yiqx43sq) 发「泉水/尤物」、小李(@ht4nepyfvh) 发「泉水」全部放行——
// 中文显示名使 hasCJK=true，原有的「长串随机字母数字」检查被跳过，uScore=0。
func TestUsernameScoreRandomHandle(t *testing.T) {
	cases := []struct {
		name     string
		userName string
		wantU    int // 期望 uScore（>=35 触发 AI 信号 + isSuspicious 警告兜底）
	}{
		// 实锤垃圾号：随机 handle + 中文显示名
		{"糖糖 随机handle", "糖糖 (@n527yiqx43sq)", 35},
		{"小李 随机handle", "小李 (@ht4nepyfvh)", 35},
		{"无显示名 随机handle", "(@pu7czyk6ifx)", 35},
		// 正常用户：拼音 / 拼音+年份 / 英文词 handle → 不加分（防误杀）
		{"拼音handle", "小明 (@zhangming)", 0},
		{"拼音+年份", "小明 (@zhangming2024)", 0},
		{"英文词+数字", "老王 (@happy88)", 0},
		{"下划线拼音", "小美 (@xiao_ming_88)", 0},
		{"短handle", "阿强 (@ab12)", 0}, // <8 位
		{"无handle", "老王", 0},
		{"纯数字handle", "小刚 (@123456789)", 0}, // 全数字不判随机（isAllDigits 另计）
	}
	for _, c := range cases {
		u, reasons := usernameScore(c.userName)
		if c.wantU > 0 {
			if u < c.wantU {
				t.Errorf("%s: usernameScore(%q) = %d, want >= %d (reasons=%v)", c.name, c.userName, u, c.wantU, reasons)
			}
			found := false
			for _, r := range reasons {
				if strings.Contains(r, "随机串") {
					found = true
				}
			}
			if !found {
				t.Errorf("%s: 应含「随机串」reason, got %v", c.name, reasons)
			}
		} else {
			for _, r := range reasons {
				if strings.Contains(r, "随机串") {
					t.Errorf("%s: 不应判随机串, got %v", c.name, reasons)
				}
			}
		}
	}
}

func TestExtractHandle(t *testing.T) {
	cases := []struct{ in, want string }{
		{"糖糖 (@n527yiqx43sq)", "n527yiqx43sq"},
		{"小李 (@ht4nepyfvh)", "ht4nepyfvh"},
		{"老王", ""},
		{"(@pu7czyk6ifx)", "pu7czyk6ifx"},
		{"abc @user with space", "user"}, // 取最后一个 @
	}
	for _, c := range cases {
		if got := extractHandle(c.in); got != c.want {
			t.Errorf("extractHandle(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestIsRandomHandle(t *testing.T) {
	random := []string{"n527yiqx43sq", "ht4nepyfvh", "pu7czyk6ifx", "e6po9smnVu1", "yq_22y3uzh", "mvqwht_59tzf", "t0osn5s", "uvblrxpamrqn3830"}
	for _, h := range random {
		if !isRandomHandle(h) {
			t.Errorf("%q 应判随机", h)
		}
	}
	normal := []string{"zhangming", "zhangming2024", "happy88", "xiao_ming_88", "ab12", "wang123456", "testuser1", "coolwolfqs2024", "123456789"}
	for _, h := range normal {
		if isRandomHandle(h) {
			t.Errorf("%q 不应判随机（防误杀）", h)
		}
	}
}

// 随机 handle 信号不得进入 AI 置信度加权（08-05 规则：通用弱信号不加权，防 wangxiaoming88 误杀）
func TestRandomHandleNotBoosted(t *testing.T) {
	if b := adBoostFromReasons([]string{"用户名随机串(@handle 自动生成特征)"}); b != 0 {
		t.Errorf("随机串 reason 不应加权, got %v", b)
	}
}
