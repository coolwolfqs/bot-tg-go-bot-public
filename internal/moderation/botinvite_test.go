package moderation

import "testing"

func TestDistinctBotMentions(t *testing.T) {
	cases := []struct {
		name string
		text string
		want int
	}{
		{"两个不同 bot", "@Dhm_8b0b555dbot @Dhm_8b1b578bot 来", 2},
		{"重复同一 bot 只算一次", "@abcbot @ABCBOT 你好", 1},
		{"单个 bot", "@omjrzcasbwlwbot", 1},
		{"普通 @ 用户不算", "@zhangsan @lisi 你好", 0},
		{"不以 bot 结尾不算", "@robot_fan @botlike", 0},
		{"超短不算", "@abot @bbot", 0},
		{"混合：2 bot + 1 普通用户", "@aaabot @bbb_bot @user 看这个", 2},
		{"无 @", "今天天气不错", 0},
		{"真实样本（多 bot 邀请刷屏）", "@Dhm_8b0b555dbot  @Dhm_8b1b578b0t  @Dhm_30b45666bot", 2},
	}
	for _, c := range cases {
		if got := distinctBotMentions(c.text); got != c.want {
			t.Errorf("%s: distinctBotMentions(%q) = %d, want %d", c.name, c.text, got, c.want)
		}
	}
}
