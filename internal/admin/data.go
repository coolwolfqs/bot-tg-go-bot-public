package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"tg-go-bot/internal/common"
)

// ── 数据结构 ──────────────────────────────────────────────

type WarningRecord struct {
	ChatID    int64  `json:"chat_id"`
	UserID    int64  `json:"user_id"`
	Moderator int64  `json:"moderator"`
	Reason    string `json:"reason"`
	Time      int64  `json:"time"`
}

type FilterRule struct {
	ChatID   int64  `json:"chat_id"`
	Pattern  string `json:"pattern"`
	Category string `json:"category"`
}

type GroupRules struct {
	ChatID int64  `json:"chat_id"`
	Text   string `json:"text"`
}

type WelcomeConfig struct {
	ChatID  int64  `json:"chat_id"`
	Enabled bool   `json:"enabled"`
	Text    string `json:"text"`
}

type AntifloodConfig struct {
	ChatID   int64 `json:"chat_id"`
	Enabled  bool  `json:"enabled"`
	Messages int   `json:"messages"`
	Seconds  int   `json:"seconds"`
}

type CaptchaConfig struct {
	ChatID  int64 `json:"chat_id"`
	Enabled bool  `json:"enabled"`
}

type DailyStats struct {
	ChatID int64  `json:"chat_id"`
	Date   string `json:"date"`
	Count  int    `json:"count"`
}

type BotData struct {
	Version   int64             `json:"version,omitempty"`
	Warnings  []WarningRecord   `json:"warnings"`
	Filters   []FilterRule      `json:"filters"`
	Rules     []GroupRules      `json:"rules"`
	Welcome   []WelcomeConfig   `json:"welcome"`
	Goodbye   []GoodbyeConfig   `json:"goodbye"`
	Antiflood []AntifloodConfig `json:"antiflood"`
	Captcha   []CaptchaConfig   `json:"captcha"`
	Locks     []GroupLocks      `json:"locks"`
	Stats     []DailyStats      `json:"stats"`
}

// GroupProfile 是群管理模块对控制面的稳定接口，隐藏 data.json 的内部切片布局。
type GroupProfile struct {
	Welcome   WelcomeConfig   `json:"welcome"`
	Goodbye   GoodbyeConfig   `json:"goodbye"`
	Antiflood AntifloodConfig `json:"antiflood"`
	Captcha   CaptchaConfig   `json:"captcha"`
	Rules     GroupRules      `json:"rules"`
	Filters   []FilterRule    `json:"filters"`
	Locks     LockConfig      `json:"locks"`
}

func replaceItem[T any](items []T, match func(T) bool, value T) []T {
	out := items[:0]
	for _, item := range items {
		if !match(item) {
			out = append(out, item)
		}
	}
	return append(out, value)
}

func GetGroupProfile(chatID int64) GroupProfile {
	return GroupProfile{Welcome: *GetWelcome(chatID), Goodbye: *GetGoodbye(chatID), Antiflood: *GetAntiflood(chatID), Captcha: *GetCaptcha(chatID), Rules: GroupRules{ChatID: chatID, Text: GetRules(chatID)}, Filters: GetFilters(chatID), Locks: *GetLocks(chatID)}
}

// DataVersion exposes the version of the admin-owned group data snapshot to
// the control-plane resource catalog. It is independent from bot policy.
func DataVersion() int64 {
	dataMu.RLock()
	defer dataMu.RUnlock()
	if botData == nil || botData.Version <= 0 {
		return 1
	}
	return botData.Version
}

