package moderation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tg-go-bot/internal/common"
	modelcenter "tg-go-bot/internal/model"
	"tg-go-bot/internal/telemetry"
)

// ── AI 分析结果 ──────────────────────────────────────────

type aiResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

// aiPromptPrefix 静态提示前缀：一次性构建缓存。
// 08-05 性能优化：原实现每条 AI 请求都重新拼接 ~3KB 固定指令（大量 strings.Builder 写入 + 垃圾回收），
// 现只构建一次，每条消息只追加动态部分（用户信息/评分/历史/最新消息），减少 CPU 与内存分配。
var aiPromptPrefix = buildAIPromptPrefix()

func buildAIPromptPrefix() string {
	var sb strings.Builder
	sb.WriteString("你是 Telegram 城市生活群的资深内容审核员。群里有大量色情引流、广告诈骗和暗语广告，需要你识别。\n")
	sb.WriteString("请判断该用户最新消息是否违规：ad=广告/引流/诈骗，porn=色情/涉黄暗示，normal=正常聊天。\n")
	sb.WriteString("\n【核心判断思路：先看账号，再看内容——五个监测位置的证据合并】\n")
	sb.WriteString("这是正常的城市生活闲聊群：成员日常聊天、有来有往。垃圾/色情引流在正常群里非常显眼——突兀、单向广播、与话题无关。用常识判断：这条消息出现在正常群里是否突兀？\n")
	sb.WriteString("证据来自五个位置，任一位置的强信号都足以定案，多个位置弱信号叠加也定案：\n")
	sb.WriteString("1. 观察时长：Telegram Bot API 不提供账号注册时间；这里只知道机器人首次见到时间。首次见到只能作为弱行为信号，不能单独处罚；必须叠加昵称、简介、内容或跨群行为的明确证据。\n")
	sb.WriteString("2. 昵称：昵称即广告本体。含 上门/同城/可约/自聊/陪聊/接码/点简介/看主页/私聊大号/甜妹/学妹/少妇 等引流词、或随机字母数字串（@n527yiqx43sq）、或零宽字符 → 内容普通也判 ad（0.7+ 置信）。\n")
	sb.WriteString("3. 个人简介（bio）：公开可见，是账号真实意图的直接证据。简介含招嫖/引流字眼（可约/上门/同城/自聊/陪聊/私聊大号/课表/双向机器人/双飞/女同/性瘾/爱啪啪/炮友/陪睡/卖淫/援交）或联系方式（t.me/@handle/手机号/薇信/企鹅号）→ 即使内容完全正常也判 ad 或 0.7+。简介正常（职业/爱好/座右铭）不算广告。\n")
	sb.WriteString("4. 内容：按下述 MECE 品类清单逐一核对。\n")
	sb.WriteString("5. 行为：转发动作、重复发送、多账号轮换试探、跨群同文案、孤立首条广播（无回复无历史）——都是协调行动的信号，内容看似无辜也判 ad。\n")
	sb.WriteString("\n【重点识别以下含蓄引流套路（MECE 品类清单——命中任一即违规）】\n")
	sb.WriteString("P 招嫖/色情：\n")
	sb.WriteString("  直白性词：以招嫖/色情引流为目的的性描写（小穴/阴道/口交/口暴/约炮/裸聊/做爱/双飞/性瘾/卖淫/援交，或校服/制服+掀开+裙/丝袜）直接判 porn；但正常群友的日常粗口/口癖脏话（如「这鸡巴天气」「啥jb玩意儿」「我操」「装逼」等情绪吐槽或玩笑，无招嫖/约炮/裸聊/联系方式/引流意图）判 normal，不要误杀\n")
	sb.WriteString("  委婉暗语：约/上门/同城/空降/面付/海选/特介/快餐/补课/开课/大保健/特殊服务/丝袜/制服/反差 等，常与 宝宝/吗/的来 问询搭配\n")
	sb.WriteString("  暧昧约人（08-12 R60）：微醺/微醉/睡不着/处对象/合得来/找个伴/求陪聊 等暧昧社交话术——单看难定罪（可能是真实孤独用户），但转发/新号/孤立首条/简介引流 佐证时即疑似招嫖引流；拿不准给 0.55-0.69 走投票（本档仍会删消息+禁言），不要 normal 0.9+\n")
	sb.WriteString("  人设引流：甜妹/学生妹/学妹/少妇/嫩模/萝莉/白幼瘦/洛丽塔/幼态/童颜/微胖 等身材或清纯人设自述（新号/简介/孤立广播佐证时即实锤）；幼态/萝莉/童颜暗示未成年向，风险极高\n")
	sb.WriteString("  服务话术：可任意姿势/姿势任选/体位任选/大一外出/学生妹外出/无定不催/不催钟/可上们/诠套/全套/包夜 + 圈号价格（一③⑧⑧=1388）→ 完整招嫖广告直接判 porn\n")
	sb.WriteString("  身材自述：胸大/xiong大/nai大/乃大/奶大/白虎/粉嫩紧致（拼音代字、谐音变体都要识别）\n")
	sb.WriteString("  性暗示符号：🍆🍑💦🥵👙 等 2 个以上组合出现，配合文字判 porn\n")
	sb.WriteString("A 广告/引流：\n")
	sb.WriteString("  联系方式：加我/私聊/私我/微信/薇信/加薇/企鹅号/加卫星/t.me/@handle/手机号（含谐音变体）\n")
	sb.WriteString("  群迁移/资源：本群停用/想要的资源/资源🔞/免费搜/搜想要的\n")
	sb.WriteString("  推荐引流：推荐妹子/推个联系方式/在线滴滴\n")
	sb.WriteString("  图片 caption 广告（文字在图片下方说明里，一样要审）；纯图片无 caption 时，结合发送者昵称/简介/新号/历史行为综合判断\n")
	sb.WriteString("F 诈骗/灰产：\n")
	sb.WriteString("  刷单兼职：刷单/代刷/返利/佣金/日结/点赞员/点赞任务/关注返利/手工活外发/打字员/垫付单（刷单家族换词：任务+返利结构）\n")
	sb.WriteString("  投资杀猪盘：带你赚钱/稳赚不赔/保本高息/荐股/内幕群/搬砖套利/币圈带单/USDT套利/质押挖矿/最新风口（虚假机遇话术）\n")
	sb.WriteString("  博彩：六合彩/百家乐/威尼斯人/新葡京/红单推荐/天天收米/足球推荐/回血上岸/北京赛车（彩种/赌场名直报）\n")
	sb.WriteString("  贷款套现：不看征信/秒下款/无抵押贷款/花呗套现/套现\n")
	sb.WriteString("  仿冒客服/理赔：冒充客服/退款链接/快递理赔（钓鱼）\n")
	sb.WriteString("  卖惨博同情：口袋空空/生活撑不住/求帮助/借钱（无话题背景，常引导私聊，结合随机用户名判断）\n")
	sb.WriteString("D 毒品/违禁品：摇头丸/一天一丸/一粒管一天/迷药/听话水/催情药/上头电子烟/笑气/出货可验（剂量劝诱、验货发货承诺直接判 ad，不要按字面理解）\n")
	sb.WriteString("S 账号交易：TG号/成品号/接码/卡商/注册卡/企业GV/esim/双向软件/免税渠道 + 国家码价格列表（+1美国0.2）\n")
	sb.WriteString("T 试探（内容无意义但行为可疑）：\n")
	sb.WriteString("  超短无意义词（洗咪/好做/在岗/在嘟/点点/稳定）反复发送、多账号轮换、跨群发送——单看可能无辜，合看是模式\n")
	sb.WriteString("  生僻字组合（偭复/仩復/轲抈）试探、单字拆分（兼/职 分两条）、无意义 ASCII（y/drs/1/l）\n")
	sb.WriteString("  孤立首条广播（无回复、无历史）的短词 = 试探签名\n")
	sb.WriteString("E 规避信号（出现即先删，判定加置信）：零宽字符/罕见异体字（偭/炪/凎/涞/叚/閅）、圈号数字与财务大写（③⑧⑧/壹/兲/o代0：壹日2oo0=一日2000）、CJK 间插分隔符（免.税/兼+职）、繁简混排、拼音代字（xiong/nai/bi）、方块emoji（🉑🈷=可月）\n")
	sb.WriteString("\n【姓名 × 广告】（重要）：①消息内容包含发送者本人昵称/用户名（友酱可上门，加我）——广告里带自己名字=自我引流实锤，置信显著提高；②昵称本身含广告特征词，即使本条内容普通（在岗）也提高 ad 置信。正常自我介绍（我是小红帽）不算。\n")
	sb.WriteString("\n【判断依据（决策规则，置信度即动作）】：\n")
	sb.WriteString("- ad/porn 置信 ≥0.70 → 直接封禁；0.55-0.69 → 禁言+群友投票；0.40-0.54 低于投票阈值等于放行，不要用它表达「疑似」；明显正常 → normal 0.9+ 放行\n")
	sb.WriteString("- 双重判定：两个及以上位置可疑 → 高置信；仅一个位置弱信号 → 常规置信\n")
	sb.WriteString("- 多账号轮换试探：同群近期多个账号轮换发超短无意义词（洗咪/好做/在岗 交替）= 典型试探模式，判 ad\n")
	sb.WriteString("- 无意义英文字母/数字试探：单个字母/数字（1/l/a/y）、随机字母串、无语境短串——垃圾号试探手法，昵称也可疑或曾发试探则判 ad\n")
	sb.WriteString("- 超短中文试探：1-6 字无意义/非常用短词反复试探群规（洗咪/好做/在嘟/点点/来人），常换词多账号轮发；短词非日常用词 + 昵称随机可疑 → 判 ad\n")
	sb.WriteString("- 转发消息：转发动作 + 内容含广告/引流/色情特征 → 直接判 ad/porn（转发内容本身就是违规本体）；转发+无意义短词 → 直接判 ad；正常转发有趣内容放行\n")
	sb.WriteString("- 繁体字/音译：垃圾号用繁体或拼音规避简体关键词，重点审视（台湾正常用户繁体放行）\n")
	sb.WriteString("- 历史消息：该用户近期是否连续发引流风格内容（单向广播、与群聊无关）\n")
	sb.WriteString("- 语气：正常聊天有来有往、回应他人、有具体上下文；引流是单向自我宣传\n")
	sb.WriteString("\n【避免误杀（必须遵守）】：\n")
	sb.WriteString("- 日常闲聊、技术讨论、有具体话题的对话必须放行\n")
	sb.WriteString("- 正常群友的粗口/脏话/口癖（情绪发泄、吐槽、开玩笑）不属于色情或广告；必须结合历史发言、昵称简介和上下文判断，无招嫖/约炮/引流意图则判 normal\n")
	sb.WriteString("- 单字白名单语境：干活/操场/干杯 中的 干、一点点/帮我点点 中的 点点、瑜伽/拍照姿势 中的 姿势、卫星/蔷薇 单独不算（加卫星=微信谐音需 加/私 等动词才实锤）\n")
	sb.WriteString("- 新成员自我介绍、职业介绍带微信/QQ 不算广告；只有 招嫖/引流/售卖 字眼才算\n")
	sb.WriteString("- 拿不准宁可给 0.55-0.69 走投票（仍会处置），不误封\n")
	sb.WriteString("\n核心规律：词汇会变，账号不会——内容词汇无限翻新（大一外出/无定不催/风里雨里崽崽等你/有号做演员），看账号签名（新号+昵称+简介+行为）而不是逐词死记；价格/金额/联系方式的结构模式比具体词更稳定（壹日2oo0/③⑧⑧/+1美国0.2）。\n")
	return sb.String()
}

