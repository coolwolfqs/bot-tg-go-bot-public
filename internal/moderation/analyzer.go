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
	sb.WriteString("  直白性词：屁眼/小穴/鸡巴/阴道/口交/口暴/母狗/约炮/裸聊/做爱/双飞/女同/性瘾/卖淫/援交 等器官词直接判 porn（正常聊天零使用，不要因单句平淡放行）；校服/制服+掀开+裙/丝袜 组合性描写同判\n")
	sb.WriteString("  委婉暗语：约/上门/同城/空降/面付/海选/特介/快餐/补课/开课/大保健/特殊服务/丝袜/制服/反差 等，常与 宝宝/吗/的来 问询搭配\n")
	sb.WriteString("  暧昧约人（08-12 R60）：微醺/微醉/睡不着/处对象/合得来/找个伴/求陪聊 等暧昧社交话术——单看难定罪（可能是真实孤独用户），但转发/新号/孤立首条/简介引流 佐证时即疑似招嫖引流；拿不准给 0.4-0.6 走投票，不要 normal 0.9+\n")
	sb.WriteString("  人设引流：甜妹/学生妹/学妹/少妇/嫩模/萝莉/白幼瘦/洛丽塔/幼态/童颜/微胖 等身材或清纯人设自述（新号/简介/孤立广播佐证时即实锤）；幼态/萝莉/童颜暗示未成年向，风险极高\n")
	sb.WriteString("  服务话术：可任意姿势/姿势任选/体位任选/大一外出/学生妹外出/无定不催/不催钟/可上们/诠套/全套/包夜 + 圈号价格（一③⑧⑧=1388）→ 完整招嫖广告直接判 porn\n")
	sb.WriteString("  身材自述：胸大/xiong大/nai大/乃大/奶大/白虎/粉嫩紧致（拼音代字、谐音变体都要识别）\n")
	sb.WriteString("  性暗示符号：🍆🍑💦🥵👙 等 2 个以上组合出现，配合文字判 porn\n")
	sb.WriteString("A 广告/引流：\n")
	sb.WriteString("  联系方式：加我/私聊/私我/微信/薇信/加薇/企鹅号/加卫星/t.me/@handle/手机号（含谐音变体）\n")
	sb.WriteString("  群迁移/资源：本群停用/想要的资源/资源🔞/免费搜/搜想要的\n")
	sb.WriteString("  推荐引流：推荐妹子/推个联系方式/在线滴滴\n")
	sb.WriteString("  图片 caption 广告（文字在图片下方说明里，一样要审）\n")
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
	sb.WriteString("- ad/porn 置信 ≥0.70 → 直接封禁；0.50-0.70 → 禁言+群友投票；拿不准 → 0.4-0.6 投票，不要 normal 0.9+；明显正常 → normal 0.9+ 放行\n")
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
	sb.WriteString("- 单字白名单语境：干活/操场/干杯 中的 干、一点点/帮我点点 中的 点点、瑜伽/拍照姿势 中的 姿势、卫星/蔷薇 单独不算（加卫星=微信谐音需 加/私 等动词才实锤）\n")
	sb.WriteString("- 新成员自我介绍、职业介绍带微信/QQ 不算广告；只有 招嫖/引流/售卖 字眼才算\n")
	sb.WriteString("- 拿不准宁可给 0.5-0.6 走投票，不误封\n")
	sb.WriteString("\n核心规律：词汇会变，账号不会——内容词汇无限翻新（大一外出/无定不催/风里雨里崽崽等你/有号做演员），看账号签名（新号+昵称+简介+行为）而不是逐词死记；价格/金额/联系方式的结构模式比具体词更稳定（壹日2oo0/③⑧⑧/+1美国0.2）。\n")
	return sb.String()
}

// ── 本地关键词匹配（Aho-Corasick 自动机，O(文本长度)） ──