// ApplyGroupProfile 在 admin 数据所有者内部一次性校验并原子写入，避免控制台逐字段保存。
func ApplyGroupProfile(chatID int64, p GroupProfile) error {
	if len(p.Welcome.Text) > 4000 || len(p.Goodbye.Text) > 4000 || len(p.Rules.Text) > 10000 {
		return fmt.Errorf("群消息或规则超过长度限制")
	}
	if p.Antiflood.Messages < 1 || p.Antiflood.Messages > 100 || p.Antiflood.Seconds < 1 || p.Antiflood.Seconds > 300 {
		return fmt.Errorf("防刷参数超出范围")
	}
	for _, f := range p.Filters {
		if f.Pattern == "" || len(f.Pattern) > 200 {
			return fmt.Errorf("过滤规则无效")
		}
	}
	dataMu.Lock()
	defer dataMu.Unlock()
	p.Welcome.ChatID, p.Goodbye.ChatID, p.Antiflood.ChatID, p.Captcha.ChatID, p.Rules.ChatID = chatID, chatID, chatID, chatID, chatID
	botData.Welcome = replaceItem(botData.Welcome, func(x WelcomeConfig) bool { return x.ChatID == chatID }, p.Welcome)
	botData.Goodbye = replaceItem(botData.Goodbye, func(x GoodbyeConfig) bool { return x.ChatID == chatID }, p.Goodbye)
	botData.Antiflood = replaceItem(botData.Antiflood, func(x AntifloodConfig) bool { return x.ChatID == chatID }, p.Antiflood)
	botData.Captcha = replaceItem(botData.Captcha, func(x CaptchaConfig) bool { return x.ChatID == chatID }, p.Captcha)
	botData.Rules = replaceItem(botData.Rules, func(x GroupRules) bool { return x.ChatID == chatID }, p.Rules)
	botData.Locks = replaceItem(botData.Locks, func(x GroupLocks) bool { return x.ChatID == chatID }, GroupLocks{ChatID: chatID, Locks: p.Locks})
	kept := botData.Filters[:0]
	for _, x := range botData.Filters {
		if x.ChatID != chatID {
			kept = append(kept, x)
		}
	}
	botData.Filters = kept
	for _, f := range p.Filters {
		f.ChatID = chatID
		botData.Filters = append(botData.Filters, f)
	}
	return saveJSON()
}

// ── 数据文件管理 ──────────────────────────────────────────

var (
	dataMu   sync.RWMutex
	dataPath string
	botData  = &BotData{}
)

func InitData(path string) error {
	dataPath = path
	dataMu.Lock()
	defer dataMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("创建数据目录失败: %w", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			botData = &BotData{}
			return saveJSON()
		}
		return fmt.Errorf("读取数据文件失败: %w", err)
	}

	if err := json.Unmarshal(raw, botData); err != nil {
		botData = &BotData{}
		return fmt.Errorf("解析数据文件失败: %w", err)
	}
	if botData.Version <= 0 {
		botData.Version = 1
	}
	log.Printf("[数据] 已加载 %s (%d 条警告, %d 条规则, %d 条过滤)",
		path, len(botData.Warnings), len(botData.Rules), len(botData.Filters))
	return nil
}

// StartDataWatch 让控制台对 data.json 的群级欢迎/欢送配置无需重启即可进入内存。
// 机器人自身写入同一文件时也会被安全地重新加载，避免控制台和命令侧状态漂移。
func StartDataWatch() {
	StartDataWatchContext(context.Background())
}

// StartDataWatchContext stops the file watcher with the process lifecycle.
func StartDataWatchContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		var last time.Time
		for {
			timer := time.NewTimer(3 * time.Second)
			select {
			case <-ctx.Done():
				if !timer.Stop() {
					<-timer.C
				}
				return
			case <-timer.C:
			}
			st, err := os.Stat(dataPath)
			if err != nil || st.ModTime().Equal(last) {
				continue
			}
			raw, err := os.ReadFile(dataPath)
			if err != nil {
				continue
			}
			var next BotData
			if err := json.Unmarshal(raw, &next); err != nil {
				log.Printf("[数据] 热加载失败，保留当前配置: %v", err)
				continue
			}
			dataMu.Lock()
			botData = &next
			dataMu.Unlock()
			last = st.ModTime()
			log.Printf("[数据] 已热加载欢迎/欢送及群管理配置")
		}
	}()
}

func saveJSON() error {
	next := *botData
	if next.Version <= 0 {
		next.Version = 1
	} else {
		next.Version++
	}
	raw, err := json.MarshalIndent(&next, "", "  ")
	if err != nil {
		return err
	}
	if err := common.AtomicWriteFile(dataPath, raw, 0600); err != nil {
		return err
	}
	botData.Version = next.Version
	return nil
}

func saveJSONLocked() error {
	dataMu.Lock()
	defer dataMu.Unlock()
	return saveJSON()
}

// ── 警告系统 ──────────────────────────────────────────────