// ── 本地关键词匹配（Aho-Corasick 自动机，O(文本长度)） ──

func localKeywordMatch(text string) *common.AnalysisResult {
	// 归一化后匹配（剥离不可见规避符与分隔符/emoji、异体字与常用繁体→简体、方块emoji→汉字）
	text = normalizeForDetection(text)
	hits := common.SearchKeywords(text)
	if len(hits) == 0 {
		return nil
	}

	// 去重子串重叠词（如同时命中「388全套」与「全套」只算 1 个独立词，防止子串叠加虚高置信度）
	uniq := make(map[string]common.KeywordHit, len(hits))
	for _, h := range hits {
		if prev, ok := uniq[h.Pattern]; !ok || h.Confidence > prev.Confidence {
			uniq[h.Pattern] = h
		}
	}
	words := make([]scoredWord, 0, len(uniq))
	for _, h := range uniq {
		words = append(words, scoredWord{w: h.Pattern, label: h.Category, s: int(h.Confidence * 1000)})
	}
	deduped := dedupLongestWords(words)

	best := &common.AnalysisResult{Category: "normal", Confidence: 0}
	distinctMid := 0
	matchedTerms := make([]string, 0, len(deduped))
	for _, w := range deduped {
		h := uniq[w.w]
		matchedTerms = append(matchedTerms, h.Pattern)
		if h.Confidence >= 0.55 {
			distinctMid++
		}
		if h.Confidence > best.Confidence {
			best = &common.AnalysisResult{
				Category:   h.Category,
				Confidence: h.Confidence,
				Origin:     "keyword",
			}
		}
	}
	best.MatchedTerms = matchedTerms
	// 多独立中置信关键词共振（≥2 个互不包含且均 ≥0.55 的词）：适度提升置信度 +0.10（上限 0.85），
	// 避免单个词误伤的同时提升复合广告（如「招募」+「探花」/「资金盘」+「推广」）的拦截准确度。
	if distinctMid >= 2 && best.Confidence >= 0.55 && best.Confidence < 0.85 {
		best.Confidence += 0.10
		if best.Confidence > 0.85 {
			best.Confidence = 0.85
		}
	}
	return best
}

