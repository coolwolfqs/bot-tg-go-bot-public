//go:build ignore

// check_words 新词入表校验（08-09 4.2）：加词前检查该词已被哪些检测层覆盖。
// 用法: go run ./scripts/check_words.go 洗咪 面附 头课 白虎 新词X
package main

import (
	"fmt"
	"os"

	"tg-go-bot/internal/moderation"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("用法: go run ./scripts/check_words.go <词1> <词2> ...")
		fmt.Println("说明: 输出每个词已被哪些检测层覆盖；无任何覆盖 = 确有漏网，值得入表。")
		os.Exit(0)
	}
	for _, w := range os.Args[1:] {
		layers := moderation.WordCoverage(w)
		if len(layers) == 0 {
			fmt.Printf("%s: ❌ 无任何层覆盖（漏网，可入表）\n", w)
		} else {
			fmt.Printf("%s: ✅ 已被覆盖:\n", w)
			for _, l := range layers {
				fmt.Printf("    - %s\n", l)
			}
		}
	}
}