func AddWarning(chatID, userID, moderator int64, reason string) WarningRecord {
	r := WarningRecord{
		ChatID: chatID, UserID: userID, Moderator: moderator,
		Reason: reason, Time: time.Now().Unix(),
	}
	dataMu.Lock()
	botData.Warnings = append(botData.Warnings, r)
	if err := saveJSON(); err != nil {
		log.Printf("[数据] 保存警告失败: %v", err)
	}
	dataMu.Unlock()
	return r
}

func GetWarnings(chatID, userID int64) []WarningRecord {
	dataMu.RLock()
	defer dataMu.RUnlock()
	var out []WarningRecord
	for _, w := range botData.Warnings {
		if w.ChatID == chatID && w.UserID == userID {
			out = append(out, w)
		}
	}
	return out
}

func GetWarningCount(chatID, userID int64) int {
	return len(GetWarnings(chatID, userID))
}

func RemoveWarning(chatID, userID int64, nth int) bool {
	dataMu.Lock()
	defer dataMu.Unlock()
	for i, w := range botData.Warnings {
		if w.ChatID == chatID && w.UserID == userID {
			if nth <= 0 {
				botData.Warnings = append(botData.Warnings[:i], botData.Warnings[i+1:]...)
				saveJSON()
				return true
			}
			nth--
		}
	}
	return false
}

func ClearWarnings(chatID, userID int64) {
	dataMu.Lock()
	defer dataMu.Unlock()
	var kept []WarningRecord
	for _, w := range botData.Warnings {
		if !(w.ChatID == chatID && w.UserID == userID) {
			kept = append(kept, w)
		}
	}
	botData.Warnings = kept
	saveJSON()
}

// ── 自定义过滤规则 ───────────────────────────────────────

func AddFilter(chatID int64, pattern, category string) {
	dataMu.Lock()
	botData.Filters = append(botData.Filters, FilterRule{ChatID: chatID, Pattern: pattern, Category: category})
	if err := saveJSON(); err != nil {
		log.Printf("[数据] 保存过滤词失败: %v", err)
	}
	dataMu.Unlock()
}

func RemoveFilter(chatID int64, idx int) bool {
	dataMu.Lock()
	defer dataMu.Unlock()
	n := 0
	for i, f := range botData.Filters {
		if f.ChatID == chatID {
			if n == idx {
				botData.Filters = append(botData.Filters[:i], botData.Filters[i+1:]...)
				saveJSON()
				return true
			}
			n++
		}
	}
	return false
}

func GetFilters(chatID int64) []FilterRule {
	dataMu.RLock()
	defer dataMu.RUnlock()
	var out []FilterRule
	for _, f := range botData.Filters {
		if f.ChatID == chatID {
			out = append(out, f)
		}
	}
	return out
}

// ── 群规则 ────────────────────────────────────────────────

func GetRules(chatID int64) string {
	dataMu.RLock()
	defer dataMu.RUnlock()
	for _, r := range botData.Rules {
		if r.ChatID == chatID {
			return r.Text
		}
	}
	return ""
}

func SetRules(chatID int64, text string) {
	dataMu.Lock()
	defer dataMu.Unlock()
	for i, r := range botData.Rules {
		if r.ChatID == chatID {
			botData.Rules[i].Text = text
			saveJSON()
			return
		}
	}
	botData.Rules = append(botData.Rules, GroupRules{ChatID: chatID, Text: text})
	saveJSON()
}

// ── 欢迎配置 ──────────────────────────────────────────────

func GetWelcome(chatID int64) *WelcomeConfig {
	dataMu.RLock()
	defer dataMu.RUnlock()
	for _, w := range botData.Welcome {
		if w.ChatID == chatID {
			return &WelcomeConfig{ChatID: w.ChatID, Enabled: w.Enabled, Text: w.Text}
		}
	}
	return &WelcomeConfig{ChatID: chatID, Enabled: true, Text: "欢迎 {name} 加入群组！🎉\n\n📜 请遵守群规：\n❌ 禁止传播谣言/盗版\n❌ 禁止撕逼/谩骂/人身攻击\n❌ 禁止广告/推广/黑产/灰产/暗网/刷屏/色情/开车/NSFW\n\n{groups}"}
}

