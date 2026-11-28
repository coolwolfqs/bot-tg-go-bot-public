package tgapi

import (
	"errors"
	"strings"
	"testing"
)

func TestSanitizeErrorRedactsBotTokenURL(t *testing.T) {
	raw := `Post "https://api.telegram.org/bot123456:SECRETVALUE/getChatAdministrators": EOF`
	got := SanitizeError(errors.New(raw))
	if strings.Contains(got, "123456:SECRETVALUE") || strings.Contains(got, "SECRETVALUE") {
		t.Fatalf("token leaked: %s", got)
	}
	if !strings.Contains(got, "REDACTED") || !strings.Contains(got, "EOF") {
		t.Fatalf("sanitization lost diagnostic context: %s", got)
	}
}

func TestTelegramRequestErrorRetainsSafeCause(t *testing.T) {
	err := telegramRequestError("banChatMember", errors.New(`Post "https://api.telegram.org/bot123456:SECRET/getChat": EOF`))
	if err == nil || !strings.Contains(err.Error(), "EOF") {
		t.Fatalf("request cause was lost: %v", err)
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("request error leaked bot token: %v", err)
	}
}
