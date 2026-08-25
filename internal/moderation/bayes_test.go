package moderation

import (
	"testing"
	"time"
)

// 贝叶斯：训练后垃圾命中
func TestBayesSpamDetection(t *testing.T) {
	BayesInit()
	spamCases := []string{
		"在线滴滴 私聊",
		"专业姆狗 收M",
		"本群停用，来这里搜索想要的资源",
		"洛丽塔妹妹在开",
		"有补课的宝宝吗",
		"凎就完了",
	}
	for _, s := range spamCases {
		if !bayes.IsSpam(s) {
			t.Errorf("垃圾「%s」应命中, score=%.2f", s, bayes.Score(s))
		}
	}
}

// 贝叶斯：正常消息不误杀
func TestBayesNoFalsePositive(t *testing.T) {
	BayesInit()
	hamCases := []string{
		"今天天气不错，适合出去走走",
		"有人周末一起打球吗",
		"golang 的 channel 和 goroutine 怎么配合使用",
		"新开的火锅店味道不错",
		"地铁三号线现在人多吗",
	}
	for _, s := range hamCases {
		if bayes.IsSpam(s) {
			t.Errorf("正常「%s」不应误杀, score=%.2f", s, bayes.Score(s))
		}
	}
}

// 贝叶斯：增量学习（新垃圾样本强化）
func TestBayesIncremental(t *testing.T) {
	BayesInit()
	// 用没训练过的新垃圾变体
	newSpam := "代刷抖币 一单一结 日入过万"
	before := bayes.Score(newSpam)
	bayes.TrainSpam(newSpam)
	after := bayes.Score(newSpam)
	if after <= before {
		t.Errorf("训练后 score 应提升: before=%.2f after=%.2f", before, after)
	}
}

// 贝叶斯性能：1000 次判定
func TestBayesPerf(t *testing.T) {
	BayesInit()
	text := "本群停用，来这里搜索想要的资源🔞👉 @example_search_group"
	start := time.Now()
	for i := 0; i < 1000; i++ {
		bayes.Score(text)
	}
	cost := time.Since(start)
	t.Logf("1000 次贝叶斯判定: %v (单次 %v)", cost, cost/1000)
	if cost > 100*time.Millisecond {
		t.Errorf("贝叶斯太慢: %v", cost)
	}
}

// 贝叶斯并发安全（race）
func TestBayesConcurrent(t *testing.T) {
	BayesInit()
	done := make(chan bool, 10)
	for i := 0; i < 10; i++ {
		go func() {
			for j := 0; j < 100; j++ {
				bayes.Score("在线滴滴 上门 私聊")
				bayes.TrainSpam("新垃圾样本" + string(rune('a'+j%26)))
			}
			done <- true
		}()
	}
	for i := 0; i < 10; i++ {
		<-done
	}
}