func SetWelcomeEnabled(chatID int64, on bool) {
	dataMu.Lock()
	defer dataMu.Unlock()
	for i, w := range botData.Welcome {
		if w.ChatID == chatID {
			botData.Welcome[i].Enabled = on
			saveJSON()
			return
		}
	}
	botData.Welcome = append(botData.Welcome, WelcomeConfig{ChatID: chatID, Enabled: on, Text: "欢迎 {name} 加入群组！🎉\n\n📜 请遵守群规：\n❌ 禁止传播谣言/盗版\n❌ 禁止撕逼/谩骂/人身攻击\n❌ 禁止广告/推广/黑产/灰产/暗网/刷屏/色情/开车/NSFW\n\n{groups}"})
	saveJSON()
}

func SetWelcomeText(chatID int64, text string) {
	dataMu.Lock()
	defer dataMu.Unlock()
	for i, w := range botData.Welcome {
		if w.ChatID == chatID {
			botData.Welcome[i].Text = text
			saveJSON()
			return
		}
	}
	botData.Welcome = append(botData.Welcome, WelcomeConfig{ChatID: chatID, Enabled: true, Text: text})
	saveJSON()
}

// ── 防刷配置 ──────────────────────────────────────────────

func GetAntiflood(chatID int64) *AntifloodConfig {
	dataMu.RLock()
	defer dataMu.RUnlock()
	for _, a := range botData.Antiflood {
		if a.ChatID == chatID {
			return &AntifloodConfig{ChatID: a.ChatID, Enabled: a.Enabled, Messages: a.Messages, Seconds: a.Seconds}
		}
	}
	return &AntifloodConfig{ChatID: chatID, Enabled: true, Messages: 5, Seconds: 5}
}

func SetAntiflood(chatID int64, enabled bool, messages, seconds int) {
	dataMu.Lock()
	defer dataMu.Unlock()
	for i, a := range botData.Antiflood {
		if a.ChatID == chatID {
			botData.Antiflood[i].Enabled = enabled
			botData.Antiflood[i].Messages = messages
			botData.Antiflood[i].Seconds = seconds
			saveJSON()
			return
		}
	}
	botData.Antiflood = append(botData.Antiflood, AntifloodConfig{ChatID: chatID, Enabled: enabled, Messages: messages, Seconds: seconds})
	saveJSON()
}

// ── 验证码配置 ────────────────────────────────────────────

func GetCaptcha(chatID int64) *CaptchaConfig {
	dataMu.RLock()
	defer dataMu.RUnlock()
	for _, c := range botData.Captcha {
		if c.ChatID == chatID {
			return &CaptchaConfig{ChatID: c.ChatID, Enabled: c.Enabled}
		}
	}
	return &CaptchaConfig{ChatID: chatID, Enabled: true}
}

func SetCaptcha(chatID int64, enabled bool) {
	dataMu.Lock()
	defer dataMu.Unlock()
	for i, c := range botData.Captcha {
		if c.ChatID == chatID {
			botData.Captcha[i].Enabled = enabled
			saveJSON()
			return
		}
	}
	botData.Captcha = append(botData.Captcha, CaptchaConfig{ChatID: chatID, Enabled: enabled})
	saveJSON()
}

// ── 群统计 ────────────────────────────────────────────────

// AddStatMsg 统计消息数（只更新内存，定时 FlushData 落盘，避免每条消息全量写盘）
func AddStatMsg(chatID int64) {
	date := time.Now().Format("2006-01-02")
	dataMu.Lock()
	defer dataMu.Unlock()
	for i, s := range botData.Stats {
		if s.ChatID == chatID && s.Date == date {
			botData.Stats[i].Count++
			return
		}
	}
	botData.Stats = append(botData.Stats, DailyStats{ChatID: chatID, Date: date, Count: 1})
}

// FlushData 持久化统计数据（定时任务调用，每分钟）
func FlushData() {
	dataMu.Lock()
	defer dataMu.Unlock()
	if err := saveJSON(); err != nil {
		log.Printf("[数据] 保存统计失败: %v", err)
	}
}

func GetStats(chatID int64, days int) map[string]int {
	dataMu.RLock()
	defer dataMu.RUnlock()
	cutoff := time.Now().AddDate(0, 0, -days)
	out := make(map[string]int)
	for _, s := range botData.Stats {
		if s.ChatID == chatID {
			t, err := time.Parse("2006-01-02", s.Date)
			if err == nil && t.After(cutoff) {
				out[s.Date] = s.Count
			}
		}
	}
	return out
}
