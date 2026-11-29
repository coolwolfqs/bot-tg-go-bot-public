package controlapi

import (
	"bufio"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"tg-go-bot/internal/common"
	"tg-go-bot/internal/telemetry"
)

// P0-P2 (R180): Group discovery + 1-2 week MECE Calibration & Tuning Control API.

type DiscoveredGroup struct {
	ChatID    int64  `json:"chatId"`
	Name      string `json:"name"`
	Managed   bool   `json:"managed"`
	NoBan     bool   `json:"noBan"`
	Template  string `json:"template,omitempty"`
	AdminHint string `json:"adminHint"`
}

func (s *Server) groupsDiscover(w http.ResponseWriter, r *http.Request) {
	cfg := common.GetConfig()
	settings := common.GetBotSettings()
	seen := map[int64]DiscoveredGroup{}
	if cfg != nil {
		for _, g := range cfg.ManagedGroups {
			tpl := "standard"
			if gs, ok := settings.Groups[strconv.FormatInt(g.ID, 10)]; ok && gs.Template != "" {
				tpl = gs.Template
			}
			seen[g.ID] = DiscoveredGroup{
				ChatID:    g.ID,
				Name:      g.Name,
				Managed:   true,
				Template:  tpl,
				AdminHint: "configured",
			}
		}
	}
	list := make([]DiscoveredGroup, 0, len(seen))
	for _, g := range seen {
		list = append(list, g)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ChatID < list[j].ChatID })
	write(w, http.StatusOK, envelope(map[string]any{
		"groups": list,
		"total":  len(list),
	}, settings.Version))
}

type CalibrationCycle struct {
	ID        string `json:"id"`
	ChatID    int64  `json:"chatId"`
	GroupName string `json:"groupName,omitempty"`
	Days      int    `json:"days"`
	Reason    string `json:"reason"`
	Status    string `json:"status"`
	StartedAt string `json:"startedAt"`
	EndsAt    string `json:"endsAt"`
}

type CalibrationLabel struct {
	SampleID  string `json:"sampleId"`
	ChatID    int64  `json:"chatId,omitempty"`
	Label     string `json:"label"` // ad | normal | insufficient
	Note      string `json:"note,omitempty"`
	Reviewer  string `json:"reviewer,omitempty"`
	MECEDim   string `json:"meceDim,omitempty"`
	LabeledAt string `json:"labeledAt"`
}

type CalibrationSample struct {
	SampleID            string         `json:"sampleId"`
	Stratum             string         `json:"stratum"`
	At                  string         `json:"at"`
	ChatID              int64          `json:"chatId"`
	UserID              int64          `json:"userId"`
	MessageID           int            `json:"messageId,omitempty"`
	EventType           string         `json:"eventType"`
	Action              string         `json:"action,omitempty"`
	Outcome             string         `json:"outcome,omitempty"`
	RuleID              string         `json:"ruleId,omitempty"`
	MECEDim             string         `json:"meceDim"`
	ContextSnapshot     map[string]any `json:"contextSnapshot,omitempty"`
	ModelCategory       string         `json:"modelCategory,omitempty"`
	ModelConfidence     float64        `json:"modelConfidence,omitempty"`
	ModelDegraded       bool           `json:"modelDegraded,omitempty"`
	HumanLabel          string         `json:"humanLabel,omitempty"`
	HumanNote           string         `json:"humanNote,omitempty"`
	Reviewer            string         `json:"reviewer,omitempty"`
	StrategyFingerprint string         `json:"strategyFingerprint,omitempty"`
}

var calibrationMu sync.Mutex

func calibrationDataDir() string {
	return filepath.Dir(telemetry.DefaultStorePath())
}

func calibrationCyclesPath() string {
	return filepath.Join(calibrationDataDir(), "calibration-cycles.json")
}

func calibrationLabelsPath() string {
	return filepath.Join(calibrationDataDir(), "calibration-labels.jsonl")
}