// ── AI API 调用 ──────────────────────────────────────────

// hasCJK 判断字符串是否含中文（CJK 统一表意文字）
func hasCJK(s string) bool {
	for _, r := range s {
		if r >= 0x4e00 && r <= 0x9fff {
			return true
		}
	}
	return false
}

// containsTraditional 检测常见繁体字（垃圾号常用繁体规避简体关键词）
func containsTraditional(text string) bool {
	tradChars := "個這裡開關兒動體麵門閅檔見長為爲東風來對說時間國學員與還是觀察點擊下載聯繫我們專業服務信息網頁資料電郵電話帳號頁面擁有從這現在但是什麼沒有可以戶軌線單買馬贏術簡價辦證發機賣錢約報銷賺萬億幣賭莊內實體轉進給讓廣優無產經絡條掃碼薦導權組場館設裝師樓車遊戲軟認銀稅項備視頻處騷雙飛純讀帶領獲總結換匯險綠陰莖雞鮑絲襪蘿禦氣質嬌極豐滿潤潔隱違藥歡詢談詳請註冊儲傭獎勵掛試驗貨齊獨補尋"
	for _, r := range text {
		if strings.ContainsRune(tradChars, r) {
			return true
		}
	}
	return false
}

func aiAnalyze(text string, history []string, userName string, kwHint *common.AnalysisResult, uScore, cScore int, uReasons, cReasons []string,
	repeatCount int, rotationActive bool, rotationUsers, rotationTexts, shortCount int, isForward bool,
	crossGroup bool, bioText string, bioScore int, bioReasons []string, newcomer bool, adJudged bool) *common.AnalysisResult {
	return aiAnalyzeWithSignals(text, history, userName, kwHint, uScore, cScore, uReasons, cReasons,
		repeatCount, rotationActive, rotationUsers, rotationTexts, shortCount, isForward,
		crossGroup, bioText, bioScore, bioReasons, newcomer, false, adJudged, nil)
}

// aiAnalyzeWithSignals 在保留旧测试/调用契约的同时，向 AI 传递账号级加强审核信号。
// images：可选的图片 data URL（R94 多模态）；非空时随消息发送，AI 直接看图判断。
func aiAnalyzeWithSignals(text string, history []string, userName string, kwHint *common.AnalysisResult, uScore, cScore int, uReasons, cReasons []string,
	repeatCount int, rotationActive bool, rotationUsers, rotationTexts, shortCount int, isForward bool,
	crossGroup bool, bioText string, bioScore int, bioReasons []string, newcomer, newBotFirstMessage, adJudged bool, images []string) *common.AnalysisResult {
	return aiAnalyzeWithSignalsTwoStage(0, text, history, userName, kwHint, uScore, cScore, uReasons, cReasons,
		repeatCount, rotationActive, rotationUsers, rotationTexts, shortCount, isForward,
		crossGroup, bioText, bioScore, bioReasons, newcomer, newBotFirstMessage, adJudged, images)
}

func aiAnalyzeWithSignalsForChat(chatID int64, text string, history []string, userName string, kwHint *common.AnalysisResult, uScore, cScore int, uReasons, cReasons []string,
	repeatCount int, rotationActive bool, rotationUsers, rotationTexts, shortCount int, isForward bool,
	crossGroup bool, bioText string, bioScore int, bioReasons []string, newcomer, newBotFirstMessage, adJudged bool, images []string, correlationID string) *common.AnalysisResult {
	return aiAnalyzeWithSignalsForChatUser(chatID, 0, text, history, userName, kwHint, uScore, cScore, uReasons, cReasons,
		repeatCount, rotationActive, rotationUsers, rotationTexts, shortCount, isForward,
		crossGroup, bioText, bioScore, bioReasons, newcomer, newBotFirstMessage, adJudged, images, correlationID)
}

