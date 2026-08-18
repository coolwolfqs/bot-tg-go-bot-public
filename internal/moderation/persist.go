package moderation

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"
)

// ── 学习数据持久化 ────────────────────────────────────────
//
// SimHash 垃圾指纹 + 贝叶斯增量学习都是内存态，进程重启即丢——
// 曾导致重启后同类广告（TG号出售）漏判（07:28 拦截的学习 10:23 重启
// 后丢失，11:12 同文案在另一群放行）。
//
// 方案：拦截的垃圾原文落盘（spam_model.json），启动时重新训练贝叶斯
// + 重建指纹库（指纹由文本重新计算，单一数据源、无陈旧指纹问题）。
// 定时落盘（脏标记，避免无谓 IO）。

const (
	persistInterval = 1 * time.Minute
	persistMaxTexts = 2000 // 防膨胀上限（FIFO 截断）

	// recentSamplesMax：AI few-shot 学习样本池上限。
	// 任意长度（含 1-2 字试探词），最近确认拦截的垃圾原文，
	// 拼进 AI 提示词让模型持续学习最新规避手法（08-03 用户方向：AI 不断学习，不靠造词库）。
	recentSamplesMax = 30
)

// persistedModel 落盘格式
// 08-07 管理员判定长期记忆：AdminSpamTexts/AdminNormalTexts 记录管理员投票一票定案的
// 文案（R26）——重启后恢复，同文案以后直接处理，不再重新审核（自我进化）。
// 08-09 R50 投票裁决回灌：VoteSpamWords/VoteNormalWords/VoteSpamUsers 记录社区投票
// （管理员一票或群友 3 票）确认的裁决——判垃圾的文案/账号、判正常的文案，重启后恢复，
// 同文案/同账号后续直接处置不再重复投票（用户指令：投完票裁决结果要更新规则）。
type persistedModel struct {
	SpamTexts        []string `json:"spam_texts"`
	RecentSamples    []string `json:"recent_samples,omitempty"`     // 最近确认拦截样本（AI few-shot，最新在前）
	AdminSpamTexts   []string `json:"admin_spam_texts,omitempty"`   // 管理员判 🚫垃圾 的文案（长期）
	AdminNormalTexts []string `json:"admin_normal_texts,omitempty"` // 管理员判 ✅正常 的文案（长期）
	VoteSpamWords    []string `json:"vote_spam_words,omitempty"`    // 投票确认判垃圾的文案（R50）
	VoteNormalWords  []string `json:"vote_normal_words,omitempty"`  // 投票确认判正常的文案（R50）
	VoteSpamUsers    []int64  `json:"vote_spam_users,omitempty"`    // 投票确认判垃圾的账号（R50）
}

var (
	persistMu     sync.RWMutex
	runtimeSpam   []string // 运行时增量拦截样本（去重）
	recentSamples []string // 最近确认拦截样本（任意长度，最新在前）
	persistDirty  bool
)

// modelPath 学习数据路径（可用环境变量覆盖；测试钩子 modelPathForTest 优先）
var modelPathForTest string

func modelPath() string {
	if modelPathForTest != "" {
		return modelPathForTest
	}
	if p := os.Getenv("SPAM_MODEL_PATH"); p != "" {
		return p
	}
	return "/var/lib/tg-go-bot/spam_model.json"
}

// recordSpamText 记录运行时拦截样本（去重 + 上限）
func recordSpamText(text string) {
	if len([]rune(text)) < 4 {
		return
	}
	persistMu.Lock()
	defer persistMu.Unlock()
	for _, t := range runtimeSpam {
		if t == text {
			return
		}
	}
	runtimeSpam = append(runtimeSpam, text)
	if len(runtimeSpam) > persistMaxTexts {
		runtimeSpam = runtimeSpam[len(runtimeSpam)-persistMaxTexts:]
	}
	persistDirty = true
}

// recordRecentSample 记录最近确认拦截样本（AI few-shot 学习用）：
// 任意长度（含 1-2 字试探），去重 + 最新在前 + 上限截断，随 spam_model.json 持久化。
func recordRecentSample(text string) {
	persistMu.Lock()
	defer persistMu.Unlock()
	for _, t := range recentSamples {
		if t == text {
			return
		}
	}
	recentSamples = append([]string{text}, recentSamples...)
	if len(recentSamples) > recentSamplesMax {
		recentSamples = recentSamples[:recentSamplesMax]
	}
	persistDirty = true
}

// ── 管理员投票判定长期记忆（08-07 用户规则：记住管理员的投票建议，以后同样直接处理） ──
// 管理员一票定案（R26）是人工权威结论：判 🚫垃圾 → 同文案以后直接封禁；
// 判 ✅正常 → 同文案以后直接放行。判定持久化（spam_model.json），重启不丢。

