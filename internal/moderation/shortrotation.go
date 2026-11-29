package moderation

import (
	"sync"
	"time"
	"unicode/utf8"
)

// ── 超短消息多账号轮换检测 ──────────────────────────────
//
// 08-03 实锤：Dv/Salma/Tukaram/Piyush（及之前的 Sumit/Ibran）等账号
// 每 8-10 分钟轮换发「洗咪/好做」等 2 字无意义短词试探。单条看昵称正常、
// 内容无敏感词，AI 判 normal；但"多账号轮换发超短非日常词"是强试探信号。
//
// 统计 30 分钟窗口内非白名单超短消息（≤4 字）的不同账号数与文本数：
// - 达到阈值（≥3 账号 且 ≥2 种文本）→ 轮换活跃，作为信号注入 AI 判定
// - 同用户历史中非白名单超短消息数（换词也累计）→ 用户级试探计数
//
// shortWhitelist 是"放行豁免"白名单（仅用于不把正常日常短词计入轮换统计，
// 与拦截词库无关）：漏加的词最多让轮换统计多记一条，不直接拦截。

const (
	rotWindowSec = 1800 // 30 分钟窗口
	rotMinUsers  = 3    // 不同账号 ≥3
	rotMinTexts  = 2    // 不同短文本 ≥2（换词轮换）
	rotMaxRunes  = 4    // 计入的短消息长度上限（试探词多为 2 字）
)

var shortWhitelist = map[string]bool{
	// 单字反应
	"好": true, "嗯": true, "对": true, "是": true, "行": true, "哦": true,
	"在": true, "来": true, "去": true, "走": true, "看": true, "啥": true,
	"顶": true, "赞": true, "牛": true, "强": true, "等": true, "到": true,
	"早": true, "晚": true, "睡": true, "忙": true, "吃": true, "喝": true,
	// 双字应答/问候
	"好的": true, "好滴": true, "好呀": true, "好吧": true, "好哦": true,
	"嗯嗯": true, "嗯呢": true, "行吧": true, "可以": true, "收到": true,
	"明白": true, "晓得": true, "哦哦": true, "谢谢": true, "感谢": true,
	"哈哈": true, "嘿嘿": true, "呵呵": true, "在的": true, "在呢": true, "我在": true,
	"在吗": true, "你好": true, "您好": true, "谢谢啦": true, "不客气": true,
	// R146 降低新号正常打招呼误杀（生产日志实锤：新人/哈喽/冒泡/好吖 被新号短词误判投票甚至封禁）
	"新人": true, "报道": true, "报到": true, "哈喽": true, "哈罗": true, "嗨喽": true,
	"冒泡": true, "好吖": true, "你好呀": true, "大家好呀": true, "路过": true, "围观": true,
	"知道": true, "啥呀": true, "干嘛": true, "咋了": true, "怎么": true,
	"什么": true, "为啥": true, "等等": true, "马上": true, "来了": true,
	"到了": true, "对了": true, "也是": true, "是的": true,
	"没错": true, "确实": true, "真的": true, "算了": true, "完了": true,
	"下班": true, "吃饭": true, "睡觉": true, "洗澡": true, "上班": true,
	"加油": true, "支持": true, "辛苦": true, "恭喜": true,
	"晚安": true, "早安": true, "午安": true, "拜拜": true, "再见": true,
	// 08-07 转发场景误伤防护：常见转发反应词（meme/表情包 caption）
	"震惊": true, "哭了": true, "心疼": true,
	"走了": true, "回去": true, "出去": true, "回来": true, "到家": true,
	"开工": true, "开搞": true, "安排": true, "搞定": true,
	"了解": true, "好的吧": true, "嗯好": true, "好好": true,
	"可以啊": true, "ok": true, "okk": true, "okay": true, "hi": true,
	"hello": true, "hey": true, "666": true, "88": true, "886": true, "99": true,
	// 三字及以上
	"好的好的": true, "可以可以": true, "没问题": true, "知道了": true,
	"厉害了": true, "笑死了": true, "哈哈哈哈": true,
	"早上好": true, "中午好": true, "下午好": true, "晚上好": true,
	"大家好": true, "辛苦了": true, "谢谢大家": true,
	"下班了": true, "吃饭了": true, "睡觉了": true, "洗澡了": true,
	"上班了": true, "走了走了": true, "马上到": true, "快到了": true,
	"在路上": true, "没事了": true, "放心了": true, "好的呢": true,
	"回来啦": true, "出门了": true, "到家了": true,
	"收到啦": true, "看到了": true, "听到了": true, "明白了": true,
	"了解啦": true, "好的哦": true, "好滴呀": true, "嗯嗯好的": true,
	// 高频口语（避免误计入试探统计）
	"出去一下": true, "马上回来": true, "回来再说": true, "马上好": true,
	"干啥呢": true, "干嘛呢": true, "去哪了": true, "在干嘛": true,
	"干嘛去": true, "忙啥呢": true, "咋回事": true, "怎么回事": true,
	"什么情况": true, "啥情况": true, "怎么回事啊": true, "等会儿": true,
	"待会": true, "一会儿": true, "等一下": true, "稍等": true,
	"就好了": true,
	"对对对": true, "是是是": true, "好好好": true, "嗯嗯嗯": true,
	"好吧好吧": true, "行吧行吧": true, "好的嘛": true, "好嘞": true,
	// 常见口语/反应短词补充（08-05 避免误杀：轮换统计与试探计数不应把正常口语当试探）
	"笑死": true, "绝了": true, "离谱": true, "牛批": true, "牛逼": true,
	"牛啊": true, "好帅": true, "好美": true, "好棒": true, "好香": true,
	"好看": true, "好吃": true, "好玩": true, "好用": true, "好听": true,
	"太帅": true, "太美": true, "太棒": true, "太香": true, "太强": true,
	"太6": true, "好6": true, "厉害": true, "漂亮": true, "可爱": true,
	"搞笑": true, "无聊": true, "无语": true, "醉了": true, "麻了": true,
	"累了": true, "困了": true, "饿了": true, "秀啊": true, "跪了": true,
	"就这": true, "卧槽": true, "我去": true, "天呐": true, "哇塞": true,
	"我靠": true, "好耶": true, "不错": true, "完美": true, "优秀": true,
	"真棒": true, "真香": true, "懂了": true, "放心": true, "没事": true,
	"快看": true, "快来": true, "快跑": true, "冲鸭": true, "冲啊": true,
	"好哒": true, "去哪": true, "干哈": true, "谁啊": true,
	"啥啊": true, "咋样": true, "怎样": true, "怎么办": true, "为什么": true,
	"是吗": true, "是吧": true, "是啊": true, "真的吗": true, "行啊": true,
	"也行": true, "都好": true, "随便": true,
	"哈": true, "嗨": true, "哟": true, "咦": true, "哇": true, "诶": true,
	"呀": true, "啦": true, "呗": true, "呢": true, "嘛": true, "靠": true,
	"秀": true, "帅": true, "美": true, "香": true, "棒": true,
	"6": true, "66": true, "6666": true, "233": true, "2333": true,
	"nb": true, "wc": true, "hh": true, "gkd": true, "yyds": true, "xswl": true, "awsl": true,
}

