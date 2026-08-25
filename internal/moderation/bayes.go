package moderation

import (
	"context"
	"log"
	"math"
	"sync"

	"tg-go-bot/internal/punish"
)

// ── 朴素贝叶斯垃圾分类器（概率统计算法） ─────────────────
//
// 原理：贝叶斯定理 P(spam|text) ∝ P(spam) × Π P(token|spam)
// 用 log-odds 形式避免下溢：
//   score = Σ log( P(t|spam) / P(t|ham) ) + log( P(spam)/P(ham) )
//
// 特征：字符 bigram（哈希到固定桶），对谐音/字序变体鲁棒。
// 学习：内置样本初始化 + 运行时增量（拦截的垃圾自动强化模型）。
// 性能：O(文本长度) 查概率表，微秒级，比 AI 快 4-5 个数量级。
//
// 平滑：拉普拉斯平滑（+1）避免零概率。

const (
	bayesBuckets     = 1 << 16 // 特征桶数（bigram 哈希空间）
	bayesThreshold   = 1.0     // log-odds 阈值：超过判定垃圾
	bayesMinEvidence = 3       // 08-09 R41：垃圾主导 bigram 最小证据量（防常用字过泛化误杀）
)

type BayesClassifier struct {
	mu         sync.RWMutex
	spamCnt    [bayesBuckets]int // bigram → spam 计数
	hamCnt     [bayesBuckets]int // bigram → ham 计数
	spamTotal  int               // spam 特征总数
	hamTotal   int               // ham 特征总数
	spamMsgCnt int               // 垃圾样本条数
	hamMsgCnt  int               // 正常样本条数
}

var (
	bayes     = &BayesClassifier{}
	bayesOnce sync.Once
)

// BayesInit 初始化（幂等，进程生命周期一次）
func BayesInit() {
	BayesInitContext(context.Background())
}

// BayesInitContext initializes the classifier and binds its persistence
// loops to the bot lifecycle. It remains lazy because tests and embedders may
// use the classifier without constructing the full bot process.
func BayesInitContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	bayesOnce.Do(func() { bayesInit(ctx) })
}

// bigramHash bigram → 桶索引
func bigramHash(b []rune) uint32 {
	h := uint32(2166136261)
	for _, r := range b {
		h ^= uint32(r)
		h *= 16777619
	}
	return h & (bayesBuckets - 1)
}

// textBigrams 文本 → bigram 特征（CJK/字母/数字，忽略符号）
func textBigrams(text string) [][2]rune {
	runes := []rune(text)
	var clean []rune
	for _, r := range runes {
		if isTokenRune(r) {
			clean = append(clean, r)
		}
	}
	var bigrams [][2]rune
	for i := 0; i+1 < len(clean); i++ {
		bigrams = append(bigrams, [2]rune{clean[i], clean[i+1]})
	}
	// 单字符也算特征（短文本）
	if len(clean) == 1 {
		bigrams = append(bigrams, [2]rune{clean[0], 0})
	}
	return bigrams
}

// TrainSpam 增量训练垃圾样本
func (b *BayesClassifier) TrainSpam(text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spamMsgCnt++
	for _, bg := range textBigrams(text) {
		b.spamCnt[bigramHash(bg[:])]++
		b.spamTotal++
	}
}

// TrainHam 增量训练正常样本
func (b *BayesClassifier) TrainHam(text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.hamMsgCnt++
	for _, bg := range textBigrams(text) {
		b.hamCnt[bigramHash(bg[:])]++
		b.hamTotal++
	}
}

// Score log-odds 分数：>0 倾向垃圾，越大越垃圾
func (b *BayesClassifier) Score(text string) float64 {
	score, _ := b.Evaluate(text)
	return score
}

// Evaluate 一次特征提取、一次读锁同时返回分数和证据数，供审核热路径使用。
func (b *BayesClassifier) Evaluate(text string) (float64, int) {
	bigrams := textBigrams(text)
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.spamTotal == 0 || b.hamTotal == 0 {
		return 0, 0
	}
	// 先验：log(P(spam)/P(ham))
	prior := math.Log(float64(b.spamMsgCnt+1)) - math.Log(float64(b.hamMsgCnt+1))
	score := prior
	vocab := float64(bayesBuckets)
	evidence := 0
	for _, bg := range bigrams {
		idx := bigramHash(bg[:])
		spamCount, hamCount := b.spamCnt[idx], b.hamCnt[idx]
		// 两侧都没有观察到的特征没有判别力。此前仅比较平滑后的概率，
		// 会因 spamTotal/hamTotal 不相等把所有新二元组偏向样本较少的一侧，
		// 让正常新句子凭空累积垃圾 evidence。
		if spamCount == 0 && hamCount == 0 {
			continue
		}
		pSpam := (float64(spamCount) + 1) / (float64(b.spamTotal) + vocab)
		pHam := (float64(hamCount) + 1) / (float64(b.hamTotal) + vocab)
		score += math.Log(pSpam / pHam)
		if spamCount > hamCount && pSpam > pHam {
			evidence++
		}
	}
	return score, evidence
}

