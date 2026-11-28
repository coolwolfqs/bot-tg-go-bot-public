package moderation

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sync/atomic"
	"time"

	"tg-go-bot/internal/common"
)

// ── 词表外置 + 热加载（08-09 优化建议 4.2） ─────────────────
//
// 背景：5 张手工词表硬编码在 Go 源码（shortSensitiveWords ~55、fwdProbeWords、
// knownProbeWords、usernameScore、bioScore、shortWhitelist ~200）→ 每次加词都要
// 重新编译+部署（8 月已上线 5 次），部署窗口丢更新。
//
// 方案：wordlists.json 外置覆盖（keyword_patterns/short_sensitive/fwd_probe_words/
// known_probe_words），StartWordlistWatch 每 30s 检查文件变化，热加载零重启
// （AC 自动机重建 ~ms 级，由 common.ApplyKeywordPatterns 负责）。
//
// 并发安全：词表以**只读快照** + atomic.Pointer 发布——热加载时构建新快照后 Store
// 换指针，读者（isShortSensitive / fwdProbe / knownProbe 查表）每次 Load 取当前快照，
// 无锁、无数据竞争（快照发布后不再修改）。

type moderationWordlists struct {
	shortSensitive []string
	fwdProbe       map[string]bool
	knownProbe     map[string]bool
}

// defaultModerationWordlists 内置默认（源码词表）
func defaultModerationWordlists() *moderationWordlists {
	return &moderationWordlists{
		shortSensitive: shortSensitiveWords,
		fwdProbe:       fwdProbeWords,
		knownProbe:     knownProbeWords,
	}
}

var activeWordlists atomic.Pointer[moderationWordlists]

func init() {
	activeWordlists.Store(defaultModerationWordlists())
}

// currentWordlists 当前生效词表快照（原子读，无锁）
func currentWordlists() *moderationWordlists {
	return activeWordlists.Load()
}

// ── 导出（供 scripts/gen_wordlists.go 生成完整模板；运维/测试用） ──
func ExportShortSensitive() []string { return append([]string(nil), shortSensitiveWords...) }
func ExportFwdProbe() []string {
	out := make([]string, 0, len(fwdProbeWords))
	for w := range fwdProbeWords {
		out = append(out, w)
	}
	return out
}
func ExportKnownProbe() []string {
	out := make([]string, 0, len(knownProbeWords))
	for w := range knownProbeWords {
		out = append(out, w)
	}
	return out
}

// WordCoverage 检查一个词已被哪些检测层覆盖（08-09 4.2 新词入表校验：
// 加词前先跑一次，若已有多层覆盖则新增可能冗余；无任何覆盖则说明确有漏网）。
func WordCoverage(w string) []string {
	var layers []string
	wl := currentWordlists()
	if isShortSensitive(w) {
		layers = append(layers, "短敏感词表")
	}
	if wl.fwdProbe[w] {
		layers = append(layers, "转发试探词表(fwdProbeWords)")
	}
	if wl.knownProbe[w] {
		layers = append(layers, "已知试探词表(knownProbeWords)")
	}
	if kw := localKeywordMatch(w); kw != nil {
		layers = append(layers, fmt.Sprintf("AC关键词表(%s %.0f%%)", kw.Category, kw.Confidence*100))
	}
	if containsVariantChar(w) {
		layers = append(layers, "变体字层(knownVariantChars)")
	}
	if _, ok := rareProbeLevel(w); ok {
		layers = append(layers, "生僻字层(rareProbeLevel)")
	}
	if isMeaninglessShort(w) {
		layers = append(layers, "无意义短串层(isMeaninglessShort)")
	}
	if shortWhitelist[w] {
		layers = append(layers, "短词白名单（豁免层，非拦截）")
	}
	return layers
}

