package moderation

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/punish"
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

)

// persistedModel stores automatic detector samples and weak account history.
// Legacy human-vote fields remain decode-only so startup can discard labels
// whose original decision depended on message and profile context together.
type persistedModel struct {
	SpamTexts []string `json:"spam_texts"`
	// Legacy vote fields are read only so startup can discard their unscoped data.
	RecentSamples    []string `json:"recent_samples,omitempty"`
	AdminSpamTexts   []string `json:"admin_spam_texts,omitempty"`
	AdminNormalTexts []string `json:"admin_normal_texts,omitempty"`
	VoteSpamWords    []string `json:"vote_spam_words,omitempty"`
	VoteNormalWords  []string `json:"vote_normal_words,omitempty"`
	VoteSpamUsers    []int64  `json:"vote_spam_users,omitempty"`
	AdJudgedUsers    []int64  `json:"ad_judged_users,omitempty"` // weak account history for deeper review
}

var (
	persistMu    sync.RWMutex
	runtimeSpam  []string // 运行时增量拦截样本（去重）
	persistDirty bool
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
	return "/opt/tg-unban-bot/spam_model.json"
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

// ── R68 封禁状态记忆（09-23 菲菲 6694332768 实锤） ──────────────────
// 23:42 判 ad → 源群仅禁言 30 分钟（R66 自动解除）+ 跨群封禁；
// 禁言到期后 03:09 换文案「寂寞找个互动男」首条无关键词 → 再次被
// localClearlyNormal 放行。修复：账号级前科记忆——曾被 handleSpam 处置过
// （ad/porn/bayes/联合评分/投票确认均汇聚于此）即持久化记录，后续该账号
// 的消息不再享受「首条本地放行」，进入简介/AI 多信号复核；该历史只提高
// 复核深度，不单独构成垃圾结论或封禁规则。

const adJudgedMax = 5000 // 防膨胀上限（FIFO 截断）

var (
	adJudgedMu   sync.RWMutex
	adJudgedTs   = map[int64]int64{} // userID -> 最近一次判 ad 的 unix 时间戳
	adJudgedTail []int64             // FIFO 顺序（去重 + 截断用）
)

// markAdJudged 记录账号前科（handleSpam 执行处置时调用；仅记首次，刷新时间戳）
func markAdJudged(userID int64) {
	if userID <= 0 {
		return
	}
	persistMu.Lock()
	defer persistMu.Unlock()
	adJudgedMu.Lock()
	defer adJudgedMu.Unlock()
	if _, ok := adJudgedTs[userID]; ok {
		adJudgedTs[userID] = time.Now().Unix()
		return
	}
	adJudgedTs[userID] = time.Now().Unix()
	adJudgedTail = append(adJudgedTail, userID)
	for len(adJudgedTail) > adJudgedMax {
		old := adJudgedTail[0]
		adJudgedTail = adJudgedTail[1:]
		delete(adJudgedTs, old)
	}
	persistDirty = true
	log.Printf("[前科记忆] 记住判ad账号: %d", userID)
}

// wasAdJudged 查询账号是否有判 ad 前科（localClearlyNormal 放行前检查）
func wasAdJudged(userID int64) bool {
	adJudgedMu.RLock()
	defer adJudgedMu.RUnlock()
	_, ok := adJudgedTs[userID]
	return ok
}

// clearAdJudged 清除账号弱上下文历史（例如确认解封后的账号状态清理）。
func clearAdJudged(userID int64) {
	persistMu.Lock()
	defer persistMu.Unlock()
	adJudgedMu.Lock()
	defer adJudgedMu.Unlock()
	if _, ok := adJudgedTs[userID]; !ok {
		return
	}
	delete(adJudgedTs, userID)
	for i, id := range adJudgedTail {
		if id == userID {
			adJudgedTail = append(adJudgedTail[:i], adJudgedTail[i+1:]...)
			break
		}
	}
	persistDirty = true
}

// adJudgedList 导出前科账号（savePersistedModel 落盘用；调用方已持 persistMu）
func adJudgedList() []int64 {
	adJudgedMu.RLock()
	defer adJudgedMu.RUnlock()
	return append([]int64(nil), adJudgedTail...)
}

// ResetAdJudgedForTest 清空前科记忆（测试隔离用；不置脏标记）
func ResetAdJudgedForTest() {
	adJudgedMu.Lock()
	defer adJudgedMu.Unlock()
	adJudgedTs = map[int64]int64{}
	adJudgedTail = nil
}

// ReleaseUserAfterUnban clears per-user escalation state only after a
// confirmed Telegram unban. Shared text rules and firstSeen are preserved.
func ReleaseUserAfterUnban(userID int64) bool {
	changed := wasAdJudged(userID)
	clearAdJudged(userID)
	clearProbeStateForUnban(userID)
	clearNoBanRiskMemory(userID)
	clearProbeWatch(userID)
	punish.ClearWarnCount(userID)
	punish.ClearBanCooldown(userID)
	PersistNow()
	log.Printf("[解封] 已清理账号级升级状态: user=%d", userID)
	return changed
}

// loadPersistedModel 启动时加载历史拦截样本：重训贝叶斯 + 重建指纹库 + AI few-shot 样本
func loadPersistedModel() {
	loadRiskMemory()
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
	loadedSpamTexts := make([]string, 0, len(m.SpamTexts))
	// These legacy labels came from contextual message votes but were stored without the
	// profile/history context that informed each vote. They must not survive as
	// global text/account rules or text-only few-shot samples.
	legacyContextLabels := len(m.RecentSamples) + len(m.AdminSpamTexts) + len(m.AdminNormalTexts) +
		len(m.VoteSpamWords) + len(m.VoteNormalWords) + len(m.VoteSpamUsers)
	for _, t := range m.SpamTexts {
		if len([]rune(t)) < 4 {
			continue
		}
		bayes.TrainSpam(t)
		addSpamFingerprint(t)
		loadedSpamTexts = append(loadedSpamTexts, t)
		loaded++
	}
	// R68：恢复前科记忆（曾判 ad/porn 的账号，重启后仍不享受首条本地放行）
	adJudgedMu.Lock()
	for _, id := range m.AdJudgedUsers {
		if id != 0 {
			adJudgedTs[id] = 1
			adJudgedTail = append(adJudgedTail, id)
		}
	}
	adJudgedMu.Unlock()
	persistMu.Lock()
	runtimeSpam = loadedSpamTexts
	if legacyContextLabels > 0 {
		persistDirty = true
	}
	persistMu.Unlock()
	log.Printf("[持久化] 已加载 %d 条自动拦截样本、%d 条账号弱上下文记录；忽略旧版 %d 条情景投票文本/账号记录", loaded, len(m.AdJudgedUsers), legacyContextLabels)
	if legacyContextLabels > 0 {
		savePersistedModel()
	}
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
	m := persistedModel{
		SpamTexts:     append([]string(nil), runtimeSpam...),
		AdJudgedUsers: adJudgedList(),
	}
	data, err := json.Marshal(m)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := common.GuardedWriteFile(tmp, data, 0o600); err != nil {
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
	flushRiskMemory()
	flushWordHits()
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