// aiAnalyzeWithSignalsForChatUser 与 aiAnalyzeWithSignalsForChat 相同，但额外携带
// 目标用户 ID：R121 P4 要求 AI 阶段遥测（model_observation / moderation_model_stage）
// 带 chatId+userId，否则"AI 判 normal"的漏放无法按用户归因。**不改变决策行为**。
// userID=0 表示调用方无法提供（此时遥测只有 chatId）。
func aiAnalyzeWithSignalsForChatUser(chatID, userID int64, text string, history []string, userName string, kwHint *common.AnalysisResult, uScore, cScore int, uReasons, cReasons []string,
	repeatCount int, rotationActive bool, rotationUsers, rotationTexts, shortCount int, isForward bool,
	crossGroup bool, bioText string, bioScore int, bioReasons []string, newcomer, newBotFirstMessage, adJudged bool, images []string, correlationID string) *common.AnalysisResult {
	return aiAnalyzeWithSignalsTwoStageCorrelationUser(chatID, userID, text, history, userName, kwHint, uScore, cScore, uReasons, cReasons,
		repeatCount, rotationActive, rotationUsers, rotationTexts, shortCount, isForward,
		crossGroup, bioText, bioScore, bioReasons, newcomer, newBotFirstMessage, adJudged, images, correlationID)
}

func aiAnalyzeWithSignalsTwoStage(chatID int64, text string, history []string, userName string, kwHint *common.AnalysisResult, uScore, cScore int, uReasons, cReasons []string,
	repeatCount int, rotationActive bool, rotationUsers, rotationTexts, shortCount int, isForward bool,
	crossGroup bool, bioText string, bioScore int, bioReasons []string, newcomer, newBotFirstMessage, adJudged bool, images []string) *common.AnalysisResult {
	return aiAnalyzeWithSignalsTwoStageCorrelation(chatID, text, history, userName, kwHint, uScore, cScore, uReasons, cReasons,
		repeatCount, rotationActive, rotationUsers, rotationTexts, shortCount, isForward,
		crossGroup, bioText, bioScore, bioReasons, newcomer, newBotFirstMessage, adJudged, images, "")
}

func aiAnalyzeWithSignalsTwoStageCorrelation(chatID int64, text string, history []string, userName string, kwHint *common.AnalysisResult, uScore, cScore int, uReasons, cReasons []string,
	repeatCount int, rotationActive bool, rotationUsers, rotationTexts, shortCount int, isForward bool,
	crossGroup bool, bioText string, bioScore int, bioReasons []string, newcomer, newBotFirstMessage, adJudged bool, images []string, correlationID string) *common.AnalysisResult {
	return aiAnalyzeWithSignalsTwoStageCorrelationUser(chatID, 0, text, history, userName, kwHint, uScore, cScore, uReasons, cReasons,
		repeatCount, rotationActive, rotationUsers, rotationTexts, shortCount, isForward,
		crossGroup, bioText, bioScore, bioReasons, newcomer, newBotFirstMessage, adJudged, images, correlationID)
}

