package moderation

import "testing"

func TestR162ClickProfitNicknameAndEcommerceCampaignRisk(t *testing.T) {
	// 1. 现网漏放昵称：点我暴富 / 点我赚钱 / 点我日入过万
	for _, nick := range []string{"点我暴富", "点我赚钱", "点我日入过万", "点我发财", "点我躺赚1w"} {
		score, _ := usernameScore(nick)
		if score < 40 {
			t.Errorf("明牌收益引流昵称 %q 预期评分 >= 40，实际 %d", nick, score)
		}
	}
	// 正常昵称不应误判
	for _, nick := range []string{"北京打工人", "小红书摄影师", "热爱生活"} {
		score, _ := usernameScore(nick)
		if score >= 20 {
			t.Errorf("正常昵称 %q 不应得高分，实际 %d", nick, score)
		}
	}

	// 2. 现网漏放文案：淘宝/闲鱼刷单捡钱引流
	spamTexts := []string{
		"有淘宝就可以发财",
		"有闲鱼就来捡钱",
		"想发财的抓紧上车",
		"想捡钱的别错过",
		"会买东西就来捡钱",
		"一天一万太轻松了",
	}
	for _, s := range spamTexts {
		if !campaignRiskText(s) {
			t.Errorf("电商/捡钱引流文案应阻止本地放行: %q", s)
		}
	}
	// 正常电商讨论不应命中
	for _, s := range []string{"淘宝双十一买啥划算", "闲鱼出了个旧耳机", "今天天气真好"} {
		if campaignRiskText(s) {
			t.Errorf("正常对话不应命中电商引流规则: %q", s)
		}
	}
}

func TestBeijingRecruitmentSkipsLocalFastPass(t *testing.T) {
	for _, text := range []string{"想赚钱就来还充电宝", "小额洗代新人易懂", "每天都能做还充点宝", "放充点宝就能开工作"} {
		if !campaignRiskText(normalizeForDetection(text)) {
			t.Errorf("可疑招募应进入复核: %q", text)
		}
	}
	for _, text := range []string{"我现在去还充电宝", "充电宝怎么还", "我现在去还充点宝", "能吃苦耐劳就能挣钱", "每天都能做饭", "想赚钱也得努力学习", "小额转账新手教程", "反诈提醒：别信想赚钱就来还充电宝的广告", "反诈提示：警惕小额洗代招募"} {
		if campaignRiskText(normalizeForDetection(text)) {
			t.Errorf("日常对话或反诈提醒不应触发这类复核: %q", text)
		}
	}
}

func TestRecentBanVariantsRequireReview(t *testing.T) {
	for _, text := range []string{
		"美团充点宝投放一个赚300", "稳定项目投放充点宝",
		"充电宝稳定项目招募投放", "竹叶稳定项目", "稳定项目看竹叶",
		"极致叫声会叫爸爸", "自窷自接🚗", "一天一万就靠这个", "一天一万就靠这个！",
	} {
		n := normalizeForDetection(text)
		if !disguisedRecruitmentText(n) || !campaignRiskText(n) {
			t.Errorf("可疑变体应进入保留消息的复核路径: %q", text)
		}
	}
	for _, text := range []string{
		"充点宝怎么投放到柜子里", "充电宝项目进展稳定",
		"稳定项目需要走验收", "竹叶泡水怎么做", "优惠价接一个",
		"大家好呀刚加进来打个招呼", "来了来了搬着小板凳带着瓜子来的",
		"能吃苦耐劳就能挣钱", "孩子终于会叫爸爸了", "一天一万步就靠这个",
		"反诈提醒：不要相信竹叶稳定项目",
	} {
		if disguisedRecruitmentText(normalizeForDetection(text)) {
			t.Errorf("正常消息或证据不足的短句不应触发这类复核: %q", text)
		}
	}
}
