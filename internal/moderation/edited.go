package moderation

import (
	"strings"
	"sync"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

// Version state is bounded by message identity. Each identity has its own gate
// so model actions are serialized only against edits of that same message.
const editedVersionLimit = 4096

type editedMessageKey struct {
	chatID    int64
	messageID int
}

type messageVersionState struct {
	mu       sync.Mutex
	updateID int
}

var editedVersions = struct {
	sync.Mutex
	latest map[editedMessageKey]*messageVersionState
	order  []editedMessageKey
}{latest: make(map[editedMessageKey]*messageVersionState)}

// ResetMessageVersionsForTest 清空消息版本登记表（测试专用）。
//
// 背景（R117）：登记表是包级单例，`go test -count=N` 下第 2 轮会因
// `updateID <= state.updateID` 直接返回 false，使编辑版本围栏用例确定性失败；
// 导出后 `internal/blackbox` 等跨包夹具也能在每用例开始时拿到"全新世界"。
// 生产代码从不调用本函数。
func ResetMessageVersionsForTest() {
	editedVersions.Lock()
	editedVersions.latest = make(map[editedMessageKey]*messageVersionState)
	editedVersions.order = nil
	editedVersions.Unlock()
}

func registerMessageVersion(chatID int64, messageID, updateID int) bool {
	if messageID <= 0 || updateID <= 0 {
		return true
	}
	key := editedMessageKey{chatID: chatID, messageID: messageID}
	editedVersions.Lock()
	state := editedVersions.latest[key]
	if state == nil {
		state = &messageVersionState{}
		editedVersions.latest[key] = state
		editedVersions.order = append(editedVersions.order, key)
	}
	editedVersions.Unlock()

	state.mu.Lock()
	defer state.mu.Unlock()
	if updateID <= state.updateID {
		return false
	}
	state.updateID = updateID

	editedVersions.Lock()
	defer editedVersions.Unlock()
	for len(editedVersions.latest) > editedVersionLimit && len(editedVersions.order) > 0 {
		oldest := editedVersions.order[0]
		editedVersions.order = editedVersions.order[1:]
		delete(editedVersions.latest, oldest)
	}
	return true
}

func currentMessageVersion(chatID int64, messageID int) int {
	key := editedMessageKey{chatID: chatID, messageID: messageID}
	editedVersions.Lock()
	state := editedVersions.latest[key]
	editedVersions.Unlock()
	if state == nil {
		return 0
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.updateID
}

// withCurrentMessageVersion is an atomic best-effort fence: if an edit has
// registered first, an older task cannot enqueue actions; if the older result
// entered its gate first, its action is serialized before the later edit.
func withCurrentMessageVersion(task *aiTask, apply func()) bool {
	if task == nil || task.messageVersion <= 0 || task.msg == nil {
		apply()
		return true
	}
	key := editedMessageKey{chatID: task.chatID, messageID: task.msg.MessageID}
	editedVersions.Lock()
	state := editedVersions.latest[key]
	editedVersions.Unlock()
	if state == nil {
		return false
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	editedVersions.Lock()
	current := editedVersions.latest[key] == state
	editedVersions.Unlock()
	if !current || state.updateID != task.messageVersion {
		return false
	}
	apply()
	return true
}

func editedReviewContent(msg *tgbotapi.Message) string {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		text = strings.TrimSpace(msg.Caption)
	}
	return normalizeForDetection(text)
}

func editedReviewTask(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, updateID int, text string) *aiTask {
	var keywordHint *common.AnalysisResult
	if common.GetEffectivePolicy(msg.Chat.ID).Moderation.Keywords {
		keywordHint = localKeywordMatch(text)
	}
	cScore := 0
	var cReasons []string
	// R153（P1-4）：处于 24h 试探观察期的新人编辑消息（先打招呼再改成广告）自动抬高风险上下文。
	if msg.From != nil {
		histLen := len(getHistory(msg.Chat.ID, msg.From.ID))
		if active, boost, reason := evaluateProbeWatchFollowUp(msg.From.ID, histLen, true, len(msg.Photo) > 0, isForwarded(msg)); active {
			cScore = boost
			cReasons = append(cReasons, reason)
		}
	}
	return &aiTask{
		bot:                        bot,
		msg:                        msg,
		chatID:                     msg.Chat.ID,
		userID:                     msg.From.ID,
		userName:                   moderationUserName(msg.From.FirstName, msg.From.LastName, msg.From.UserName),
		text:                       text,
		kwHint:                     keywordHint,
		cScore:                     cScore,
		cReasons:                   cReasons,
		preserveMessageUntilResult: true,
		hasPhoto:                   len(msg.Photo) > 0,
		messageVersion:             updateID,
		editedReview:               true,
		// Edited content is reviewed by Qwen and may enter the normal policy
		// decision path.
	}
}