const (
	adminVerdictMax = 500 // 每类上限（FIFO 截断，防膨胀）
)

var (
	adminVerdictMu   sync.RWMutex
	adminVerdicts    = map[string]string{} // text -> "spam" / "normal"
	adminVerdictTail = []string{}          // FIFO 顺序（去重用 + 截断用）
)

// recordAdminVerdict 记录管理员判定（"spam"=判垃圾 / "normal"=判正常）。
// 同时写入内存 map + 持久化脏标记（随 spam_model.json 落盘）。
func recordAdminVerdict(text string, verdict string) {
	if text == "" || utf8.RuneCountInString(text) < 2 {
		return
	}
	persistMu.Lock()
	defer persistMu.Unlock()
	adminVerdictMu.Lock()
	defer adminVerdictMu.Unlock()
	if v, ok := adminVerdicts[text]; ok && v == verdict {
		return // 已记录同判定，幂等
	}
	// 已被反方向判定（管理员改判）：覆盖，并从 FIFO 中移除旧位置
	if _, ok := adminVerdicts[text]; ok {
		for i, t := range adminVerdictTail {
			if t == text {
				adminVerdictTail = append(adminVerdictTail[:i], adminVerdictTail[i+1:]...)
				break
			}
		}
	}
	adminVerdicts[text] = verdict
	adminVerdictTail = append(adminVerdictTail, text)
	// FIFO 截断：超出上限时淘汰最旧的
	for len(adminVerdictTail) > adminVerdictMax {
		old := adminVerdictTail[0]
		adminVerdictTail = adminVerdictTail[1:]
		delete(adminVerdicts, old)
	}
	persistDirty = true
	log.Printf("[管理员记忆] 记住判定: %s → %s", truncate(text, 30), verdict)
}

// adminVerdictOf 查询管理员判定（text -> "spam"/"normal"）；无记录返回 ("", false)。
func adminVerdictOf(text string) (string, bool) {
	adminVerdictMu.RLock()
	defer adminVerdictMu.RUnlock()
	v, ok := adminVerdicts[text]
	return v, ok
}

// adminVerdictCounts 统计（日志/测试用）
func adminVerdictCounts() (spam, normal int) {
	adminVerdictMu.RLock()
	defer adminVerdictMu.RUnlock()
	for _, v := range adminVerdicts {
		if v == "spam" {
			spam++
		} else {
			normal++
		}
	}
	return
}

// ── 投票裁决回灌规则（08-09 R50 用户指令：投完票裁决结果要更新规则）──
// 投票确认（管理员一票 或 群友 3 票）后，裁决沉淀为持久化规则（随 spam_model.json 落盘）：
//   VoteSpamWords   判垃圾文案 → 同文案后续直接封禁（不再投票）
//   VoteNormalWords 判正常文案 → 同文案后续直接放行（不再打扰）
//   VoteSpamUsers   判垃圾账号 → 该账号后续任何消息直接封禁（不再投票）
// 与 adminVerdicts 的差别：adminVerdicts 仅管理员一票（人工权威，最优先）；
// 本组规则涵盖社区 3 票共识，且账号维度是「词汇会变，账号不会」（R48）的落地——
// 同一垃圾账号换任何新文案都直封。判正常（改判）会撤销同文案/同账号的垃圾规则。

const voteRuleMax = 500 // 每类上限（FIFO 截断，防膨胀）

var (
	voteRuleMu      sync.RWMutex
	voteSpamWords   = map[string]bool{}
	voteSpamTail    = []string{}
	voteNormalWords = map[string]bool{}
	voteNormalTail  = []string{}
	voteSpamUsers   = map[int64]bool{}
	voteUserTail    = []int64{}
)

// recordVoteSpamWord 记录投票确认判垃圾的文案（去重 + FIFO 上限）
func recordVoteSpamWord(text string) {
	if text == "" || utf8.RuneCountInString(text) < 2 {
		return
	}
	persistMu.Lock()
	defer persistMu.Unlock()
	voteRuleMu.Lock()
	defer voteRuleMu.Unlock()
	if voteSpamWords[text] {
		return
	}
	voteSpamWords[text] = true
	voteSpamTail = append(voteSpamTail, text)
	for len(voteSpamTail) > voteRuleMax {
		old := voteSpamTail[0]
		voteSpamTail = voteSpamTail[1:]
		delete(voteSpamWords, old)
	}
	persistDirty = true
	log.Printf("[裁决回灌] 记住垃圾文案: %s", truncate(text, 30))
}

