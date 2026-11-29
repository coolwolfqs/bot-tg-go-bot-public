package common

import "testing"

func TestInferWordlistTag(t *testing.T) {
	cases := []struct {
		pattern  string
		category string
		want     string
	}{
		{"极品甜妹", "porn", "escort"},
		{"同城上门选妃", "ad", "escort"},
		{"开元棋牌首存送彩金", "ad", "gambling"},
		{"SJZ-DMA透视自瞄软路由", "ad", "gray_market"},
		{"承兑USDT跑分", "ad", "gray_market"},
		{"看竹叶私聊滴滴", "ad", "lead"},
		{"普通未归类词条", "ad", "other"},
	}
	for _, tc := range cases {
		if got := InferWordlistTag(tc.pattern, tc.category); got != tc.want {
			t.Errorf("InferWordlistTag(%q, %q) = %q, want %q", tc.pattern, tc.category, got, tc.want)
		}
	}
}
