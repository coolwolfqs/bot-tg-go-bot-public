package tgapi

// R137：回调应答专用通道——全局 Telegram 槽位被审核/删除流量占满时，
// answerCallbackQuery 仍必须能立即获得并发（否则按钮点击无反馈）。

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestCallbackLaneBypassesFullGlobalSlots(t *testing.T) {
	// 占满全局槽位
	for i := 0; i < telegramMaxInFlight; i++ {
		telegramSlots <- struct{}{}
	}
	defer func() {
		for i := 0; i < telegramMaxInFlight; i++ {
			<-telegramSlots
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/botX/answerCallbackQuery", nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := acquireTelegramSlot(req, "answerCallbackQuery"); err != nil {
		t.Fatalf("回调通道应绕过已占满的全局槽位，实际: %v", err)
	}
	releaseTelegramSlot("answerCallbackQuery")

	// 反向对照：普通方法在全局槽位占满时应等待并因超时取消
	if err := acquireTelegramSlot(req, "sendMessage"); err == nil {
		releaseTelegramSlot("sendMessage")
		t.Fatal("普通方法在全局槽位占满时不应立即获得并发")
	}
}
