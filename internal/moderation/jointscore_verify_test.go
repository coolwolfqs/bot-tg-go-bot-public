package moderation

import "testing"

func TestNicknameScores(t *testing.T) {
	cases := []struct {
		name string
		want int // 期望分数下限
	}{
		{"糖果罐ペ 口暴 69 蛇纹 (@example_handle_4)", 90},
		{"需要学生妹找我 (@example_handle_5)", 60},
		{"老王聊生活 (@example_user_6)", 0},
		{"小69 (@xiao69)", 30}, // 69 → 30 分，不触发直拦阈值
		// 08-09 R48 招嫖账号签名词族（R40-R47 漏判账号昵称此前零计分）
		{"小涵（点简介联系）", 50},       // 点简介35+联系15
		{"崽崽🐣（兼职学妹）", 50},       // 崽崽10+兼职20+学妹20
		{"果果（单亲妈妈）", 25},        // 单亲妈妈25（人设档）
		{"亭亭（看主页）", 30},         // 08-11 R52：看主页30（补入昵称引流指令词族，与看简介同档；覆盖主页15）
		{"蛋挞 (@example_handle_8)", 0}, // 纯字母 handle 非随机串 → 0（靠简介信号，R48 B≥35 档）
		{"媛媛🐰", 0},              // 干净昵称零分（靠简介/投票档）
		{"张三聊生活", 0},            // 正常昵称零分
	}
	for _, c := range cases {
		score, reasons := usernameScore(c.name)
		if score < c.want {
			t.Errorf("%q: score=%d want>=%d (%v)", c.name, score, c.want, reasons)
		} else {
			t.Logf("%q → U=%d %v", c.name, score, reasons)
		}
	}
}