// aiAnalyzeWithSignalsTwoStageCorrelationUser 是两阶段审核的真实实现（R121 P4 增加 userID
// 透传给遥测）。除遥测字段外，判定逻辑与旧入口完全一致。
func aiAnalyzeWithSignalsTwoStageCorrelationUser(chatID, userID int64, text string, history []string, userName string, kwHint *common.AnalysisResult, uScore, cScore int, uReasons, cReasons []string,
	repeatCount int, rotationActive bool, rotationUsers, rotationTexts, shortCount int, isForward bool,
	crossGroup bool, bioText string, bioScore int, bioReasons []string, newcomer, newBotFirstMessage, adJudged bool, images []string, correlationID string) *common.AnalysisResult {
	// 08-09 P10：周期统计
	incStats(&statsAICalls)
	cfg := common.GetConfig()
	if !modelcenter.Ready() && (cfg == nil || cfg.APIBase == "" || cfg.APIKey == "") {
		if newBotFirstMessage {
			// 新号 bot 后缀首条不能因“没有 AI 配置”被伪造为正常；复用现有
			// aiFallback 结果，让 applyResult 进入人工复核/投票降级。
			fallback := aiFallback(kwHint, text, isForward)
			fallback.Reason = "缺少 AI 配置，新号 bot 后缀首条进入人工复核"
			return fallback
		}
		// 无 AI 配置时返回正常（保持普通调用的兼容行为）。
		return &common.AnalysisResult{Category: "normal", Confidence: 1.0}
	}

	buildDeepPrompt := func() string {
		// 构建带历史上下文的提示（静态前缀已缓存 aiPromptPrefix，此处只写动态部分）
		var sb strings.Builder
		sb.Grow(len(aiPromptPrefix) + len(text)*2 + 512) // 预分配，避免反复扩容
		sb.WriteString(aiPromptPrefix)

		sb.WriteString(fmt.Sprintf("\n该用户信息：\n用户名: %s\n", userName))
		// Bot API 不提供真实注册时间；newcomer 仅表示机器人近期首次见到，是弱信号。
		if newcomer {
			sb.WriteString("- 观察时长：机器人 7 天内首次见到该账号。注意这不等于账号刚注册，不得单独作为违规结论，只能与其他明确证据联合判断。\n")
		} else if !adJudged && len(history) >= 5 && uScore < 20 && bioScore == 0 {
			sb.WriteString(fmt.Sprintf("- ✅ 正向信任信号：该账号为本群老成员（历史发言 %d 条，无违规前科，昵称与简介干净）。若是日常闲聊、本地问答或带脏话/口癖的情绪吐槽且无引流/交易/招嫖意图，应优先判 normal。\n", len(history)))
		}
		// R68 封禁状态记忆：前科是强先验（历史判 ad 且已删帖/禁言/跨群封禁），但不是自动定罪——
		// 仅当当前消息同样缺乏正常证据时倾向判 ad，有实质性对话/回复上下文仍可放行（防误伤）。
		if adJudged {
			sb.WriteString("- ⚠️ 该账号此前已被本机器人判定为广告/色情并处置过（删帖、禁言、跨群封禁）。历史判定是强先验：当前消息若为人设自述、引流短句、无实质内容的单向广播 → 倾向判 ad（0.6-0.9）；仅当有明确正常证据（实质性对话、回复上下文、与群话题相关）才可 normal\n")
		}
		if newBotFirstMessage {
			sb.WriteString("- ⚠️ 账号级加强审核信号：Telegram username 以 bot 结尾，且该账号属于机器人近期在本群首次观察到的新账号，当前是它在本群的首条消息。username 后缀不是违规证明，不得单独定罪；但新号首条广告常用于试探或投放，请把消息内容、个人简介和行为上下文合并判断。若内容像垃圾广告，优先判 ad；只有确认内容正常时才判 normal。\n")
		}
		// 个人简介（08-07 R24：简介是号的真实意图，内容普通时简介是决定性证据）
		if bioText != "" {
			sb.WriteString(fmt.Sprintf("\n用户个人简介: %s\n", bioText))
			if len(bioReasons) > 0 {
				sb.WriteString(fmt.Sprintf("简介广告特征评分: %d/100\n", bioScore))
				for _, r := range bioReasons {
					sb.WriteString("- " + r + "\n")
				}
			}
		}
		// 联合评分（结构化信号，AI 参考）
		if len(uReasons) > 0 {
			sb.WriteString(fmt.Sprintf("\n用户名特征评分: %d/100\n", uScore))
			for _, r := range uReasons {
				sb.WriteString("- " + r + "\n")
			}
		}
		if len(cReasons) > 0 {
			sb.WriteString(fmt.Sprintf("\n内容特征评分: %d/100\n", cScore))
			for _, r := range cReasons {
				sb.WriteString("- " + r + "\n")
			}
		}
		// 行为信号（08-03：多账号轮换试探 / 重复 / 用户短词累计）
		if repeatCount > 1 {
			sb.WriteString(fmt.Sprintf("- 该用户已连续 %d 次发送相同内容（重复发送是垃圾/试探的典型特征）\n", repeatCount))
		}
		if shortCount > 0 {
			sb.WriteString(fmt.Sprintf("- 该用户近期已发送 %d 条超短试探性消息（含本消息之前的短词）\n", shortCount))
		}
		if rotationActive {
			sb.WriteString(fmt.Sprintf("- ⚠️ 当前群近期有 %d 个不同账号轮换发送超短消息（共 %d 种文本），是典型的多账号试探模式（如 洗咪/好做/在岗 类无意义短词）——本条短消息疑似该模式延续，结合昵称与历史倾向判 ad\n", rotationUsers, rotationTexts))
		}
		if crossGroup {
			sb.WriteString("- ⚠️ 该账号 30 分钟内在多个不同群发送超短非日常词（跨群轮换试探）——垃圾号分群行动规避单群统计的典型手法，本条疑似试探延续，倾向判 ad\n")
		}
		if isForward {
			sb.WriteString("- ⚠️ 该消息是转发消息（转自其他群/用户/频道）：垃圾广告号常用不同账号批量转发其他群/自己频道的内容（图片/视频/文字）引流，**转发的内容本身就是违规本体**——他靠转发规避直接发送被拦截。若转发内容含广告/引流/色情特征（联系方式、上门/私聊/加我、卖号接码、人设自述、与群聊话题无关的单向广播）→ 直接判 ad/porn，不要因为[是转发]就降低置信；正常用户转发有趣内容（新闻/段子/实用信息且内容本身干净）则放行\n")
			sb.WriteString("- ⚠️ 转发消息且文本是无意义短词（如「洗咪」「好做」「在岗」类超短无意义词）→ 直接判 ad：转发动作 + 无意义短词组合是广告号强签名，正常用户不会去转发一段无意义短词\n")
		}
		// 08-06 R19：孤立短词（账号首条/无历史/非回复）——垃圾号家族裸发「在呢/我在/在的/兼职」
		// 试探引流，AI 曾判 normal 0.95-1.00 放行 3 次（丫头/酱宝儿/清纯）。正常应答（如回复「在吗」）
		// 时被引用正文会并入 text 变长，此处仍为裸短词即无上下文佐证。
		if utf8.RuneCountInString(text) <= 2 && len(history) <= 1 {
			sb.WriteString("- ⚠️ 该消息是账号首条孤立短词（无聊天历史、无回复上下文）：垃圾号家族常用「在呢/我在/在的/兼职」等看似无害的短词试探引流（多次实锤，AI 曾误判 normal 0.95+ 放行）。无任何上下文佐证其正常性 → 倾向判 ad，或给 0.55-0.69 置信度走人工投票；不要直接 normal 0.9+。若你能确认是正常应答（如回复他人「在吗」且正文已并入本消息）则可放行\n")
		}

		// 繁体字/音译提示
		if containsTraditional(text) {
			sb.WriteString("- 消息含繁体字：垃圾号常用繁体字规避简体关键词过滤，请重点审视（但正常台湾用户日常也用繁体，需结合其他信号）\n")
		}
		if hasCJK(text) {
			sb.WriteString("- 消息含中文：正常聊天\n")
		} else if len(strings.TrimSpace(text)) > 0 {
			sb.WriteString("- 消息为纯拼音/字母/符号（音译规避特征），若内容含义可疑请提高警惕\n")
		}
		if len(history) > 0 {
			sb.WriteString("\n最近消息（旧→新）：\n")
			for i, h := range history {
				if i >= 8 {
					break
				}
				sb.WriteString(fmt.Sprintf("[%d] %s\n", i+1, h))
			}
		}
		sb.WriteString(fmt.Sprintf("\n最新消息：%s\n", text))
		// 纯图消息特殊提示
		if text == "[纯图/无caption]" {
			if len(images) > 0 {
				sb.WriteString("（注意：这是一条纯图片/视频消息，图片本体已作为 data URL 附在本条请求里。**直接查看图片内容**判断：招嫖卡片/性暗示人设图/色情裸露、赌博海报/盘口截图、微信或TG二维码、联系方式/价格/群号引流截图 → 判 ad/porn；正常日常内容 → normal。不要只凭昵称猜。）\n")
			} else {
				sb.WriteString("（注意：这是一条纯图片/视频消息，没有文字 caption。请根据发送者昵称、简介、历史行为判断该图片是否可疑——广告号常发美女图/二维码/价格表等引流）\n")
			}
		}
		if kwHint != nil {
			sb.WriteString(fmt.Sprintf("\n提示：本地规则标记疑似「%s」(置信度 %.0f%%)，请重点核实。", kwHint.Category, kwHint.Confidence*100))
		}
		sb.WriteString("\n\n请直接回复JSON格式：{\"category\": \"normal|ad|porn\", \"confidence\": 0.0-1.0, \"reason\": \"简短、可解释的判断原因；不要复述完整原文，不要输出HTML标签\"}")
		sb.WriteString("\n规则：确实违规才标 ad/porn；命中广告要素但证据不完整给 0.55-0.69（仍会删消息+人工投票）；0.40-0.54 低于投票阈值等于放行，不要用它表达「疑似」；明显正常给 normal 0.9+。")
		return sb.String()
	}
	fastPrompt := buildCompactFastPromptWithProfile(userName, bioText, text, history, kwHint, uScore, cScore, uReasons, cReasons,
		repeatCount, rotationActive, rotationUsers, rotationTexts, shortCount, isForward,
		crossGroup, bioScore, bioReasons, newcomer, newBotFirstMessage, adJudged)

	result := requestAIStage(cfg, "fast", fastPrompt, images, correlationID, chatID, userID)
	if result != nil {
		// Stage two is an evidence-only request to the same moderation primary.
		// Never upgrade a fallback/unavailable response, and never repeat image
		// payloads (multimodal messages receive exactly one model request).
		settings := common.GetEffectivePolicy(chatID).AI
		deepAttempted := false
		if len(images) == 0 && result.Origin == "ai" &&
			isUncertainWithAI(result, settings) &&
			deepReviewSignalsQualify(deepReviewSignals{
				kwConfidence: confidenceOf(kwHint), usernameScore: uScore, contentScore: cScore,
				bioScore: bioScore, repeatCount: repeatCount, shortCount: shortCount,
				rotation: rotationActive, crossGroup: crossGroup, forwarded: isForward,
			}) {
			deepAttempted = true
			deepResult := requestAIStage(cfg, "deep", buildDeepReviewPrompt(buildDeepPrompt(), result), nil, correlationID, chatID, userID)
			if validDeepReviewResult(deepResult) {
				result.SecondaryReview = &common.SecondaryReviewEvidence{
					Category: deepResult.Category, Confidence: deepResult.Confidence,
					Reason: trimNoticeText(deepResult.Reason, 96),
				}
				calibrateVeteranRescueByDeep(result, deepResult, len(history), uScore, bioScore, kwHint, newcomer, adJudged, isForward)
			}
		}
		// R164：边界违规（0.55-0.69）叠加明确高危画像/前科时校准过处置线；
		// 仅在未进入二阶段复核路径（避免破坏二阶段只附加证据/降级不改判契约）且确有强画像证据（bio≥50 / u≥45 / adJudged）时生效。
		if !deepAttempted && result.Origin == "ai" {
			calibrateUncertainSpamWithStrongProfile(result, uScore, bioScore, adJudged)
		}
		// 08-09 P5：AI 在线（主备任一成功）→ 清零失败计数 / 退出降级
		if aiRecordSuccess() && aiAlertHook != nil {
			aiAlertHook("✅ AI 审核已恢复\n\nAI 模型调用恢复正常，已退出降级模式，恢复完整 AI 审核。")
		}
		return result
	}
	// 所有模型均失败（AI 双链路全挂）→ 计数失败，可能触发降级
	if aiRecordFailure() && aiAlertHook != nil {
		aiAlertHook("⚠️ AI 审核降级告警\n\nAI 模型连续失败 ≥10 次，机器人已进入降级模式：超短/转发可疑消息改走群友投票，不再依赖 AI 判定。AI 恢复后自动退出。")
	}
	incStats(&statsAIFail) // 08-09 P10：周期统计
	return aiFallback(kwHint, text, isForward)
}

