package main

import (
	"bufio"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// loadSetupCredentialsFile (M1 / R181) loads BOT_TOKEN and ALERT_CHAT_ID from
// <dataDir>/bot-setup-credentials.env created by the 8099 Setup Wizard.
// Existing non-empty environment variables take precedence so systemd-managed
// production deployments remain unaffected unless configured via the wizard.
func loadSetupCredentialsFile(dataDir string) int {
	if strings.TrimSpace(dataDir) == "" {
		return 0
	}
	path := filepath.Join(dataDir, "bot-setup-credentials.env")
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()

	allowed := map[string]bool{
		"BOT_TOKEN":     true,
		"ALERT_CHAT_ID": true,
	}
	loaded := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if !allowed[k] || v == "" {
			continue
		}
		if strings.TrimSpace(os.Getenv(k)) == "" {
			_ = os.Setenv(k, v)
			loaded++
		}
	}
	if loaded > 0 {
		log.Printf("[启动] 已从 %s 加载 %d 项向导凭据配置", path, loaded)
	}
	return loaded
}