// SpamEvidenceCount 文本中「垃圾主导」bigram 的数量（pSpam > pHam）。
// 08-09 R41 精准修复：Score 是 bigram log-odds 求和，单个常用字 bigram（如 风口）
// 被垃圾文本训练后就会抬高分数——训练「最新风口...」后，正常句「站在风口浪尖上的人」
// score 达 1.8 会误封禁。要求最小证据量：真垃圾变体共享 ≥3 个垃圾主导 bigram，
// 正常文本只共享 1-2 个（分离度实测：垃圾 6-8 个 vs 正常 0-2 个）。
func (b *BayesClassifier) SpamEvidenceCount(text string) int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.spamTotal == 0 || b.hamTotal == 0 {
		return 0
	}
	vocab := float64(bayesBuckets)
	n := 0
	for _, bg := range textBigrams(text) {
		idx := bigramHash(bg[:])
		spamCount, hamCount := b.spamCnt[idx], b.hamCnt[idx]
		if spamCount == 0 && hamCount == 0 {
			continue
		}
		pSpam := (float64(spamCount) + 1) / (float64(b.spamTotal) + vocab)
		pHam := (float64(hamCount) + 1) / (float64(b.hamTotal) + vocab)
		if spamCount > hamCount && pSpam > pHam {
			n++
		}
	}
	return n
}

// BayesEvidenceCount 供检测链使用（线程安全）
func BayesEvidenceCount(text string) int {
	return bayes.SpamEvidenceCount(text)
}

func BayesEvaluate(text string) (float64, int) { return bayes.Evaluate(text) }

// IsSpam 判定是否垃圾
func (b *BayesClassifier) IsSpam(text string) bool {
	return b.Score(text) > bayesThreshold
}

// BayesScore 供检测链使用（线程安全）
func BayesScore(text string) float64 {
	return bayes.Score(text)
}

// BayesIsSpam 供检测链使用
func BayesIsSpam(text string) bool {
	return bayes.IsSpam(text)
}

// bayesInit 内置训练样本（来自历史拦截经验 + 用户反馈）
func bayesInit(ctx context.Context) {
	spamSamples := []string{
		"在线滴滴 上门服务 私聊",
		"专业姆狗 收M",
		"本群停用，来这里搜索想要的资源 @example_search_group",
		"洛丽塔妹妹在开",
		"有补课的宝宝吗",
		"凎就完了",
		"北京财经学院毕业",
		"口袋空空，连最基本的生活都撑不住",
		"抖音礼物代刷，工资一单一结算，每天收入3500",
		"鬼马少女，元气爆棚",
		"白幼瘦 可盐可甜 欢迎私聊",
		"顶美纯欲天花板 同城付",
		"个人开课 有需要的来",
		"假钞 包过验钞机",
		"高颜值妹妹 空降 私聊",
		"鲲鹏精品假钞出货 担保群",
		"会洗mi的来 日入上w",
		"欧洲五大联赛足球红单推荐 天天收米",
	}
	hamSamples := []string{
		"今天天气不错，适合出去走走",
		"有人周末一起打球吗",
		"golang 的 channel 和 goroutine 怎么配合使用",
		"新开的火锅店味道不错，推荐大家去试试",
		"出二手 iPhone 15 256G 国行，4500 出",
		"明天要开会，记得提前准备材料",
		"周末去哪玩比较好？大家推荐一下",
		"这个视频太好笑了，哈哈哈哈",
		"有人知道附近哪家修车好",
		"地铁三号线现在人多吗",
		"楼下新开的奶茶店买一送一",
		"今天加班到很晚，好累啊",
	}
	for _, s := range spamSamples {
		bayes.TrainSpam(s)
	}
	for _, h := range hamSamples {
		bayes.TrainHam(h)
	}
	log.Printf("[贝叶斯] 初始化完成: %d 垃圾样本 / %d 正常样本", len(spamSamples), len(hamSamples))

	// 加载历史拦截样本（重训贝叶斯 + 重建指纹库）+ 启动定时落盘
	loadPersistedModel()
	startPersistLoopContext(ctx)
	// 账号试探计数（L4）：跨重启持久化，换词试探第 2 次起直接封禁
	ensureProbeStateLoaded()
	startProbePersistLoopContext(ctx)
	// 自动警告计数（08-06）：跨重启持久化，72h 内 ≥3 次删除+警告 → 升级封禁
	punish.LoadWarnState()
	punish.StartWarnPersistLoopContext(ctx)
}

// trainBayesOnSpam 运行时增量：拦截垃圾时强化模型
func trainBayesOnSpam(text string) {
	if len([]rune(text)) < 4 {
		return
	}
	bayes.TrainSpam(text)
	recordSpamText(text)
}

// trainBayesOnHam 运行时增量：高置信 normal 放行时回灌正常样本（08-09 R41 修正）。
// 原学习环只训垃圾不训正常 → 常用字 bigram（转发/大家/新闻）只在垃圾侧出现 →
// 漂移成垃圾特征，误杀正常句（黑盒实测：训练 20 条垃圾后「转发一条新闻给大家看看」
// score 2.5 ev=3 被拦截）。对称学习让常用 bigram 在两侧都计数 → 保持中性。
// 只在「AI 高置信 normal + 无可疑信号」时回灌（AI 弱兜底可能误判垃圾为 normal，
// 但该消息本就不会被本地拦截，回灌风险低于漂移风险）。
func trainBayesOnHam(text string) {
	if len([]rune(text)) < 4 {
		return
	}
	bayes.TrainHam(text)
}
