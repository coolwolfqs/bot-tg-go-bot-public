package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSetupCredentialsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bot-setup-credentials.env")
	content := "# wizard creds\nBOT_TOKEN=123456:AAtesttokenvalue1234567890\nALERT_CHAT_ID=100000001\nIGNORED_KEY=foo\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOT_TOKEN", "")
	t.Setenv("ALERT_CHAT_ID", "")
	t.Setenv("IGNORED_KEY", "")

	n := loadSetupCredentialsFile(dir)
	if n != 2 {
		t.Fatalf("expected 2 loaded keys, got %d", n)
	}
	if os.Getenv("BOT_TOKEN") != "123456:AAtesttokenvalue1234567890" {
		t.Fatalf("unexpected BOT_TOKEN: %q", os.Getenv("BOT_TOKEN"))
	}
	if os.Getenv("ALERT_CHAT_ID") != "100000001" {
		t.Fatalf("unexpected ALERT_CHAT_ID: %q", os.Getenv("ALERT_CHAT_ID"))
	}
	if os.Getenv("IGNORED_KEY") != "" {
		t.Fatalf("disallowed key should not be loaded")
	}
}