// removeVoteSpamWord 撤销某文案的垃圾回灌规则（判正常/改判时调用）
func removeVoteSpamWord(text string) {
	persistMu.Lock()
	defer persistMu.Unlock()
	voteRuleMu.Lock()
	defer voteRuleMu.Unlock()
	if !voteSpamWords[text] {
		return
	}
	delete(voteSpamWords, text)
	for i, t := range voteSpamTail {
		if t == text {
			voteSpamTail = append(voteSpamTail[:i], voteSpamTail[i+1:]...)
			break
		}
	}
	persistDirty = true
}

// isVoteSpamWord 查询文案是否被投票确认判垃圾
func isVoteSpamWord(text string) bool {
	voteRuleMu.RLock()
	defer voteRuleMu.RUnlock()
	return voteSpamWords[text]
}

// recordVoteNormalWord 记录投票确认判正常的文案（去重 + FIFO 上限）
func recordVoteNormalWord(text string) {
	if text == "" || utf8.RuneCountInString(text) < 2 {
		return
	}
	persistMu.Lock()
	defer persistMu.Unlock()
	voteRuleMu.Lock()
	defer voteRuleMu.Unlock()
	if voteNormalWords[text] {
		return
	}
	voteNormalWords[text] = true
	voteNormalTail = append(voteNormalTail, text)
	for len(voteNormalTail) > voteRuleMax {
		old := voteNormalTail[0]
		voteNormalTail = voteNormalTail[1:]
		delete(voteNormalWords, old)
	}
	persistDirty = true
}

// isVoteNormalWord 查询文案是否被投票确认判正常（放行）
func isVoteNormalWord(text string) bool {
	voteRuleMu.RLock()
	defer voteRuleMu.RUnlock()
	return voteNormalWords[text]
}

// recordVoteSpamUser 记录投票确认判垃圾的账号（去重 + FIFO 上限）
func recordVoteSpamUser(userID int64) {
	if userID <= 0 {
		return
	}
	persistMu.Lock()
	defer persistMu.Unlock()
	voteRuleMu.Lock()
	defer voteRuleMu.Unlock()
	if voteSpamUsers[userID] {
		return
	}
	voteSpamUsers[userID] = true
	voteUserTail = append(voteUserTail, userID)
	for len(voteUserTail) > voteRuleMax {
		old := voteUserTail[0]
		voteUserTail = voteUserTail[1:]
		delete(voteSpamUsers, old)
	}
	persistDirty = true
	log.Printf("[裁决回灌] 记住垃圾账号: %d", userID)
}

// removeVoteSpamUser 撤销某账号的垃圾回灌规则（判正常/改判时调用）
func removeVoteSpamUser(userID int64) {
	persistMu.Lock()
	defer persistMu.Unlock()
	voteRuleMu.Lock()
	defer voteRuleMu.Unlock()
	if !voteSpamUsers[userID] {
		return
	}
	delete(voteSpamUsers, userID)
	for i, id := range voteUserTail {
		if id == userID {
			voteUserTail = append(voteUserTail[:i], voteUserTail[i+1:]...)
			break
		}
	}
	persistDirty = true
}

// isVoteSpamUser 查询账号是否被投票确认判垃圾
func isVoteSpamUser(userID int64) bool {
	voteRuleMu.RLock()
	defer voteRuleMu.RUnlock()
	return voteSpamUsers[userID]
}

// voteRuleList 导出三类规则（savePersistedModel 落盘用；调用方已持 persistMu）
func voteRuleList() (spamWords, normalWords []string, spamUsers []int64) {
	voteRuleMu.RLock()
	defer voteRuleMu.RUnlock()
	return append([]string(nil), voteSpamTail...), append([]string(nil), voteNormalTail...), append([]int64(nil), voteUserTail...)
}

// ResetVoteRulesForTest 清空裁决回灌规则（黑盒测试隔离用；不置脏标记）
func ResetVoteRulesForTest() {
	voteRuleMu.Lock()
	defer voteRuleMu.Unlock()
	voteSpamWords = map[string]bool{}
	voteSpamTail = nil
	voteNormalWords = map[string]bool{}
	voteNormalTail = nil
	voteSpamUsers = map[int64]bool{}
	voteUserTail = nil
}

// adminVerdictList 导出某类管理员判定文案列表（按 FIFO 顺序）
func adminVerdictList(verdict string) []string {
	adminVerdictMu.RLock()
	defer adminVerdictMu.RUnlock()
	out := make([]string, 0, len(adminVerdictTail))
	for _, t := range adminVerdictTail {
		if adminVerdicts[t] == verdict {
			out = append(out, t)
		}
	}
	return out
}

