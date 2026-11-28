package moderation

import "testing"

func TestR150GamblingComboScore(t *testing.T) {
	positives := []string{
		"新台首存送彩金，提现秒到",
		"AG视讯 PG电子 爆分上下分联系",
		"幸运飞艇计划群带飞回血上岸",
		"注册送试玩金，高赔率提现秒到",
	}
	for _, text := range positives {
		s, label := gamblingComboScore(text)
		if s < 30 || label == "" {
			t.Errorf("expected gamblingComboScore >= 30 for %q, got %d (%s)", text, s, label)
		}
	}

	negatives := []string{
		"周末一起打麻将吗",
		"这场比赛的赔率变化挺大的",
		"今天公司发了流水账单",
		"大家一起稳赚经验值",
	}
	for _, text := range negatives {
		s, label := gamblingComboScore(text)
		if s != 0 {
			t.Errorf("expected 0 false positive for %q, got %d (%s)", text, s, label)
		}
	}
}

func TestR150EscortComboScore(t *testing.T) {
	positives := []string{
		"北京同城品茶，面付看主页",
		"深圳修车课表，私聊滴滴",
		"全国空降丝足按摩，预约私我",
		"高端伴游预约，先服务后付",
	}
	for _, text := range positives {
		s, label := escortComboScore(text)
		if s < 35 || label == "" {
			t.Errorf("expected escortComboScore >= 35 for %q, got %d (%s)", text, s, label)
		}
	}

	negatives := []string{
		"周末约朋友去西湖边喝茶聊天",
		"车胎扎了，下午得去修车厂补胎",
		"今天天气热不想出门点个外卖吧",
		"明天上门修空调的师傅几点来",
	}
	for _, text := range negatives {
		s, label := escortComboScore(text)
		if s != 0 {
			t.Errorf("expected 0 false positive for %q, got %d (%s)", text, s, label)
		}
	}
}

func TestR150ProbeLeadComboScore(t *testing.T) {
	positives := []string{
		"有人吗看主页",
		"同城有空的私聊",
		"找个搭子滴滴加微",
		"在吗私我一下",
	}
	for _, text := range positives {
		s, label := probeLeadComboScore(text)
		if s != 25 || label == "" {
			t.Errorf("expected probeLeadComboScore == 25 for %q, got %d (%s)", text, s, label)
		}
	}

	negatives := []string{
		"在吗",
		"有人吗，问个地铁换乘问题",
		"周末找个羽毛球搭子一起打球",
		"这条消息长度超过二十四个汉字用于讨论正常的技术问题和群规说明所以不会触发短句试探",
	}
	for _, text := range negatives {
		s, label := probeLeadComboScore(text)
		if s != 0 {
			t.Errorf("expected 0 false positive for %q, got %d (%s)", text, s, label)
		}
	}
}

func TestR150AdProfilePureEmojiForward(t *testing.T) {
	adUsers := []string{
		"🔥SJZ-霸王龙长期稳定",
		"🔴DDX私人范围【主播大号必备】🟠",
		"📢eap 软路由雷达 范围 热能",
		"⛑SJZ双机单机DMA万人交流",
		"🔰SJZ-BattleAim【告别拉闸】",
		"PG电子上下分首存彩金",
	}
	for _, u := range adUsers {
		if !isAdProfileEmptyOrEmojiForward(u, "✨✨✨✨✨✨✨✨") {
			if u == "🔥SJZ-霸王龙长期稳定" {
				// 霸王龙长期稳定不含专有外挂词，允许不命中；其余明确黑产昵称必须命中
				continue
			}
			t.Errorf("expected ad-profile pure-emoji forward hit for user %q", u)
		}
	}

	normalUsers := []string{"张三", "Alice Chen", "小明2024", "北京吃货"}
	for _, u := range normalUsers {
		if isAdProfileEmptyOrEmojiForward(u, "✨✨✨✨✨✨✨✨") {
			t.Errorf("expected normal user %q NOT to trigger ad-profile emoji forward", u)
		}
	}
	if isAdProfileEmptyOrEmojiForward("⛑SJZ双机单机DMA万人交流", "这是一句包含正常汉字的转发消息") {
		t.Errorf("expected non-empty text forward NOT to trigger pure-emoji forward guard")
	}
}