func localKeywordMatch(text string) *common.AnalysisResult {
	hits := common.SearchKeywords(text)
	if len(hits) == 0 {
		return nil
	}

	best := &common.AnalysisResult{Category: "normal", Confidence: 0}
	for _, h := range hits {
		if h.Confidence > best.Confidence {
			best = &common.AnalysisResult{
				Category:   h.Category,
				Confidence: h.Confidence,
			}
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
	tradChars := "個這裡開關兒動體麵門閅檔見長爲東風來對說時間國學員與還是觀察點擊下載聯繫我們專業服務信息網頁資料電郵電話帳號頁面擁有從這現在但是什麼沒有可以"
	for _, r := range text {
		if strings.ContainsRune(tradChars, r) {
			return true
		}
	}
	return false
}

func aiAnalyze(text string, history []string, userName string, kwHint *common.AnalysisResult, uScore, cScore int, uReasons, cReasons []string,
	repeatCount int, rotationActive bool, rotationUsers, rotationTexts, shortCount int, isForward bool,
	crossGroup bool, bioText string, bioScore int, bioReasons []string, newcomer bool) *common.AnalysisResult {
	// 08-09 P10：周期统计
	incStats(&statsAICalls)
	cfg := common.GetConfig()
	if !modelcenter.Ready() && (cfg == nil || cfg.APIBase == "" || cfg.APIKey == "") {
		// 无 AI 配置时返回正常
		return &common.AnalysisResult{Category: "normal", Confidence: 1.0}
	}

	// 构建带历史上下文的提示（静态前缀已缓存 aiPromptPrefix，此处只写动态部分）
	var sb strings.Builder
	sb.Grow(len(aiPromptPrefix) + len(text)*2 + 512) // 预分配，避免反复扩容
	sb.WriteString(aiPromptPrefix)

	sb.WriteString(fmt.Sprintf("\n该用户信息：\n用户名: %s\n", userName))
	// Bot API 不提供真实注册时间；newcomer 仅表示机器人近期首次见到，是弱信号。
	if newcomer {
		sb.WriteString("- 观察时长：机器人 7 天内首次见到该账号。注意这不等于账号刚注册，不得单独作为违规结论，只能与其他明确证据联合判断。\n")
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
		sb.WriteString("- ⚠️ 该消息是账号首条孤立短词（无聊天历史、无回复上下文）：垃圾号家族常用「在呢/我在/在的/兼职」等看似无害的短词试探引流（多次实锤，AI 曾误判 normal 0.95+ 放行）。无任何上下文佐证其正常性 → 倾向判 ad，或给 0.4-0.6 置信度走人工投票；不要直接 normal 0.9+。若你能确认是正常应答（如回复他人「在吗」且正文已并入本消息）则可放行\n")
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
	// 最近确认拦截样本：AI few-shot 持续学习（拦截即学习，不靠静态词库）
	// 08-09 5.4：样本 15→8 条（最近 8 条足够学新手法，省 ~30% token，延迟略降）
	if samples := recentConfirmedSamples(8); len(samples) > 0 {
		sb.WriteString("\n最近确认拦截的垃圾消息样本（供你学习最新规避手法——生僻字/变体字/暗语/无意义串都可能出现，识别同类模式）：\n")
		for i, s := range samples {
			sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, truncate(s, 40)))
		}
	}
	sb.WriteString(fmt.Sprintf("\n最新消息：%s\n", text))
	if kwHint != nil {
		sb.WriteString(fmt.Sprintf("\n提示：本地规则标记疑似「%s」(置信度 %.0f%%)，请重点核实。", kwHint.Category, kwHint.Confidence*100))
	}
	sb.WriteString("\n\n请直接回复JSON格式：{\"category\": \"normal|ad|porn\", \"confidence\": 0.0-1.0, \"reason\": \"简短原因\"}")
	sb.WriteString("\n规则：确实违规才标 ad/porn；拿不准时 confidence 给 0.4-0.6（会走人工投票）；明显正常给 normal 0.9+。")

	prompt := sb.String()

	payload := map[string]interface{}{
		"messages": []map[string]string{
			{"role": "system", "content": "你是 Telegram 群聊内容审核助手，擅长识别含蓄的色情引流和暗语广告。请始终返回JSON。"},
			{"role": "user", "content": prompt},
		},
		"temperature": 0.1,
		// 08-12 R58：200→800。主/备模型（mimo-v2.5/deepseek-v4-flash/qwen/Hermes）全是
		// reasoning 模型：先输出 reasoning_content（思考）再输出最终 JSON——max_tokens=200 时
		// 思考常吃光预算 → content=null → parseAIResponse 失败 → aiFallback 静默 normal 1.0
		// 放行（R55/R56「AI 判 normal 1.00 放行」真根因；实测 mimo 思考 1206 字符，
		// max_tokens=800 才正常输出 JSON）。800 覆盖 思考+JSON。
		"max_tokens": 800,
	}

	var result *common.AnalysisResult
	if modelcenter.Ready() {
		// 统一模型中心持有当前路由与主备链；审核模块不再读取模型名称、
		// Base URL 或 Token，也不会各自拼接 provider 协议。
		result = aiRequestOnce(cfg, "", payload)
	} else {
		// Compatibility path for isolated package tests and pre-migration boots.
		models := make([]string, 0, 1+len(cfg.AIFallbackModels))
		if cfg.AIModel != "" {
			models = append(models, cfg.AIModel)
		}
		models = append(models, cfg.AIFallbackModels...)
		for i, m := range models {
			result = aiRequestOnce(cfg, m, payload)
			if result != nil {
				if i > 0 {
					log.Printf("[AI分析] 主模型 %s 失败，已回退到备用模型 %s", models[0], m)
				}
				break
			}
			if i < len(models)-1 {
				log.Printf("[AI分析] 模型 %s 调用失败，尝试下一个模型", m)
			}
		}
	}
	if result != nil {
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

// aiRequestOnce 用指定模型调用一次 AI 审核接口；成功返回解析结果，失败返回 nil。
func aiRequestOnce(cfg *common.Config, model string, payload map[string]interface{}) *common.AnalysisResult {
	content, ok := aiRequestContent(cfg, model, payload)
	if !ok {
		return nil
	}
	return parseAIResponse(content)
}

// aiRequestContent 复用同一 AI 连接池和协议，供实时审核与两小时学习分析使用。
func aiRequestContent(cfg *common.Config, model string, payload map[string]interface{}) (string, bool) {
	if modelcenter.Ready() {
		messages := make([]modelcenter.Message, 0, 4)
		if raw, ok := payload["messages"].([]map[string]string); ok {
			for _, item := range raw {
				messages = append(messages, modelcenter.Message{Role: item["role"], Content: item["content"]})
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
			return "", false
		}
		return result.Content, true
	}

	payload["model"] = model
	body, _ := json.Marshal(payload)

	req, err := http.NewRequest("POST", cfg.APIBase+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		log.Printf("[AI分析] 创建请求失败: %v", err)
		return "", false
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)

	// 08-05 性能优化：共享 HTTP 客户端（原实现每条请求新建 client，每次都要 TCP+TLS 握手；
	// 共享 client 复用连接池，AI 调用延迟显著下降，worker 并发不再各自建连）
	resp, err := aiHTTPClient.Do(req)
	if err != nil {
		log.Printf("[AI分析] 请求失败: %v", err)
		return "", false
	}
	defer resp.Body.Close()

	// 08-07 主备回退：非 2xx（模型不存在 404 / 鉴权 401 / 网关 5xx）视为该模型失败，切下一个
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		log.Printf("[AI分析] 模型 %s HTTP %d: %s", model, resp.StatusCode, strings.TrimSpace(string(b)))
		return "", false
	}

	respBody, _ := io.ReadAll(resp.Body)

	var aiResp aiResponse
	if err := json.Unmarshal(respBody, &aiResp); err != nil {
		log.Printf("[AI分析] 解析响应失败: %v", err)
		return "", false
	}

	if len(aiResp.Choices) == 0 {
		return "", false
	}

	return aiResp.Choices[0].Message.Content, true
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
		return &common.AnalysisResult{Category: kwHint.Category, Confidence: 0.55}
	}
	return &common.AnalysisResult{Category: "ad", Confidence: 0.55}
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

	// 重复消息提升置信度
	adjustedConfidence := result.Confidence + float64(repeatCount)*common.RepeatBoost
	if adjustedConfidence > 1.0 {
		adjustedConfidence = 1.0
	}

	threshold := ai.AutoBanConfidence
	if result.Category == "ad" && adjustedConfidence >= threshold {
		return true
	}
	if result.Category == "porn" && adjustedConfidence >= threshold {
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
		return result.Confidence >= ai.VoteConfidence && result.Confidence < ai.AutoBanConfidence
	}
	return false
}
