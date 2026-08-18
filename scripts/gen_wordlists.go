//go:build ignore

// gen_wordlists 从内置词表生成完整 wordlists.json 模板（一次性工具）。
// 用法: go run ./scripts/gen_wordlists.go > wordlists.json
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/moderation"
)

func main() {
	f := common.WordlistsFile{}
	for _, p := range common.KeywordPatterns {
		f.KeywordPatterns = append(f.KeywordPatterns, common.WordlistEntry{Pattern: p.Pattern, Category: p.Category, Confidence: p.Confidence})
	}
	f.ShortSensitive = moderation.ExportShortSensitive()
	f.FwdProbeWords = moderation.ExportFwdProbe()
	f.KnownProbeWords = moderation.ExportKnownProbe()

	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(string(data))
}
