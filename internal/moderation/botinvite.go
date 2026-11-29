package moderation

// R133：多机器人提及（邀请刷屏）识别。
//
// 数据依据（2026-10-26~29 生产日志，见 docs/ANALYSIS-RULES-2026-10-29.md）：
//   - 797 条"仅警告"的可疑消息中，**48% 含 @xxxbot 提及**、**10% 含 ≥2 个不同 bot 账号**；
//   - 典型形态：`@Dhm_8b0b555dbot @Dhm_8b1b578…`、`@omjrzcasbwlwbot`、`@fggeiukxzrubot`；
//   - 这些消息此前只拿到 score=40/50 的"删除+警告"，账号随后往往继续发同类内容。
//
// 判据：单条消息里出现 **≥2 个不同的 `@<name>bot` 账号**。正常群聊极少在一句话里点名
// 两个不同机器人；这是机器人邀请/拉群刷屏的稳定结构特征（与具体词无关，换词不失效）。

import "strings"

// distinctBotMentions 统计文本中出现的**不同** `@xxxbot` 账号数量（大小写不敏感）。
// 只认以 "bot" 结尾的 @ 提及（Telegram 用户名规则：字母/数字/下划线，3-32 字符）。
func distinctBotMentions(text string) int {
	if !strings.Contains(text, "@") {
		return 0
	}
	seen := make(map[string]struct{}, 4)
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '@' {
			continue
		}
		j := i + 1
		var b strings.Builder
		for j < len(runes) {
			r := runes[j]
			if r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
				b.WriteRune(r)
				j++
				continue
			}
			break
		}
		name := strings.ToLower(b.String())
		// Telegram 用户名 5-32 字符；bot 账号必须以 "bot" 结尾。
		if len(name) >= 5 && strings.HasSuffix(name, "bot") {
			seen[name] = struct{}{}
		}
		i = j - 1
	}
	return len(seen)
}