type rotState struct {
	windowStart int64
	users       map[int64]bool
	texts       map[string]bool
}

var (
	rotMu     sync.Mutex
	rotStates = map[int64]*rotState{} // chatID -> 状态
)

// ── 跨群行为聚合（08-09 5.2） ─────────────────────────────
//
// 垃圾号**分群轮换**（实锤：同一账号在 北京/深圳/广州 各发一条试探）——
// per-chat 历史全是「孤立首条」，单群内看不出模式。probeCount（全局持久化）只累计
// 明确试探词，普通非白名单短词（新变体）不算。
// 新增全局 per-user 短词统计（跨群合并，30 分钟窗口）：同一账号 30 分钟内
// 在 ≥2 个不同群发超短非白名单词 → 全局轮换信号，注入封禁/投票/AI。

const crossGroupWindowSec = 1800 // 30 分钟窗口
const crossGroupMinGroups = 2    // ≥2 个不同群
const crossGroupMaxUsers = 5000  // 防膨胀（08-09 复查修正：全局表上限，超出清扫过期项）

var (
	crossGroupMu   sync.Mutex
	crossGroupSeen = map[int64]map[int64]int64{} // userID -> chatID -> lastTs
)

// ResetRotationStateForTest 清空短词轮换（按群）与跨群轮换（按用户）登记
// （测试专用；生产代码从不调用）。
//
// R117（TEST_FLAKINESS_2026-10-18.md §2.4）：`crossGroupSeen` 是 **userID 级**全局表，
// 黑盒用例在用例间复用固定用户 ID 时，第 2 轮会因"同一账号 30 分钟内在两个群发超短词"
// 被判定为跨群轮换 → 直接封禁而不是发起投票（表现为"应发起群友投票"失败）。
func ResetRotationStateForTest() {
	rotMu.Lock()
	rotStates = map[int64]*rotState{}
	rotMu.Unlock()
	crossGroupMu.Lock()
	crossGroupSeen = map[int64]map[int64]int64{}
	crossGroupMu.Unlock()
}

