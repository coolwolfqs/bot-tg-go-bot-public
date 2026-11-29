package moderation

// R95 规则配置全面审计（09-30 用户要求「对机器人的规则配置进行全面的测试」）
//
// 目标：把「规则配置」当成可验证的输入，做四类审计——
//  1) 结构：schema/类别/置信度/重复/空串
//  2) 卫生：跨表不相交（short ∩ fwd ∩ known = ∅）
//  3) 可达：每条关键词必须能被现行归一化+AC 链真实命中（抓「死词」）
//  4) 契约：置信度 → 处置档（≥0.85 直封 / 0.5-0.85 投票 / <0.5 放行）
//
// 审计对象默认 ../../wordlists.json（仓库），可用 WORDLISTS_AUDIT_PATH 指向
// 其它文件（如生产快照）做漂移审计。

import (
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/risk"
)

func auditWordlistsPath() string {
	if p := strings.TrimSpace(os.Getenv("WORDLISTS_AUDIT_PATH")); p != "" {
		return p
	}
	return "../../wordlists.json"
}

// loadAuditWordlists 载入待审计词表并生效（含 AC 重建），返回文件与清理函数。
func loadAuditWordlists(t *testing.T) *common.WordlistsFile {
	t.Helper()
	path := auditWordlistsPath()
	t.Setenv("WORDLISTS_PATH", path)
	f := common.LoadWordlistsFile()
	if f == nil {
		t.Skipf("词表文件不存在：%s", path)
	}

	orig := currentWordlists()
	origKw := defaultKeywordPatternsSnapshot()
	common.ApplyKeywordPatterns(f.KeywordPatterns)
	applyWordlistsFromFile(f)
	t.Cleanup(func() {
		common.ApplyKeywordPatterns(origKw)
		activeWordlists.Store(orig)
	})
	return f
}

func defaultKeywordPatternsSnapshot() []common.WordlistEntry {
	out := make([]common.WordlistEntry, 0, len(common.KeywordPatterns))
	for _, p := range common.KeywordPatterns {
		out = append(out, common.WordlistEntry{Pattern: p.Pattern, Category: p.Category, Confidence: p.Confidence})
	}
	return out
}

// ── 1. 结构审计 ────────────────────────────────────────────

