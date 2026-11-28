package moderation

import (
	"log"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

var structuredAdContact = regexp.MustCompile(`(?:交流|联系|咨询|对接|合作|双向|频道|官方交流群|通知频道|tg|qq|转图q群|q群)[：: \t]{0,8}(?:@[a-z0-9_]{4,32}\b|(?:https?://)?t\.me/[a-z0-9_+]{4,32}\b|[0-9]{6,12}\b)`)
var structuredContactLabel = regexp.MustCompile(`^(?:(?:用户|产品|商务)?(?:交流|联系|咨询|对接)|点我(?:进|加入|加)|交流群点我进)`)
var structuredClickInvite = regexp.MustCompile(`(?:点我(?:进|加入)[^\n]{0,12}(?:群|频道)|交流群点我进)`)
var telegramContactPath = regexp.MustCompile(`^/[+a-zA-Z0-9_-]{4,48}/?$`)

func hasLinkedStructuredContact(text string, entities []tgbotapi.MessageEntity) bool {
	if len(entities) == 0 {
		return false
	}
	// Telegram offsets are relative to each field and measured in UTF-16.
	units := utf16.Encode([]rune(text))
	for _, entity := range entities {
		if !entity.IsTextLink() || entity.Offset < 0 || entity.Offset >= len(units) ||
			entity.Length <= 0 || entity.Length > len(units)-entity.Offset {
			continue
		}
		label := string(utf16.Decode(units[entity.Offset : entity.Offset+entity.Length]))
		if !structuredContactLabel.MatchString(strings.TrimSpace(label)) {
			continue
		}
		target, err := url.Parse(entity.URL)
		if err == nil && (target.Scheme == "https" || target.Scheme == "http") &&
			target.User == nil && strings.EqualFold(target.Host, "t.me") && telegramContactPath.MatchString(target.Path) {
			return true
		}
	}
	return false
}

// reviewStructuredMessage evaluates the visible content of native cards.
// Keeping this separate from the empty-media path protects ordinary forwards.
func reviewStructuredMessage(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) bool {
	chatID := msg.Chat.ID
	if isSelfBot(bot, msg) || !common.IsModerationEnabled(chatID) ||
		!common.GetEffectivePolicy(chatID).Moderation.Keywords {
		return false
	}

	kind := "checklist"
	var parts []string
	linkedContact := false
	addPart := func(text string, entities []tgbotapi.MessageEntity) {
		parts = append(parts, text)
		linkedContact = linkedContact || hasLinkedStructuredContact(text, entities)
	}
	if msg.Checklist != nil {
		addPart(msg.Checklist.Title, msg.Checklist.TitleEntities)
		for _, task := range msg.Checklist.Tasks {
			addPart(task.Text, task.TextEntities)
		}
	} else {
		kind = "poll"
		addPart(msg.Poll.Question, msg.Poll.QuestionEntities)
		addPart(msg.Poll.Description, msg.Poll.DescriptionEntities)
		addPart(msg.Poll.Explanation, msg.Poll.ExplanationEntities)
		for _, option := range msg.Poll.Options {
			addPart(option.Text, option.TextEntities)
		}
	}

	text := strings.ToLower(strings.Join(parts, "\n"))
	// Product features and anti-detection claims must be accompanied by a
	// contact invitation. A checklist, poll, mention or "DMA" alone is normal.
	productPitch := strings.Contains(text, "单机全功能") &&
		(strings.Contains(text, "随机独立特征") || strings.Contains(text, "一人一版本") || strings.Contains(text, "dma"))
	dmaPitch := strings.Contains(text, "dma") &&
		(strings.Contains(text, "无拉闸") || strings.Contains(text, "算法解密") || strings.Contains(text, "游戏定制") || strings.Contains(text, "十年封禁")) &&
		(strings.Contains(text, "全功能") || strings.Contains(text, "全产品") || strings.Contains(text, "项目") || strings.Contains(text, "周卡") || strings.Contains(text, "天卡"))
	cheatPitch := (strings.Contains(text, "内部天卡") || strings.Contains(text, "透视") && strings.Contains(text, "自瞄")) &&
		(strings.Contains(text, "过最新反作弊") || strings.Contains(text, "过反作弊") || strings.Contains(text, "过查挂") || strings.Contains(text, "无200t") || strings.Contains(text, "不10年"))
	hasContact := linkedContact || structuredAdContact.MatchString(text) || structuredClickInvite.MatchString(text)
	if !(productPitch || dmaPitch || cheatPitch) || !hasContact {
		return false
	}
	deleteMessageWithRetry(bot, chatID, msg.MessageID)
	log.Printf("[结构化广告] 已请求删除 chat=%d msg=%d kind=%s", chatID, msg.MessageID, kind)
	return true
}

// extractStructuredMessageText 提取 Checklist / Poll 的可见文本，供结构化规则未直删时继续走常规审核链。
func extractStructuredMessageText(msg *tgbotapi.Message) string {
	if msg == nil {
		return ""
	}
	var parts []string
	if msg.Checklist != nil {
		if t := strings.TrimSpace(msg.Checklist.Title); t != "" {
			parts = append(parts, t)
		}
		for _, task := range msg.Checklist.Tasks {
			if t := strings.TrimSpace(task.Text); t != "" {
				parts = append(parts, t)
			}
		}
	}
	if msg.Poll != nil {
		for _, s := range []string{msg.Poll.Question, msg.Poll.Description, msg.Poll.Explanation} {
			if t := strings.TrimSpace(s); t != "" {
				parts = append(parts, t)
			}
		}
		for _, opt := range msg.Poll.Options {
			if t := strings.TrimSpace(opt.Text); t != "" {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// ── R165：新号无文本媒体 30 分钟滑动窗口刷屏计数 ──────────────────────
type emptyMediaKey struct {
	chatID int64
	userID int64
}

type emptyMediaHit struct {
	at    time.Time
	group string // Telegram media_group_id；同一相册（≤10 张）只计 1 次，防止正常新人发相册被误判刷屏
}

var (
	newcomerEmptyMediaMu sync.Mutex
	newcomerEmptyMedia   = make(map[emptyMediaKey][]emptyMediaHit)
)

const (
	newcomerEmptyMediaWindow = 30 * time.Minute
	newcomerEmptyMediaCap    = 4096
)

func recordNewcomerEmptyMedia(chatID, userID int64, now time.Time, mediaGroupID string) int {
	newcomerEmptyMediaMu.Lock()
	defer newcomerEmptyMediaMu.Unlock()
	cutoff := now.Add(-newcomerEmptyMediaWindow)
	key := emptyMediaKey{chatID: chatID, userID: userID}
	prev := newcomerEmptyMedia[key]
	kept := make([]emptyMediaHit, 0, len(prev)+1)
	duplicateAlbum := false
	for _, hit := range prev {
		if !hit.at.After(cutoff) {
			continue
		}
		if mediaGroupID != "" && hit.group == mediaGroupID {
			duplicateAlbum = true
		}
		kept = append(kept, hit)
	}
	if !duplicateAlbum {
		kept = append(kept, emptyMediaHit{at: now, group: mediaGroupID})
	}
	newcomerEmptyMedia[key] = kept
	if len(newcomerEmptyMedia) > newcomerEmptyMediaCap {
		for k, list := range newcomerEmptyMedia {
			if len(list) == 0 || !list[len(list)-1].at.After(cutoff) {
				delete(newcomerEmptyMedia, k)
			}
		}
	}
	return len(kept)
}

func resetNewcomerEmptyMediaForTest() {
	newcomerEmptyMediaMu.Lock()
	newcomerEmptyMedia = make(map[emptyMediaKey][]emptyMediaHit)
	newcomerEmptyMediaMu.Unlock()
}