func mapRuleToMECEDim(ruleID string, payload map[string]any) string {
	r := strings.ToLower(strings.TrimSpace(ruleID))
	switch {
	case strings.HasPrefix(r, "profile."):
		return "账号画像"
	case strings.HasPrefix(r, "behavior."), r == "content.probe":
		return "行为序列"
	case payload != nil && (boolField(payload, "hasPhoto") || boolField(payload, "isForward") || boolField(payload, "isEdited")):
		return "媒体载体"
	case strings.HasPrefix(r, "keyword."), strings.HasPrefix(r, "content."), strings.HasPrefix(r, "ai."):
		return "内容本体"
	default:
		return "群组模板"
	}
}

func boolField(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	b, _ := m[key].(bool)
	return b
}

func loadCalibrationCycles(path string) []CalibrationCycle {
	raw, err := os.ReadFile(path)
	if err != nil {
		return []CalibrationCycle{}
	}
	var out []CalibrationCycle
	if json.Unmarshal(raw, &out) != nil {
		return []CalibrationCycle{}
	}
	return out
}

func saveCalibrationCycles(path string, cycles []CalibrationCycle) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cycles, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func loadCalibrationLabels(path string) map[string]CalibrationLabel {
	out := map[string]CalibrationLabel{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		var lbl CalibrationLabel
		if json.Unmarshal(sc.Bytes(), &lbl) == nil && lbl.SampleID != "" {
			out[lbl.SampleID] = lbl
		}
	}
	return out
}

func appendCalibrationLabel(path string, lbl CalibrationLabel) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(lbl)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(raw, '\n'))
	return err
}

func (s *Server) calibrationCyclesGet(w http.ResponseWriter, r *http.Request) {
	calibrationMu.Lock()
	cycles := loadCalibrationCycles(calibrationCyclesPath())
	calibrationMu.Unlock()
	write(w, http.StatusOK, envelope(map[string]any{"cycles": cycles}, common.GetBotSettings().Version))
}

func (s *Server) calibrationCyclesCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ChatID int64  `json:"chatId"`
		Days   int    `json:"days"`
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		write(w, http.StatusBadRequest, map[string]any{"error": "请求体无效"})
		return
	}
	if body.Days < 1 || body.Days > 30 {
		body.Days = 7
	}
	if strings.TrimSpace(body.Reason) == "" {
		body.Reason = "routine_calibration"
	}
	now := time.Now().UTC()
	cycle := CalibrationCycle{
		ID:        "cal-" + strconv.FormatInt(now.Unix(), 10),
		ChatID:    body.ChatID,
		GroupName: common.GetGroupName(body.ChatID),
		Days:      body.Days,
		Reason:    strings.TrimSpace(body.Reason),
		Status:    "active",
		StartedAt: now.Format(time.RFC3339),
		EndsAt:    now.AddDate(0, 0, body.Days).Format(time.RFC3339),
	}
	calibrationMu.Lock()
	cycles := loadCalibrationCycles(calibrationCyclesPath())
	cycles = append([]CalibrationCycle{cycle}, cycles...)
	if len(cycles) > 50 {
		cycles = cycles[:50]
	}
	err := saveCalibrationCycles(calibrationCyclesPath(), cycles)
	calibrationMu.Unlock()
	if err != nil {
		write(w, http.StatusInternalServerError, map[string]any{"error": "保存校准周期失败", "detail": err.Error()})
		return
	}
	write(w, http.StatusCreated, envelope(cycle, common.GetBotSettings().Version))
}

