package common

import "testing"

func TestSearchKeywordsBasic(t *testing.T) {
	cases := []struct {
		text string
		want int // 期望命中数
	}{
		{"在线滴滴 上门服务", 2},
		{"今天天气不错，适合出去走走", 0},
		{"专业姆狗", 1},
		{"有补课的宝宝吗", 2},
		{"抖音礼物代刷 一单一结 每天收入3500", 4},
		{"洛丽塔妹妹在开", 3},
		{"日常闲聊", 0},
	}
	for _, c := range cases {
		hits := SearchKeywords(c.text)
		if len(hits) != c.want {
			t.Errorf("%q: hits=%d want=%d (%v)", c.text, len(hits), c.want, hits)
		}
	}
}

func TestSearchKeywordsBestConfidence(t *testing.T) {
	// 多关键词命中时取最高置信度
	hits := SearchKeywords("加我微信 兼职刷单")
	if len(hits) < 2 {
		t.Fatalf("期望至少 2 个命中, got %d", len(hits))
	}
	max := 0.0
	for _, h := range hits {
		if h.Confidence > max {
			max = h.Confidence
		}
	}
	// 兼职刷单 0.98 应为最高
	if max < 0.97 {
		t.Errorf("最高置信度应 >= 0.98, got %.2f", max)
	}
}

func TestSearchKeywordsConcurrent(t *testing.T) {
	// 并发安全：AC 自动机只读，可多 goroutine 同时 Search
	done := make(chan bool, 20)
	for i := 0; i < 20; i++ {
		go func() {
			for j := 0; j < 200; j++ {
				SearchKeywords("在线滴滴 兼职刷单 微信 私聊 上门 补课 姆狗 洛丽塔")
			}
			done <- true
		}()
	}
	for i := 0; i < 20; i++ {
		<-done
	}
}

func TestSearchKeywordsNoPanicEmpty(t *testing.T) {
	if hits := SearchKeywords(""); len(hits) != 0 {
		t.Errorf("空文本应无命中, got %d", len(hits))
	}
	if hits := SearchKeywords("abc123"); len(hits) != 0 {
		t.Errorf("纯英文无关键词命中, got %d", len(hits))
	}
}
