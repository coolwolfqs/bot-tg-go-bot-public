package moderation

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

// ═══ R94 图片进 AI（多模态）═══
// 09-29 实锤：网关 qwen3.6-35b-a3b（实际路由 Hermes3.6-35B-A3B）实测支持多模态——
// 用漏判原图直接返回 {"nsfw":true,"category":"porn"}。本组测试覆盖：
// 图片尺寸选择、下载→dataURL、payload 多模态形状、黑盒端到端（图片随消息送 AI）。

// newVisionTestBot 构造指向 httptest mock 的 bot：getMe/getFile 走 /bot<token>/<method>，
// 图片下载走 /file/bot<token>/<path>（bot.GetFileURL 从实例 endpoint 派生）。
func newVisionTestBot(t *testing.T, jpeg []byte) *tgbotapi.BotAPI {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		switch {
		case strings.HasPrefix(path, "file/"):
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(jpeg)
		case strings.HasSuffix(path, "/getMe"):
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"t","username":"tbot"}}`))
		case strings.HasSuffix(path, "/getFile"):
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"ok":true,"result":{"file_id":"fid","file_unique_id":"fu","file_path":"photos/x.jpg"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	bot, err := tgbotapi.NewBotAPIWithClient("123456:test", srv.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatalf("构造测试 bot 失败: %v", err)
	}
	return bot
}

func TestPickVisionPhoto(t *testing.T) {
	big := tgbotapi.PhotoSize{FileID: "big", FileSize: visionPhotoMaxBytes + 1}
	ok := tgbotapi.PhotoSize{FileID: "ok", FileSize: 100 << 10}
	small := tgbotapi.PhotoSize{FileID: "small", FileSize: 10 << 10}

	if p, got := pickVisionPhoto(nil); got || p.FileID != "" {
		t.Fatal("空列表应返回未选中")
	}
	// 优先最大的不超限尺寸
	p, got := pickVisionPhoto([]tgbotapi.PhotoSize{small, ok, big})
	if !got || p.FileID != "ok" {
		t.Fatalf("应选最大不超限尺寸 ok, got %q/%v", p.FileID, got)
	}
	// 全部超限时用最大尺寸（下载读取限额兜底）
	huge1 := tgbotapi.PhotoSize{FileID: "huge1", FileSize: visionPhotoMaxBytes + 2}
	huge2 := tgbotapi.PhotoSize{FileID: "huge2", FileSize: visionPhotoMaxBytes + 100}
	p, got = pickVisionPhoto([]tgbotapi.PhotoSize{huge1, huge2})
	if !got || p.FileID != "huge2" {
		t.Fatalf("全超限应取最大尺寸 huge2, got %q/%v", p.FileID, got)
	}
	// FileSize 未知（0）且无已知合规尺寸：取最后一档
	p, got = pickVisionPhoto([]tgbotapi.PhotoSize{{FileID: "unknown"}, {FileID: "unknown2"}})
	if !got || p.FileID != "unknown2" {
		t.Fatalf("未知体积应取最后一档, got %q/%v", p.FileID, got)
	}
	// 有已知合规尺寸时优先已知（未知体积可能超限，已知的更稳）
	p, got = pickVisionPhoto([]tgbotapi.PhotoSize{small, {FileID: "unknown"}})
	if !got || p.FileID != "small" {
		t.Fatalf("已知合规尺寸优先, got %q/%v", p.FileID, got)
	}
}

func TestFetchPhotoDataURLSuccess(t *testing.T) {
	jpeg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0xFF, 0xD9}
	bot := newVisionTestBot(t, jpeg)
	dataURL, size, err := fetchPhotoDataURL(bot, []tgbotapi.PhotoSize{{FileID: "fid", FileSize: len(jpeg)}})
	if err != nil {
		t.Fatalf("下载应成功: %v", err)
	}
	if !strings.HasPrefix(dataURL, "data:image/jpeg;base64,") {
		t.Fatalf("应为 image/jpeg data URL, got %.40s", dataURL)
	}
	if size != len(jpeg) {
		t.Fatalf("字节数应为 %d, got %d", len(jpeg), size)
	}
}

func TestFetchPhotoDataURLRejectNonImage(t *testing.T) {
	bot := newVisionTestBot(t, []byte("<html>error page</html>"))
	if _, _, err := fetchPhotoDataURL(bot, []tgbotapi.PhotoSize{{FileID: "fid"}}); err == nil {
		t.Fatal("非图片内容应报错降级")
	}
}

// TestAIAnalyzeWithImagesPayload 多模态 payload 形状：user 消息 content 必须是
// parts 数组（text + image_url），且 data URL 原样透传。
func TestAIAnalyzeWithImagesPayload(t *testing.T) {
	var mu sync.Mutex
	var captured map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		json.Unmarshal(body, &captured)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":"{\"category\":\"porn\",\"confidence\":0.95,\"reason\":\"图中暴露\"}"}}]}`))
	}))
	defer srv.Close()

	withAIConfig(t, &common.Config{APIBase: srv.URL, APIKey: "k", AIModel: "m"})

	dataURL := "data:image/jpeg;base64," + strings.Repeat("QUJD", 10)
	result := aiAnalyzeWithSignals("[纯图/无caption]", nil, "测试用户", nil, 0, 0, nil, nil,
		0, false, 0, 0, 0, false, false, "", 0, nil, false, false, false, []string{dataURL})
	if result == nil || result.Category != "porn" {
		t.Fatalf("应返回 porn 判定, got %+v", result)
	}

	mu.Lock()
	defer mu.Unlock()
	msgs, _ := captured["messages"].([]interface{})
	if len(msgs) != 2 {
		t.Fatalf("应有 system+user 两条消息, got %d", len(msgs))
	}
	user, _ := msgs[1].(map[string]interface{})
	parts, ok := user["content"].([]interface{})
	if !ok {
		t.Fatalf("带图时 user content 必须是 parts 数组, got %T", user["content"])
	}
	if len(parts) != 2 {
		t.Fatalf("应为 text+image 两段, got %d", len(parts))
	}
	imgPart, _ := parts[1].(map[string]interface{})
	if imgPart["type"] != "image_url" {
		t.Fatalf("第二段应为 image_url, got %v", imgPart["type"])
	}
	imgURL, _ := imgPart["image_url"].(map[string]interface{})
	if imgURL["url"] != dataURL {
		t.Fatal("data URL 应原样透传")
	}
}

// TestNoImagesPayloadShape 无图时 payload 形状不变（回归：不影响存量纯文本审核）。
func TestNoImagesPayloadShape(t *testing.T) {
	var mu sync.Mutex
	var captured map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		json.Unmarshal(body, &captured)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":"{\"category\":\"normal\",\"confidence\":0.99,\"reason\":\"正常\"}"}}]}`))
	}))
	defer srv.Close()

	withAIConfig(t, &common.Config{APIBase: srv.URL, APIKey: "k", AIModel: "m"})
	if result := aiAnalyze("普通消息", nil, "u", nil, 0, 0, nil, nil, 0, false, 0, 0, 0, false, false, "", 0, nil, false, false); result == nil {
		t.Fatal("纯文本路径应正常")
	}

	mu.Lock()
	defer mu.Unlock()
	msgs, _ := captured["messages"].([]interface{})
	user, _ := msgs[1].(map[string]interface{})
	if _, isArr := user["content"].([]interface{}); isArr {
		t.Fatal("无图时 user content 必须保持字符串（形状回归）")
	}
}