func loadCalibrationSamples(eventsPath, labelsPath string, chatFilter int64, stratumFilter string, unlabeledOnly bool, limit int) ([]CalibrationSample, error) {
	labels := loadCalibrationLabels(labelsPath)
	f, err := os.Open(eventsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return []CalibrationSample{}, nil
		}
		return nil, err
	}
	defer f.Close()

	var events []telemetry.Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for sc.Scan() {
		var ev telemetry.Event
		if json.Unmarshal(sc.Bytes(), &ev) == nil {
			events = append(events, ev)
		}
	}
	modelByCorr := map[string]telemetry.Event{}
	for _, ev := range events {
		if ev.Type == "model_observation" && ev.CorrelationID != "" {
			modelByCorr[ev.CorrelationID] = ev
		}
	}

	seen := make(map[string]bool)
	var out []CalibrationSample
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.Type != "decision" && ev.Type != "message_allow" && ev.Type != "appeal" {
			continue
		}
		if chatFilter != 0 && ev.ChatID != chatFilter {
			continue
		}
		stratum := ev.Type
		if ev.Type == "decision" {
			stratum = "decision_" + ev.Action
		} else if ev.Type == "message_allow" {
			if ev.Payload["sampleKind"] != "random_allow" && (boolField(ev.Payload, "isNewcomer") || boolField(ev.Payload, "isForward") || boolField(ev.Payload, "hasPhoto")) {
				stratum = "allow_risky"
			} else if ev.Payload["sampleKind"] == "random_allow" {
				stratum = "allow_random"
			} else {
				stratum = "allow_legacy"
			}
		}
		if stratumFilter != "" && stratum != stratumFilter {
			continue
		}
		sid := ev.EventID
		if sid == "" {
			sid = ev.Type + "-" + strconv.FormatInt(ev.ChatID, 10) + "-" + strconv.Itoa(ev.MessageID)
		}
		if seen[sid] {
			continue
		}
		seen[sid] = true
		lbl, hasLbl := labels[sid]
		if unlabeledOnly && hasLbl {
			continue
		}
		ruleID, _ := ev.Payload["ruleId"].(string)
		if ruleID == "" && ev.Detail != "" {
			ruleID = strings.Split(ev.Detail, ";")[0]
		}
		sample := CalibrationSample{
			SampleID:            sid,
			Stratum:             stratum,
			At:                  ev.At,
			ChatID:              ev.ChatID,
			UserID:              ev.UserID,
			MessageID:           ev.MessageID,
			EventType:           ev.Type,
			Action:              ev.Action,
			Outcome:             ev.Outcome,
			RuleID:              ruleID,
			MECEDim:             mapRuleToMECEDim(ruleID, ev.Payload),
			ContextSnapshot:     ev.Payload,
			StrategyFingerprint: ev.StrategyFingerprint,
		}
		if m, ok := modelByCorr[ev.CorrelationID]; ok {
			sample.ModelCategory = m.ModelCategory
			sample.ModelConfidence = m.ModelConfidence
			sample.ModelDegraded = m.Outcome == "fallback" || m.Outcome == "error" || m.Outcome == "timeout"
		}
		if hasLbl {
			sample.HumanLabel = lbl.Label
			sample.HumanNote = lbl.Note
			sample.Reviewer = lbl.Reviewer
			if lbl.MECEDim != "" {
				sample.MECEDim = lbl.MECEDim
			}
		}
		out = append(out, sample)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *Server) calibrationSamplesGet(w http.ResponseWriter, r *http.Request) {
	var chatFilter int64
	if raw := strings.TrimSpace(r.URL.Query().Get("chatId")); raw != "" {
		chatFilter, _ = strconv.ParseInt(raw, 10, 64)
	}
	stratum := strings.TrimSpace(r.URL.Query().Get("stratum"))
	unlabeledOnly := r.URL.Query().Get("unlabeledOnly") == "true" || r.URL.Query().Get("unlabeledOnly") == "1"
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v >= 1 && v <= 500 {
			limit = v
		}
	}
	samples, err := loadCalibrationSamples(telemetry.DefaultStorePath(), calibrationLabelsPath(), chatFilter, stratum, unlabeledOnly, limit)
	if err != nil {
		write(w, http.StatusServiceUnavailable, map[string]any{"error": "样本加载失败", "detail": err.Error()})
		return
	}
	write(w, http.StatusOK, envelope(map[string]any{"samples": samples, "total": len(samples)}, common.GetBotSettings().Version))
}