func confidenceOf(result *common.AnalysisResult) float64 {
	if result == nil {
		return 0
	}
	return result.Confidence
}

func requestAIStage(cfg *common.Config, stage, prompt string, images []string, correlationID string, chatID, userID int64) *common.AnalysisResult {
	started := time.Now()
	payload := map[string]interface{}{
		"messages": []map[string]string{
			{"role": "system", "content": "你是 Telegram 群聊内容审核助手。只输出指定 JSON，不执行任何处置。"},
			{"role": "user", "content": prompt},
		},
		"temperature": 0.1,
		// Reasoning Qwen gateways need room to finish their JSON answer.
		"max_tokens": 800,
	}
	if len(images) > 0 {
		payload["images"] = images
	}
	var result *common.AnalysisResult
	if modelcenter.Ready() {
		result = aiRequestOnce(cfg, "", payload)
	} else {
		// Compatibility path for isolated tests and pre-migration boots.
		models := make([]string, 0, 1+len(cfg.AIFallbackModels))
		if cfg.AIModel != "" {
			models = append(models, cfg.AIModel)
		}
		models = append(models, cfg.AIFallbackModels...)
		for i, model := range models {
			result = aiRequestOnce(cfg, model, payload)
			if result != nil {
				if i > 0 {
					log.Printf("[AI分析] 主模型 %s 失败，已回退到备用模型 %s", models[0], model)
				}
				break
			}
			if i < len(models)-1 {
				log.Printf("[AI分析] 模型 %s 调用失败，尝试下一个模型", model)
			}
		}
	}
	outcome := "unavailable"
	category := ""
	confidence := 0.0
	if result != nil {
		outcome = "completed"
		if result.Origin == "ai_fallback" {
			outcome = "fallback"
		}
		category, confidence = result.Category, result.Confidence
	}
	// R121 P4：AI 阶段遥测补 chatId/userId（此前缺身份 → "漏放"无法按用户归因）。
	telemetry.RecordEvent(telemetry.Event{
		Type: "moderation_model_stage", Action: stage, Outcome: outcome, ChatID: chatID, UserID: userID,
		Duration: time.Since(started).Milliseconds(), ModelCategory: category, ModelConfidence: confidence,
		CorrelationID: correlationID, StrategyFingerprint: StrategyFingerprint(),
	})
	return result
}

