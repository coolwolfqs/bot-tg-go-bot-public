package controlapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/telemetry"
)

// M2 (R182): Built-in scene policy presets, single-group canary apply, and 1-click snapshot rollback.

type PolicyPreset struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Target      string `json:"target"`
	Description string `json:"description"`
	TemplateKey string `json:"templateKey"`
}

var builtinPolicyPresets = []PolicyPreset{
	{
		ID:          "metro-strict",
		Name:        "同城大群严格版",
		Target:      "万人以上同城/综合大群（如北京群）",
		Description: "强化新号试探词、账号签名与团伙爆发护盾，跨群联防默认开启，适合高频广告对抗。",
		TemplateKey: "strict",
	},
	{
		ID:          "standard",
		Name:        "综合交流标准版",
		Target:      "常规千人至万人活跃群",
		Description: "平衡召回与误伤：高置信直封、中置信投票或删+警告、弱信号交 AI 复核。",
		TemplateKey: "standard",
	},
	{
		ID:          "tech-gentle",
		Name:        "技术社区温和版",
		Target:      "开发者/技术交流/工具讨论群",
		Description: "放宽外链与代码片段误伤，降低短词惩罚权重，优先警告而非直封。",
		TemplateKey: "gentle",
	},
	{
		ID:          "observe-only",
		Name:        "新群观察模式",
		Target:      "首次接入新群（7–14 天观察期）",
		Description: "仅记录日志与低风险删除提醒，不触发自动封禁，配合调优台完成冷启动标注。",
		TemplateKey: "observe",
	},
}

type PolicySnapshotMeta struct {
	ID        string `json:"id"`
	CreatedAt string `json:"createdAt"`
	Reason    string `json:"reason"`
	ChatID    int64  `json:"chatId,omitempty"`
	PresetID  string `json:"presetId,omitempty"`
}

func policySnapshotsDir() string {
	return filepath.Join(filepath.Dir(telemetry.DefaultStorePath()), "policy-snapshots")
}

func (s *Server) policyPresetsGet(w http.ResponseWriter, r *http.Request) {
	write(w, http.StatusOK, envelope(map[string]any{
		"presets": builtinPolicyPresets,
	}, common.GetBotSettings().Version))
}

func savePolicySnapshot(dir string, meta PolicySnapshotMeta, settings common.BotSettings) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	payload := map[string]any{
		"meta":     meta,
		"settings": settings,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, meta.ID+".json"), raw, 0o600)
}

func listPolicySnapshots(dir string) []PolicySnapshotMeta {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []PolicySnapshotMeta{}
	}
	var out []PolicySnapshotMeta
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var doc struct {
			Meta PolicySnapshotMeta `json:"meta"`
		}
		if json.Unmarshal(raw, &doc) == nil && doc.Meta.ID != "" {
			out = append(out, doc.Meta)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	if len(out) > 30 {
		out = out[:30]
	}
	return out
}

func (s *Server) policySnapshotsGet(w http.ResponseWriter, r *http.Request) {
	write(w, http.StatusOK, envelope(map[string]any{
		"snapshots": listPolicySnapshots(policySnapshotsDir()),
	}, common.GetBotSettings().Version))
}

func (s *Server) policyCanaryApplyPost(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ChatID   int64  `json:"chatId"`
		PresetID string `json:"presetId"`
		Reason   string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ChatID == 0 || strings.TrimSpace(body.PresetID) == "" {
		write(w, http.StatusBadRequest, map[string]any{"error": "需要提供有效的 chatId 与 presetId"})
		return
	}
	var chosen *PolicyPreset
	for i := range builtinPolicyPresets {
		if builtinPolicyPresets[i].ID == body.PresetID {
			chosen = &builtinPolicyPresets[i]
			break
		}
	}
	if chosen == nil {
		write(w, http.StatusBadRequest, map[string]any{"error": "未知的预设模板: " + body.PresetID})
		return
	}

	current := common.GetBotSettings()
	now := time.Now().UTC()
	snap := PolicySnapshotMeta{
		ID:        "snap-" + strconv.FormatInt(now.Unix(), 10),
		CreatedAt: now.Format(time.RFC3339),
		Reason:    strings.TrimSpace(body.Reason),
		ChatID:    body.ChatID,
		PresetID:  chosen.ID,
	}
	if snap.Reason == "" {
		snap.Reason = "canary_apply:" + chosen.ID
	}
	if err := savePolicySnapshot(policySnapshotsDir(), snap, current); err != nil {
		write(w, http.StatusInternalServerError, map[string]any{"error": "创建回滚快照失败", "detail": err.Error()})
		return
	}

	next := current
	if next.Groups == nil {
		next.Groups = map[string]common.GroupPolicy{}
	}
	key := strconv.FormatInt(body.ChatID, 10)
	ov := next.Groups[key]
	ov.Template = chosen.TemplateKey
	next.Groups[key] = ov

	published, err := common.PublishBotSettings(current.Version, next, "单群灰度应用模板 "+chosen.Name+" -> "+key)
	if err != nil {
		write(w, http.StatusInternalServerError, map[string]any{"error": "保存灰度策略失败", "detail": err.Error()})
		return
	}
	write(w, http.StatusOK, envelope(map[string]any{
		"applied":    true,
		"chatId":     body.ChatID,
		"preset":     chosen,
		"snapshotId": snap.ID,
		"version":    published.Version,
	}, published.Version))
}

func (s *Server) policySnapshotRollbackPost(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || strings.Contains(id, "/") || strings.Contains(id, "..") {
		write(w, http.StatusBadRequest, map[string]any{"error": "无效的快照 ID"})
		return
	}
	raw, err := os.ReadFile(filepath.Join(policySnapshotsDir(), id+".json"))
	if err != nil {
		write(w, http.StatusNotFound, map[string]any{"error": "快照不存在"})
		return
	}
	var doc struct {
		Meta     PolicySnapshotMeta `json:"meta"`
		Settings common.BotSettings `json:"settings"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		write(w, http.StatusInternalServerError, map[string]any{"error": "快照解析失败"})
		return
	}
	curVer := common.GetBotSettings().Version
	published, err := common.PublishBotSettings(curVer, doc.Settings, "回滚至快照 "+id)
	if err != nil {
		write(w, http.StatusInternalServerError, map[string]any{"error": "回滚写入失败", "detail": err.Error()})
		return
	}
	write(w, http.StatusOK, envelope(map[string]any{
		"rolledBack": true,
		"snapshotId": id,
		"version":    published.Version,
	}, published.Version))
}