// recordCrossGroupShort 记录该用户在某群发的超短非白名单词，返回是否触发跨群轮换信号。
// 调用方须保证 text 已是 isShortProbeText（与 recordShortRotation 同一计入条件）。
func recordCrossGroupShort(userID, chatID int64) bool {
	now := time.Now().Unix()
	crossGroupMu.Lock()
	defer crossGroupMu.Unlock()
	m := crossGroupSeen[userID]
	if m == nil {
		m = map[int64]int64{}
		crossGroupSeen[userID] = m
	}
	// 窗口过期清理（该群记录超窗 → 移除，计数按当前窗口重算）
	for cid, ts := range m {
		if now-ts > crossGroupWindowSec {
			delete(m, cid)
		}
	}
	m[chatID] = now
	// 防膨胀：全局表超上限 → 清除所有群记录均已过期的用户（保留活跃用户）
	if len(crossGroupSeen) > crossGroupMaxUsers {
		for uid, groups := range crossGroupSeen {
			allExpired := true
			for _, ts := range groups {
				if now-ts <= crossGroupWindowSec {
					allExpired = false
					break
				}
			}
			if allExpired {
				delete(crossGroupSeen, uid)
			}
		}
	}
	return len(m) >= crossGroupMinGroups
}

// crossGroupActive 只读查询该用户是否处于跨群轮换信号中（不产生记录）
func crossGroupActive(userID int64) bool {
	now := time.Now().Unix()
	crossGroupMu.Lock()
	defer crossGroupMu.Unlock()
	m := crossGroupSeen[userID]
	if len(m) < crossGroupMinGroups {
		return false
	}
	for _, ts := range m {
		if now-ts > crossGroupWindowSec {
			return false // 任一记录过期 → 信号失效
		}
	}
	return true
}

// isIsolatedBareWhitelist 白名单短词孤立首条判定（08-06 R19）：
// 账号零历史（hist 含当前条 → len==1）+ 非回复 + 白名单裸短词 = 试探签名。
// 垃圾号家族裸发「在呢/我在/在的」试探引流，本地规则与 AI 全放（AI 判 normal 0.95-1.00
// 实锤 3 次：丫头/酱宝儿/清纯）；正常用户首条消息多为自我介绍或带上下文回复。
func isIsolatedBareWhitelist(text string, histLen int, isReply bool) bool {
	return histLen == 1 && !isReply && shortWhitelist[text]
}

// singleCharNormal 单字正常用法排除（R22）：单字拆分试探规则不误伤常见单字感叹/语气词。
// 好/嗯/哦/在 等已在 shortWhitelist；这里补短白名单外的日常单字。
var singleCharNormal = map[string]bool{
	"啊": true, "呀": true, "哇": true, "嘿": true, "哈": true, "唉": true,
	"哼": true, "喔": true, "噢": true, "噫": true, "哟": true, "呗": true,
	"嘛": true, "吧": true, "呢": true, "啦": true, "嘞": true, "诶": true,
}

// isIsolatedBareSingleCJK 单字拆分试探判定（08-06 R22）：
// 垃圾号把「兼 职」拆成 兼、职 两条单字发——单字不在 fwdProbeWords/敏感词/变体字
// 任何一层，本地规则与 AI 全盲（AI 判单字 normal 1.00）。
// 单 CJK 字 + 账号零历史（含当前条 len==1）+ 非回复 + 非白名单 + 非日常单字 = 试探签名。
// 首个拆分单字记试探 + 投票；后续拆分单字靠 probeCount>=1 / shortCount>=2 兜住。
func isIsolatedBareSingleCJK(text string, histLen int, isReply bool) bool {
	if histLen != 1 || isReply {
		return false
	}
	rs := []rune(text)
	if len(rs) != 1 || !isCJK(rs[0]) {
		return false
	}
	return !shortWhitelist[text] && !singleCharNormal[text]
}

// isShortProbeText 是否为计入轮换统计的超短非白名单文本
func isShortProbeText(text string) bool {
	if text == "" || utf8.RuneCountInString(text) > rotMaxRunes {
		return false
	}
	return !shortWhitelist[text]
}

// recordShortRotation 记录一条超短消息，返回 (账号数, 文本数, 轮换是否活跃)
func recordShortRotation(chatID int64, userID int64, text string) (int, int, bool) {
	if !isShortProbeText(text) {
		return 0, 0, false
	}
	now := time.Now().Unix()
	rotMu.Lock()
	defer rotMu.Unlock()

	st := rotStates[chatID]
	if st == nil || now-st.windowStart > rotWindowSec {
		st = &rotState{windowStart: now, users: map[int64]bool{}, texts: map[string]bool{}}
		rotStates[chatID] = st
	}
	st.users[userID] = true
	st.texts[text] = true
	users, texts := len(st.users), len(st.texts)
	active := users >= rotMinUsers && texts >= rotMinTexts
	return users, texts, active
}