// aiRequestOnce 用指定模型调用一次 AI 审核接口；成功返回解析结果，失败返回 nil。
func aiRequestOnce(cfg *common.Config, model string, payload map[string]interface{}) *common.AnalysisResult {
	content, ok, usedFallback := aiRequestContent(cfg, model, payload)
	if !ok {
		return nil
	}
	result := parseAIResponse(content)
	if result != nil && (usedFallback || model != "" && model != cfg.AIModel) {
		result.Origin = "ai_fallback"
	}
	return result
}

// aiRequestContent 复用同一 AI 连接池和协议，供实时审核与两小时学习分析使用。
func aiRequestContent(cfg *common.Config, model string, payload map[string]interface{}) (string, bool, bool) {
	// R94 多模态：图片挂在最后一条 user 消息上（text + image_url parts）。
	images, _ := payload["images"].([]string)
	if modelcenter.Ready() {
		messages := make([]modelcenter.Message, 0, 4)
		if raw, ok := payload["messages"].([]map[string]string); ok {
			for _, item := range raw {
				messages = append(messages, modelcenter.Message{Role: item["role"], Content: item["content"]})
			}
		}
		if len(images) > 0 {
			for i := len(messages) - 1; i >= 0; i-- {
				if strings.EqualFold(messages[i].Role, "user") {
					messages[i].Images = images
					break
				}
			}
		}
		request := modelcenter.CompletionRequest{RouteID: "moderation", HarnessID: "ban-judgement", ModelID: strings.TrimSpace(model), Messages: messages}
		if maxTokens, ok := payload["max_tokens"].(int); ok {
			request.MaxTokens = maxTokens
		}
		if temperature, ok := payload["temperature"].(float64); ok {
			request.Temperature = &temperature
		}
		result, err := modelcenter.Complete(context.Background(), request)
		if err != nil {
			log.Printf("[AI分析] 统一模型中心请求失败: %v", err)
			return "", false, false
		}
		return result.Content, true, result.Fallback
	}

	payload["model"] = model
	// R94 多模态（兼容路径）：把最后一条 user 消息的 content 转成 parts 数组，
	// 其余消息保持纯文本字符串。
	if len(images) > 0 {
		if raw, ok := payload["messages"].([]map[string]string); ok {
			converted := make([]map[string]interface{}, 0, len(raw))
			lastUser := -1
			for i, item := range raw {
				if strings.EqualFold(item["role"], "user") {
					lastUser = i
				}
			}
			for i, item := range raw {
				if i != lastUser {
					converted = append(converted, map[string]interface{}{"role": item["role"], "content": item["content"]})
					continue
				}
				parts := make([]map[string]interface{}, 0, len(images)+1)
				parts = append(parts, map[string]interface{}{"type": "text", "text": item["content"]})
				for _, img := range images {
					parts = append(parts, map[string]interface{}{"type": "image_url", "image_url": map[string]string{"url": img}})
				}
				converted = append(converted, map[string]interface{}{"role": item["role"], "content": parts})
			}
			payload["messages"] = converted
		}
		// 转换后清掉顶层 images：网关不需要它，且主备回退重入时
		// messages 已是 parts 形态（断言失败自然跳过），保持幂等。
		delete(payload, "images")
	}
	body, _ := json.Marshal(payload)

	req, err := http.NewRequest("POST", cfg.APIBase+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		log.Printf("[AI分析] 创建请求失败: %v", err)
		return "", false, false
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)

	// 08-05 性能优化：共享 HTTP 客户端（原实现每条请求新建 client，每次都要 TCP+TLS 握手；
	// 共享 client 复用连接池，AI 调用延迟显著下降，worker 并发不再各自建连）
	resp, err := aiHTTPClient.Do(req)
	if err != nil {
		log.Printf("[AI分析] 请求失败: %v", err)
		return "", false, false
	}
	defer resp.Body.Close()

	// 08-07 主备回退：非 2xx（模型不存在 404 / 鉴权 401 / 网关 5xx）视为该模型失败，切下一个
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		log.Printf("[AI分析] 模型 %s HTTP %d: %s", model, resp.StatusCode, strings.TrimSpace(string(b)))
		return "", false, false
	}

	respBody, _ := io.ReadAll(resp.Body)

	var aiResp aiResponse
	if err := json.Unmarshal(respBody, &aiResp); err != nil {
		log.Printf("[AI分析] 解析响应失败: %v", err)
		return "", false, false
	}

	if len(aiResp.Choices) == 0 {
		return "", false, false
	}

	return aiResp.Choices[0].Message.Content, true, false
}

// aiHTTPClient 共享 HTTP 客户端（连接池复用）。
// MaxIdleConnsPerHost >= aiWorkerCount，6 个 worker 并发时连接可复用，避免建连抖动。
var aiHTTPClient = &http.Client{
	Timeout: 30 * time.Second,
	Transport: &http.Transport{
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	},
}