func TestAuditWordlistSchema(t *testing.T) {
	f := loadAuditWordlists(t)
	validCat := map[string]bool{"ad": true, "porn": true}
	seen := map[string]bool{}
	var problems []string
	for i, p := range f.KeywordPatterns {
		if strings.TrimSpace(p.Pattern) == "" {
			problems = append(problems, "空 pattern @index="+auditItoa(i))
			continue
		}
		if !validCat[p.Category] {
			problems = append(problems, "非法类别 "+p.Pattern+" => "+p.Category)
		}
		if p.Confidence <= 0 || p.Confidence > 1 {
			problems = append(problems, "置信度越界 "+p.Pattern+" => "+auditFtoa(p.Confidence))
		}
		if seen[p.Pattern] {
			problems = append(problems, "重复 pattern: "+p.Pattern)
		}
		seen[p.Pattern] = true
	}
	for _, w := range f.ShortSensitive {
		if strings.TrimSpace(w) == "" {
			problems = append(problems, "short_sensitive 含空串")
		}
	}
	for _, w := range f.FwdProbeWords {
		if strings.TrimSpace(w) == "" {
			problems = append(problems, "fwd_probe_words 含空串")
		}
	}
	for _, w := range f.KnownProbeWords {
		if strings.TrimSpace(w) == "" {
			problems = append(problems, "known_probe_words 含空串")
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		t.Fatalf("词表结构问题 %d 项:\n  %s", len(problems), strings.Join(problems, "\n  "))
	}
	t.Logf("结构审计通过：%d 关键词 / %d 短敏感 / %d 转发试探 / %d 已知试探",
		len(f.KeywordPatterns), len(f.ShortSensitive), len(f.FwdProbeWords), len(f.KnownProbeWords))
}

// ── 2. 卫生审计：跨表不相交 ────────────────────────────────

func TestAuditWordlistCrossTableHygiene(t *testing.T) {
	f := loadAuditWordlists(t)
	short := toSet(f.ShortSensitive)
	fwd := toSet(f.FwdProbeWords)
	known := toSet(f.KnownProbeWords)

	check := func(name string, a, b map[string]bool) {
		var inter []string
		for w := range a {
			if b[w] {
				inter = append(inter, w)
			}
		}
		if len(inter) > 0 {
			sort.Strings(inter)
			t.Errorf("%s 相交（应空集）: %v", name, inter)
		}
	}
	check("short∩fwd", short, fwd)
	check("short∩known", short, known)
	check("fwd∩known", fwd, known)
}

// ── 3. 可达性审计：每条 pattern 都要能真实命中（抓死词）─────

// TestAuditKeywordPatternReachability 逐条把 pattern 自身喂进「归一化+AC」链，
// 必须命中且置信度不低于声明值。抓的是：归一化后形态变化导致 pattern 永远
// 匹配不到（如 CJK 间分隔符被剥离、变体字被映射）——这类是「配置存在但永不生效」。
func TestAuditKeywordPatternReachability(t *testing.T) {
	f := loadAuditWordlists(t)

	type dead struct {
		Pattern    string
		Category   string
		Confidence float64
		Normalized string
		Got        string
	}
	var deadList []dead
	for _, p := range f.KeywordPatterns {
		norm := normalizeForDetection(p.Pattern)
		kw := localKeywordMatch(p.Pattern)
		if kw == nil {
			deadList = append(deadList, dead{p.Pattern, p.Category, p.Confidence, norm, "<无命中>"})
			continue
		}
		// 命中来自同 pattern 或等价归一化形态即可；置信度允许更高（其它重叠词），不允许更低
		if kw.Confidence+1e-9 < p.Confidence {
			deadList = append(deadList, dead{p.Pattern, p.Category, p.Confidence, norm,
				auditFtoa(kw.Confidence) + " (" + strings.Join(kw.MatchedTerms, ",") + ")"})
		}
	}
	if len(deadList) > 0 {
		sort.Slice(deadList, func(i, j int) bool { return deadList[i].Pattern < deadList[j].Pattern })
		var sb strings.Builder
		for _, d := range deadList {
			sb.WriteString("\n  " + d.Pattern + " [" + d.Category + " " + auditFtoa(d.Confidence) + "] 归一化=" + d.Normalized + " 实际=" + d.Got)
		}
		t.Fatalf("关键词不可达/降级 %d 项（配置存在但永不按声明生效）:%s", len(deadList), sb.String())
	}
}

// TestAuditShortSensitiveReachability 短敏感表逐词必须被 isShortSensitive 命中。
func TestAuditShortSensitiveReachability(t *testing.T) {
	f := loadAuditWordlists(t)
	var bad []string
	for _, w := range f.ShortSensitive {
		if !isShortSensitive(w) {
			bad = append(bad, w)
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		t.Fatalf("short_sensitive 不可达 %d 项: %v", len(bad), bad)
	}
}

// TestAuditProbeWordsReachability fwd/known 试探词逐词必须在对应 map 中可查。
func TestAuditProbeWordsReachability(t *testing.T) {
	f := loadAuditWordlists(t)
	cur := currentWordlists()
	var badFwd, badKnown []string
	for _, w := range f.FwdProbeWords {
		if !cur.fwdProbe[w] {
			badFwd = append(badFwd, w)
		}
	}
	for _, w := range f.KnownProbeWords {
		if !cur.knownProbe[w] {
			badKnown = append(badKnown, w)
		}
	}
	if len(badFwd) > 0 {
		t.Errorf("fwd_probe_words 不可达: %v", badFwd)
	}
	if len(badKnown) > 0 {
		t.Errorf("known_probe_words 不可达: %v", badKnown)
	}
}

// ── 4. 契约审计：置信度 → 处置档 ───────────────────────────

// TestAuditConfidenceBandContract 每条关键词的处置档必须与置信度一致：
//
//	≥0.85 → Restrict（直封）；0.5–0.85 → Review（投票）；<0.5 → Allow（放行）。
//
// 同时报告各档分布，防止误把投票档词塞进直封档（或反之）。
func TestAuditConfidenceBandContract(t *testing.T) {
	f := loadAuditWordlists(t)
	policy := risk.DefaultPolicy()
	counts := map[risk.Disposition]int{}
	var violations []string
	for _, p := range f.KeywordPatterns {
		sig, ok := keywordSignal(&common.AnalysisResult{Category: p.Category, Confidence: p.Confidence, MatchedTerms: []string{p.Pattern}})
		if !ok {
			violations = append(violations, p.Pattern+" => 无信号")
			continue
		}
		got := policy.Assess(sig).Disposition
		counts[got]++
		want := risk.Allow
		switch {
		case p.Confidence >= 0.85:
			want = risk.Restrict
		case p.Confidence >= 0.5:
			want = risk.Review
		}
		if got != want {
			violations = append(violations, p.Pattern+" conf="+auditFtoa(p.Confidence)+" got="+string(got)+" want="+string(want))
		}
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("置信度档位不一致 %d 项:\n  %s", len(violations), strings.Join(violations, "\n  "))
	}
	t.Logf("档位分布：直封(Restrict)=%d 投票(Review)=%d 放行(Allow)=%d",
		counts[risk.Restrict], counts[risk.Review], counts[risk.Allow])
}

// TestAuditBrokerFamilyReachable 资源/能量中介家族（R95 实锤）在生效词表中必须达直拦档，
// 且「引用频道广告 + 正常评论」合并后的整句也要命中。用 WORDLISTS_AUDIT_PATH 指向生产
// 快照即可对已部署词表做回放测试（部署后验收）。
func TestAuditBrokerFamilyReachable(t *testing.T) {
	loadAuditWordlists(t)
	for _, w := range []string{"渠道已开", "能量资源", "资源对接", "资源批发", "能量收购", "资源经理", "资源供应", "能量批发", "资源变现"} {
		kw := localKeywordMatch(w)
		if kw == nil || kw.Confidence < 0.85 {
			t.Fatalf("%s 未达直拦档（≥0.85）: %+v", w, kw)
		}
	}
	merged := "🔥 SoHu能量资源批发｜高价收购 资源经理：@SoHuZiYuan\n[引用] 渠道已开，能量资源快速对接！"
	if kw := localKeywordMatch(merged); kw == nil || kw.Confidence < 0.85 {
		t.Fatalf("实锤整句（合并引用后）未达直拦档: %+v", kw)
	}
}

// ── 工具 ──────────────────────────────────────────────────

func toSet(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func auditItoa(i int) string { return strconv.Itoa(i) }

func auditFtoa(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }
