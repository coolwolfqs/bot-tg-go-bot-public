package moderation

import "testing"

// 回归：个人简介广告评分（08-07 R24：简介过滤内容判断不了的垃圾号）
func TestBioScore(t *testing.T) {
	cases := []struct {
		bio      string
		minScore int
		wantHit  bool
	}{
		// 招嫖/陪聊简介 → 高分（≥75 触发投票档）
		{"可约 上门 24小时 加V", 75, true},
		{"学生妹 女大 自聊 陪聊", 75, true},
		{"约炮 裸聊 同城 面付", 75, true},
		{"可上门 空降 秒回", 75, true},
		// 08-07 实锤补词：真实招嫖简介（极品大蜜形 型）必须上 75 分
		{"甜妹 私聊 加我 t.me/xxx @yyy", 75, true},
		{"极品甜妹 看主页有惊喜", 75, true},
		{"福利姬 写真 私聊", 75, true},
		{"大蜜 可约 24小时", 75, true},
		// 08-07 R27 实锤：广州「签到」家族 20+ 号同款简介（私聊大号/课表/双向机器人）
		{"私聊大号：@example_contact_a 我的课表 @example_contact_b 双向机器人点： @example_contact_c1", 75, true},
		{"私聊大号 @xxx 课表", 75, true},
		// 08-12 R59 实锤：@example_user_01 招嫖简介（双飞/女同/性瘾/爱啪啪 + 双 t.me 链接）
		{"双飞女同姐妹😍 t.me/+exampleInviteA 性瘾孕妇爱啪啪😻 t.me/+exampleInviteB", 75, true},
		{"双飞女同姐妹😍 t.me/+exampleInviteA 性瘾孕妇爱啪啪😻 t.me/+exampleInviteB", 90, true},
		{"性瘾 爱啪啪 陪睡", 75, true},
		{"做爱 上床 卖淫 援交", 75, true},
		{"炮友 约炮 裸聊", 75, true},
		// 新词防误伤：单个中性/性取向词不上 50（需组合或联系方式才实锤）
		{"女同", 50, false},
		{"啪啪", 50, false},
		{"上床睡觉 好梦", 50, false},
		{"孕妇交流群 妈妈经验分享", 50, false},
		// 私聊大号 覆盖 私聊 不重复计分（最长词去重卫生）：大号短语本身须实锤档
		{"私聊大号：@xxx", 50, true},
		{"私聊大号：@xxx", 75, false},
		// 引流/售卖简介 → 中高分
		{"接码 卡商 TG号 出售", 50, true},
		{"免费资源 福利群 加V", 50, true},
		{"刷单 日结 佣金", 50, true},
		// 联系方式信号
		{"可约 t.me/xxx", 50, true},
		// 正常简介 → 低于 warn 档（50）不误伤
		{"", 50, false},
		{"这个人很懒，什么都没有留下", 50, false},
		{"开朗爱笑，喜欢旅行和摄影", 50, false},
		{"程序员，专注后端开发", 50, false},
		// 正常职业简介带联系方式 → 低分（不触发 warn 档 50）
		{"外贸接单 欢迎合作 微信联系", 50, false},
		{"健身教练 私教课程 电话12345678901", 50, false},
		{"摄影爱好者 约拍写真 联系", 50, false},
	}
	for _, c := range cases {
		score, reasons := bioScore(c.bio)
		if c.wantHit {
			if score < c.minScore {
				t.Errorf("bioScore(%q) = %d (want >= %d) reasons=%v", c.bio, score, c.minScore, reasons)
			}
		} else {
			if score >= c.minScore {
				t.Errorf("bioScore(%q) = %d (want < %d) 误伤 reasons=%v", c.bio, score, c.minScore, reasons)
			}
		}
	}

	// 归一化变体：简介插分隔符也要命中（可·约 → 可约）
	if score, _ := bioScore("可·约 上·门"); score < 75 {
		t.Errorf("混淆归一化后简介应命中: score=%d", score)
	}
}

// 回归：简介动作冷却（投票后 24h 内不重复触发，防死循环）
func TestBioActionCooldown(t *testing.T) {
	const uid = 987654321
	// 未标记 → 冷却不生效（可触发动作）
	if bioActionCooldownActive(uid) {
		t.Error("未标记时不应冷却")
	}
	markBioAction(uid)
	// 标记后 24h 内冷却生效
	if !bioActionCooldownActive(uid) {
		t.Error("标记后应进入冷却")
	}
	// 不同用户互不影响
	if bioActionCooldownActive(12345) {
		t.Error("不同用户不应冷却")
	}
	// 清理标记，避免影响其他测试
	bioActMu.Lock()
	delete(bioActTs, uid)
	bioActMu.Unlock()
}