func (s *Server) calibrationSampleLabelPost(w http.ResponseWriter, r *http.Request) {
	sampleID := strings.TrimSpace(r.PathValue("sampleId"))
	if sampleID == "" {
		write(w, http.StatusBadRequest, map[string]any{"error": "sampleId 不能为空"})
		return
	}
	var body struct {
		ChatID   int64  `json:"chatId"`
		Label    string `json:"label"`
		Note     string `json:"note"`
		Reviewer string `json:"reviewer"`
		MECEDim  string `json:"meceDim"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		write(w, http.StatusBadRequest, map[string]any{"error": "请求体无效"})
		return
	}
	if body.Label != "ad" && body.Label != "normal" && body.Label != "insufficient" {
		write(w, http.StatusBadRequest, map[string]any{"error": "label 必须为 ad / normal / insufficient"})
		return
	}
	lbl := CalibrationLabel{
		SampleID:  sampleID,
		ChatID:    body.ChatID,
		Label:     body.Label,
		Note:      strings.TrimSpace(body.Note),
		Reviewer:  strings.TrimSpace(body.Reviewer),
		MECEDim:   strings.TrimSpace(body.MECEDim),
		LabeledAt: time.Now().UTC().Format(time.RFC3339),
	}
	calibrationMu.Lock()
	err := appendCalibrationLabel(calibrationLabelsPath(), lbl)
	calibrationMu.Unlock()
	if err != nil {
		write(w, http.StatusInternalServerError, map[string]any{"error": "写入标注失败", "detail": err.Error()})
		return
	}
	write(w, http.StatusOK, envelope(lbl, common.GetBotSettings().Version))
}

func wilsonCI(k, n int) (float64, float64) {
	if n <= 0 {
		return 0, 0
	}
	z := 1.96
	p := float64(k) / float64(n)
	nf := float64(n)
	denom := 1.0 + z*z/nf
	center := (p + z*z/(2*nf)) / denom
	margin := (z * math.Sqrt((p*(1-p)+z*z/(4*nf))/nf)) / denom
	lo := math.Max(0, center-margin)
	hi := math.Min(1, center+margin)
	return math.Round(lo*1000) / 1000, math.Round(hi*1000) / 1000
}

type MECEDimStat struct {
	Dimension string `json:"dimension"`
	Total     int    `json:"total"`
	AdCaught  int    `json:"adCaught"`
	AdMissed  int    `json:"adMissed"`
	NormalFP  int    `json:"normalFp"`
}

func buildCalibrationReport(samples []CalibrationSample) map[string]any {
	var labeled, ads, adCaught, normals, normalFP, restrictFP, warnFP, degraded, degradedToRestrict int
	mece := map[string]*MECEDimStat{}
	for _, dim := range []string{"内容本体", "账号画像", "行为序列", "媒体载体", "群组模板"} {
		mece[dim] = &MECEDimStat{Dimension: dim}
	}
	for _, s := range samples {
		if s.ModelDegraded {
			degraded++
			if s.EventType == "decision" && s.Action == "restrict" {
				degradedToRestrict++
			}
		}
		if s.HumanLabel == "" {
			continue
		}
		labeled++
		st := mece[s.MECEDim]
		if st == nil {
			st = mece["群组模板"]
		}
		st.Total++
		if s.HumanLabel == "ad" {
			ads++
			if s.EventType == "decision" {
				adCaught++
				st.AdCaught++
			} else {
				st.AdMissed++
			}
		} else if s.HumanLabel == "normal" {
			normals++
			if s.EventType == "decision" {
				normalFP++
				st.NormalFP++
				if s.Action == "restrict" {
					restrictFP++
				} else if s.Action == "warn" {
					warnFP++
				}
			}
		}
	}
	recLo, recHi := wilsonCI(adCaught, ads)
	fpLo, fpHi := wilsonCI(normalFP, normals)
	recall := 0.0
	if ads > 0 {
		recall = math.Round(float64(adCaught)/float64(ads)*1000) / 1000
	}
	fpRate := 0.0
	if normals > 0 {
		fpRate = math.Round(float64(normalFP)/float64(normals)*1000) / 1000
	}
	meceList := make([]MECEDimStat, 0, 5)
	for _, dim := range []string{"内容本体", "账号画像", "行为序列", "媒体载体", "群组模板"} {
		meceList = append(meceList, *mece[dim])
	}
	return map[string]any{
		"totalSamples":       len(samples),
		"labeledCount":       labeled,
		"adCount":            ads,
		"adCaught":           adCaught,
		"adRecall":           recall,
		"adRecallCI":         []float64{recLo, recHi},
		"adLowSample":        ads < 30,
		"normalCount":        normals,
		"normalFP":           normalFP,
		"normalFPRate":       fpRate,
		"normalFPCI":         []float64{fpLo, fpHi},
		"normalLowSample":    normals < 30,
		"restrictFP":         restrictFP,
		"warnFP":             warnFP,
		"degradedCount":      degraded,
		"degradedToRestrict": degradedToRestrict,
		"meceDimensions":     meceList,
	}
}

func (s *Server) calibrationReportGet(w http.ResponseWriter, r *http.Request) {
	var chatFilter int64
	if raw := strings.TrimSpace(r.URL.Query().Get("chatId")); raw != "" {
		chatFilter, _ = strconv.ParseInt(raw, 10, 64)
	}
	samples, err := loadCalibrationSamples(telemetry.DefaultStorePath(), calibrationLabelsPath(), chatFilter, "", false, 2000)
	if err != nil {
		write(w, http.StatusServiceUnavailable, map[string]any{"error": "报告生成失败", "detail": err.Error()})
		return
	}
	write(w, http.StatusOK, envelope(buildCalibrationReport(samples), common.GetBotSettings().Version))
}

func (s *Server) calibrationReplayPost(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ChatID        int64   `json:"chatId"`
		MaxRestrictFP float64 `json:"maxRestrictFp"`
		MaxWarnFP     float64 `json:"maxWarnFp"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.MaxRestrictFP <= 0 {
		body.MaxRestrictFP = 0.01
	}
	if body.MaxWarnFP <= 0 {
		body.MaxWarnFP = 0.05
	}
	samples, err := loadCalibrationSamples(telemetry.DefaultStorePath(), calibrationLabelsPath(), body.ChatID, "", false, 2000)
	if err != nil {
		write(w, http.StatusServiceUnavailable, map[string]any{"error": "回放失败", "detail": err.Error()})
		return
	}
	rep := buildCalibrationReport(samples)
	assessCalibrationHistory(rep, body.MaxRestrictFP, body.MaxWarnFP)
	write(w, http.StatusOK, envelope(rep, common.GetBotSettings().Version))
}

func assessCalibrationHistory(rep map[string]any, maxRestrictFP, maxWarnFP float64) {
	normals := rep["normalCount"].(int)
	restrictFP := rep["restrictFP"].(int)
	warnFP := rep["warnFP"].(int)
	degradedToRestrict := rep["degradedToRestrict"].(int)

	restrictFPRate := 0.0
	warnFPRate := 0.0
	if normals > 0 {
		restrictFPRate = float64(restrictFP) / float64(normals)
		warnFPRate = float64(warnFP) / float64(normals)
	}
	// These counts describe the labeled history, not a candidate policy.
	const minNormals, minAds = 300, 30
	status := "within_thresholds"
	switch {
	case normals < minNormals || rep["adCount"].(int) < minAds:
		status = "insufficient_samples"
	case degradedToRestrict != 0 || restrictFPRate > maxRestrictFP || warnFPRate > maxWarnFP:
		status = "outside_thresholds"
	}
	rep["gatePass"] = false
	rep["historicalStatus"] = status
	rep["minNormals"] = minNormals
	rep["minAds"] = minAds
	rep["maxRestrictFp"] = maxRestrictFP
	rep["maxWarnFp"] = maxWarnFP
}
