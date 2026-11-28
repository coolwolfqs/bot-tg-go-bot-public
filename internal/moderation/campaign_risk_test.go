package moderation

import (
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestCampaignRiskText(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{name: "economic recruitment", text: "来做洗钱一天争8千 @iioisl", want: true},
		{name: "high risk contact", text: "跑分项目联系我 @account", want: true},
		{name: "advertising dispatch slogan", text: "广告代发｜正规稳定｜什么都能发｜欢迎老板带量来谈 @account", want: true},
		{name: "ground promotion recruitment", text: "新地推来几个能吃苦的兄弟", want: true},
		{name: "adult broadcast", text: "快来找我呀宝贝", want: true},
		{name: "adult surprise pitch", text: "有点无聊呀找我有惊喜", want: true},
		{name: "variant full set", text: "微胖姐姐1388佺套", want: true},
		{name: "group performance pitch", text: "入裙演一会儿六张", want: true},
		{name: "collection income", text: "来做代收日赚8千", want: true},
		{name: "short slang collection", text: "小资需马子收", want: true},
		{name: "ordinary discussion", text: "大家讨论怎么预防洗钱", want: false},
		{name: "help query", text: "怎么解封", want: false},
		{name: "ordinary mention", text: "请联系管理员 @admin", want: false},
		{name: "ordinary full set materials", text: "全套复习资料打包分享", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := campaignRiskText(tc.text); got != tc.want {
				t.Fatalf("campaignRiskText(%q)=%v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

func TestCampaignRiskBlocksLocalAllow(t *testing.T) {
	msg := &tgbotapi.Message{}
	if localClearlyNormal(msg, "来做洗钱一天争8千 @iioisl", nil, 0, 0, false, 0, false, false, true, false, false) {
		t.Fatal("campaign risk message must not take the local allow path")
	}
	if !localClearlyNormal(msg, "今天晚上吃什么", nil, 0, 0, false, 0, false, false, false, false, false) {
		t.Fatal("ordinary message should remain locally allowable")
	}
}