// applyWordlistsFromFile 应用外置词表（节非空才替换内置；f=nil → 保持内置）。
// 只构建新快照并原子发布，不阻塞读者。
func applyWordlistsFromFile(f *common.WordlistsFile) {
	wl := defaultModerationWordlists()
	if f != nil {
		if len(f.ShortSensitive) > 0 {
			wl.shortSensitive = f.ShortSensitive
		}
		if len(f.FwdProbeWords) > 0 {
			m := make(map[string]bool, len(f.FwdProbeWords))
			for _, w := range f.FwdProbeWords {
				m[w] = true
			}
			wl.fwdProbe = m
		}
		if len(f.KnownProbeWords) > 0 {
			m := make(map[string]bool, len(f.KnownProbeWords))
			for _, w := range f.KnownProbeWords {
				m[w] = true
			}
			wl.knownProbe = m
		}
	}
	activeWordlists.Store(wl)
}

// StartWordlistWatch 启动词表加载 + 热加载 watcher（main 调用一次）。
// 启动时立即应用文件（若有）；随后每 30s 检查 mtime，变化即重载并重建 AC 自动机。
func StartWordlistWatch() {
	StartWordlistWatchContext(context.Background())
}

// StartWordlistWatchContext binds hot reload to the process lifecycle.
func StartWordlistWatchContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	path := common.WordlistsPath()
	// 启动即应用（文件存在则外置覆盖内置）
	initialInfo, _ := os.Stat(path)
	initialWordlists := common.LoadWordlistsFile()
	applyWordlistsFromFile(initialWordlists)
	if f := initialWordlists; f != nil {
		common.ApplyKeywordPatterns(f.KeywordPatterns)
		log.Printf("[词表] 已加载外置词表 %s（%d 关键词 / %d 短敏感 / %d 转发试探 / %d 已知试探）",
			path, len(f.KeywordPatterns), len(f.ShortSensitive), len(f.FwdProbeWords), len(f.KnownProbeWords))
		// 安全护栏：关键词数远低于内置默认（169）→ 疑似残缺文件，告警提醒
		if len(f.KeywordPatterns) > 0 && len(f.KeywordPatterns) < len(common.KeywordPatterns)/2 {
			log.Printf("[词表] ⚠️ 警告：外置关键词数 %d 远低于内置默认 %d——若是有意整体替换请忽略，否则请用 scripts/gen_wordlists.go 重新生成完整模板",
				len(f.KeywordPatterns), len(common.KeywordPatterns))
		}
	} else {
		log.Printf("[词表] 未找到外置词表 %s，使用内置默认（创建该文件可外置覆盖 + 热加载）", path)
	}

	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[词表] 热加载 watcher panic 已恢复: %v", r)
			}
		}()
		var lastMod, lastFailLogged time.Time
		if initialWordlists != nil && initialInfo != nil {
			lastMod = initialInfo.ModTime()
		}
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				fi, err := os.Stat(path)
				if err != nil {
					if !errors.Is(err, os.ErrNotExist) {
						log.Printf("[词表] ⚠️ 无法检查词表文件 %s: %v", path, err)
					}
					continue
				}
				if fi.ModTime().Equal(lastMod) {
					continue
				}
				f := common.LoadWordlistsFile()
				if f == nil {
					// 不推进 lastMod：权限/属主修复（chown 不改 mtime）后下一周期自动重试，避免永久卡死。
					if !fi.ModTime().Equal(lastFailLogged) {
						lastFailLogged = fi.ModTime()
						log.Printf("[词表] 文件变化但读取/解析失败，保持当前词表，每 30s 自动重试")
					}
					continue
				}
				lastMod = fi.ModTime()
				common.ApplyKeywordPatterns(f.KeywordPatterns)
				applyWordlistsFromFile(f)
				log.Printf("[词表] 热加载完成: %d 关键词 / %d 短敏感 / %d 转发试探 / %d 已知试探（零重启生效）",
					len(f.KeywordPatterns), len(f.ShortSensitive), len(f.FwdProbeWords), len(f.KnownProbeWords))
			}
		}
	}()
}