// countShortMessages 该用户最近历史中非白名单超短消息条数（换词试探也累计）
func countShortMessages(chatID int64, userID int64) int {
	h := getHistory(chatID, userID)
	n := 0
	for _, t := range h {
		if isShortProbeText(t) {
			n++
		}
	}
	return n
}

// knownProbeWords 已知试探词族（08-07 用户实锤：在嘟 漏网）——
// 垃圾号轮换「在呢/在的/我在/在岗/在嘟」等 在X 家族短词试探引流（正常回应词 在呢/在的/我在
// 已在 shortWhitelist，垃圾号就换生僻搭配绕）。命中 → 计入账号试探计数（首次禁言+投票，
// 累计 2 次封禁，probe_state 持久化）。与 fwdProbeWords 区分：后者仅转发场景且首次即封禁。
var knownProbeWords = map[string]bool{
	"在嘟": true, "在渡": true,
	// 稳定：正常词但垃圾号新号裸发（08-07 用户实锤 XX05114 发「稳定」），
	// 靠上下文守卫区分——孤立首条+非回复=试探，带回复/有历史=正常回应
	"稳定": true,
	// 点点：08-11 R53 用户实锤 饭饭 (@wepcvoisf)(7384042077) 北京裸发「点点」首条
	// AI normal 1.00 放行，同账号换词再发「相符交流」又放行——新号+干净昵称+@简介
	// (U0/B10) R48 签名抓不到，账号层兜不住走试探词层；点点 单独正常（一点点/帮我点点），
	// 靠上下文守卫区分：孤立首条+非回复=试探（新号→直接封禁），带回复/有历史=正常用法
	"点点": true,
}

// probeContextGuard 已知试探词上下文守卫（08-07 用户规则：结合上下文考虑）——
// 试探词若带回复上下文（msg.ReplyToMessage）或该账号已有聊天历史（histLen>1），
// 不按孤立试探处理（如正常回复「最近怎么样？→稳定」），交 AI 结合上下文判断；
// 仅「孤立首条 + 非回复」才是垃圾号试探签名（新号裸发无关联短词，与 在嘟/苛月 同族）。
// 返回值 true = 守卫放行（有上下文，跳过试探处理）；false = 守卫不生效。
// 注意：非已知试探词一律返回 false（不阻断 洗咪/好做 等 fwdProbeWords 原流程）。
func probeContextGuard(text string, histLen int, isReply bool) bool {
	if !currentWordlists().knownProbe[text] {
		return false // 非已知试探词：守卫不生效
	}
	return !(histLen == 1 && !isReply) // 有上下文 → 放行；孤立首条+非回复 → 试探
}

// isProbeCandidate 试探词判定（收紧版，08-05 避免误杀）：
// 只有「明确试探特征」的词才计入账号试探计数（probe_state，≥2 次封禁）——
// 已知试探词族（洗咪/好做/在岗）、无意义 ASCII、变体字、生僻字组合、敏感短词。
// 普通非白名单短词（去哪/笑死/谁啊 等日常口语）不再累计：
// 此前 isShortProbeText 把一切非白名单 ≤4 字当试探，正常用户说「去哪」两次就被封禁（误杀实锤）。
func isProbeCandidate(text string) bool {
	if currentWordlists().knownProbe[text] {
		return true // 已知试探词族（08-07：在嘟/在渡）
	}
	if currentWordlists().fwdProbe[text] {
		return true // 已知试探词族（含 洗咪/好做/在岗）
	}
	if isMeaninglessShort(text) {
		return true // 无意义 ASCII/数字试探
	}
	if containsVariantChar(text) {
		return true // 罕见变体字
	}
	if isShortSensitive(text) {
		return true // 敏感短词
	}
	if _, ok := rareProbeLevel(text); ok {
		return true // 生僻字试探
	}
	return false
}

// rotationStatus 只读查询当前群的超短词轮换状态（不产生记录）。
// 供转发试探等前置判定使用（recordShortRotation 在后续链路才记录）。
func rotationStatus(chatID int64) (users, texts int, active bool) {
	rotMu.Lock()
	defer rotMu.Unlock()
	st := rotStates[chatID]
	if st == nil || time.Now().Unix()-st.windowStart > rotWindowSec {
		return 0, 0, false
	}
	users, texts = len(st.users), len(st.texts)
	return users, texts, users >= rotMinUsers && texts >= rotMinTexts
}