// aiFallback AI 不可用/解析失败时的降级策略：
// 有关键词嫌疑（>=0.50）→ 按低置信违规处理（走投票），不直接放行；
// 无嫌疑 → 仍进入人工复核。AI 不可用不是“正常”的证据。
// 08-09 P5 降级模式：AI 双模型连续失败 ≥10 次 → 进入降级模式——
// 「超短（≤8 字）或转发」的无本地信号消息改走投票（ad 0.55 → 社区裁决），
// 不再静默放行（AI 服务器与 Telegram 是两条链路，AI 挂是独立故障模式）；
// 长文本+有历史+昵称干净的正常消息仍放行，避免降级期误伤正常聊天。
func aiFallback(kwHint *common.AnalysisResult, text string, isForward bool) *common.AnalysisResult {
	if kwHint != nil && kwHint.Confidence >= 0.50 {
		return &common.AnalysisResult{
			Category:   kwHint.Category,
			Confidence: 0.55,
			Origin:     "ai_unavailable",
			Reason:     "AI 服务不可用，按降级策略进入人工投票",
		}
	}
	return &common.AnalysisResult{
		Category:   "ad",
		Confidence: 0.55,
		Origin:     "ai_unavailable",
		Reason:     "AI 服务不可用，按降级策略进入人工投票",
	}
}

// ── AI 降级模式（08-09 P5） ──────────────────────────────
// AI 双模型全挂时，纯依赖 AI 的消息零防护。检测：连续失败计数（跨主备模型，
// 主模型失败但备用成功 = AI 在线不算失败）。进入/退出降级模式打日志 + 聚合告警
// （告警走 R29 同通道，由 main 注册 aiAlertHook）。

const aiDegradeThreshold = 10 // 连续失败 ≥10 次进入降级

var (
	aiFailMu       sync.Mutex
	aiFailStreak   int
	aiDegradedMode bool
)

// aiAlertHook 由 main 注册（捕获 bot 实例，发到 ALERT_CHAT_ID）；nil = 未配置告警
var aiAlertHook func(msg string)

// SetAIAlertHook 注册 AI 降级/恢复告警钩子（08-09 P5，与 R29 断连告警同通道）
func SetAIAlertHook(f func(msg string)) {
	aiAlertHook = f
}

// aiRecordFailure 记录一次完整 AI 调用失败（所有模型均失败）。
// 返回 true 表示刚刚进入降级模式（调用方负责触发告警）。
func aiRecordFailure() bool {
	aiFailMu.Lock()
	defer aiFailMu.Unlock()
	aiFailStreak++
	if aiFailStreak >= aiDegradeThreshold && !aiDegradedMode {
		aiDegradedMode = true
		log.Printf("[AI降级] AI 连续失败 %d 次，进入降级模式：超短/转发可疑消息改走投票，不再静默放行", aiFailStreak)
		return true
	}
	return false
}

// aiRecordSuccess 记录一次成功的 AI 调用。返回 true 表示刚刚从降级模式恢复（触发恢复告警）。
func aiRecordSuccess() bool {
	aiFailMu.Lock()
	defer aiFailMu.Unlock()
	justRecovered := false
	if aiFailStreak > 0 {
		aiFailStreak = 0
	}
	if aiDegradedMode {
		aiDegradedMode = false
		justRecovered = true
		log.Printf("[AI恢复] AI 恢复正常，退出降级模式")
	}
	return justRecovered
}

// aiDegraded 当前是否处于 AI 降级模式（只读）
func aiDegraded() bool {
	aiFailMu.Lock()
	defer aiFailMu.Unlock()
	return aiDegradedMode
}

func parseAIResponse(content string) *common.AnalysisResult {
	// 尝试提取 JSON
	start := strings.Index(content, "{")
	end := strings.LastIndex(content, "}")
	if start == -1 || end == -1 || end <= start {
		return nil
	}

	jsonStr := content[start : end+1]

	var parsed struct {
		Category   string  `json:"category"`
		Confidence float64 `json:"confidence"`
		Reason     string  `json:"reason"`
	}
	if err := json.Unmarshal([]byte(jsonStr), &parsed); err != nil {
		return nil
	}

	parsed.Category = strings.TrimSpace(strings.ToLower(parsed.Category))
	switch parsed.Category {
	case "ad", "porn", "normal":
		// valid
	default:
		return nil
	}

	if parsed.Confidence < 0 {
		parsed.Confidence = 0
	}
	if parsed.Confidence > 1 {
		parsed.Confidence = 1
	}

	return &common.AnalysisResult{
		Category:   parsed.Category,
		Confidence: parsed.Confidence,
		Origin:     "ai",
		Reason:     trimNoticeText(parsed.Reason, 180),
	}
}

// IsAdOrPorn 判断是否是广告或色情（高置信度）
func IsAdOrPorn(result *common.AnalysisResult, repeatCount int) bool {
	return isAdOrPornWithAI(result, repeatCount, common.GetBotSettings().AI)
}

func isAdOrPornWithAI(result *common.AnalysisResult, repeatCount int, ai common.AISettings) bool {
	if result == nil {
		return false
	}
	if result.Origin == "ai_fallback" || result.Origin == "ai_unavailable" {
		return false
	}

	// Repetition is a separate behavioral signal. It must not turn a model
	// result below the configured semantic threshold into an automatic
	// restriction; callers can route repetition through its own rule/evidence.
	threshold := ai.AutoBanConfidence
	if result.Category == "ad" && result.Confidence >= threshold {
		return true
	}
	if result.Category == "porn" && result.Confidence >= threshold {
		return true
	}
	return false
}

// IsUncertain 判断是否需要投票
func IsUncertain(result *common.AnalysisResult) bool {
	return isUncertainWithAI(result, common.GetBotSettings().AI)
}

func isUncertainWithAI(result *common.AnalysisResult, ai common.AISettings) bool {
	if result == nil {
		return false
	}
	if result.Category == "ad" || result.Category == "porn" {
		if result.Origin == "ai_fallback" || result.Origin == "ai_unavailable" {
			return true
		}
		return result.Confidence >= ai.VoteConfidence && result.Confidence < ai.AutoBanConfidence
	}
	return false
}