// recentConfirmedSamples 取最近 N 条确认拦截样本（供 AI 提示词 few-shot）
// 08-05 性能优化：Lock→RLock（AI 每条调用都取，只读操作不需写锁）
func recentConfirmedSamples(n int) []string {
	persistMu.RLock()
	defer persistMu.RUnlock()
	if n > len(recentSamples) {
		n = len(recentSamples)
	}
	out := make([]string, n)
	copy(out, recentSamples[:n])
	return out
}

// loadPersistedModel 启动时加载历史拦截样本：重训贝叶斯 + 重建指纹库 + AI few-shot 样本
func loadPersistedModel() {
	path := modelPath()
	data, err := os.ReadFile(path)
	if err != nil {
		return // 首次运行无文件，静默
	}
	var m persistedModel
	if err := json.Unmarshal(data, &m); err != nil {
		log.Printf("[持久化] 加载失败（忽略）: %v", err)
		return
	}
	loaded := 0
	for _, t := range m.SpamTexts {
		if len([]rune(t)) < 4 {
			continue
		}
		bayes.TrainSpam(t)
		addSpamFingerprint(t)
		loaded++
	}
	// 08-07 管理员判定长期记忆：恢复后同文案直接处理（封禁走指纹+缓存，放行走缓存）
	adminVerdictMu.Lock()
	for _, t := range m.AdminSpamTexts {
		if t == "" {
			continue
		}
		adminVerdicts[t] = "spam"
		adminVerdictTail = append(adminVerdictTail, t)
		addSpamFingerprint(t)
		verdictCacheInst.put(t, "spam", 0.95)
	}
	for _, t := range m.AdminNormalTexts {
		if t == "" {
			continue
		}
		adminVerdicts[t] = "normal"
		adminVerdictTail = append(adminVerdictTail, t)
		verdictCacheInst.put(t, "normal", 0.95)
	}
	adminVerdictMu.Unlock()
	// 08-09 R50：恢复投票裁决回灌规则（判垃圾文案/判正常文案/判垃圾账号）
	voteRuleMu.Lock()
	for _, t := range m.VoteSpamWords {
		if t != "" {
			voteSpamWords[t] = true
			voteSpamTail = append(voteSpamTail, t)
		}
	}
	for _, t := range m.VoteNormalWords {
		if t != "" {
			voteNormalWords[t] = true
			voteNormalTail = append(voteNormalTail, t)
		}
	}
	for _, id := range m.VoteSpamUsers {
		if id != 0 {
			voteSpamUsers[id] = true
			voteUserTail = append(voteUserTail, id)
		}
	}
	voteRuleMu.Unlock()
	recentSamples = m.RecentSamples
	as, an := adminVerdictCounts()
	log.Printf("[持久化] 已加载 %d 条历史拦截样本, %d 条 AI 学习样本, 管理员判定 %d垃圾/%d正常, 裁决回灌 %d文案/%d正常文案/%d账号", loaded, len(recentSamples), as, an, len(m.VoteSpamWords), len(m.VoteNormalWords), len(m.VoteSpamUsers))
}

// savePersistedModel 落盘（原子写；仅在脏或有新样本时执行）
func savePersistedModel() {
	path := modelPath()
	persistMu.Lock()
	defer persistMu.Unlock()
	if !persistDirty {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	spamWords, normalWords, spamUsers := voteRuleList()
	m := persistedModel{
		SpamTexts:        append([]string(nil), runtimeSpam...),
		RecentSamples:    append([]string(nil), recentSamples...),
		AdminSpamTexts:   adminVerdictList("spam"),
		AdminNormalTexts: adminVerdictList("normal"),
		VoteSpamWords:    spamWords,
		VoteNormalWords:  normalWords,
		VoteSpamUsers:    spamUsers,
	}
	data, err := json.Marshal(m)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		return
	}
	persistDirty = false
	log.Printf("[持久化] 已保存 %d 条拦截样本", len(m.SpamTexts))
}

// PersistNow 立即落盘（优雅退出时调用；R11 修复 08-07：此前仅 1 分钟定时器保存，
// 重启前 1 分钟内的拦截样本/贝叶斯/指纹会丢失——同文案重启后漏判实锤）。
func PersistNow() {
	savePersistedModel()
}

// startPersistLoop 定时落盘（1 分钟间隔，脏时写）
func startPersistLoop() {
	startPersistLoopContext(context.Background())
}

func startPersistLoopContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[持久化] 定时保存 panic 已恢复: %v", r)
			}
		}()
		t := time.NewTicker(persistInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				savePersistedModel()
			}
		}
	}()
}
