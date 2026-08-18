package tgapi

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// ── bot 消息登记与定时兜底清理（持久化） ──────────────────
//
// bot 发送的消息默认 20 秒后自动删除（SendWithAutoDelete），
// 但可能因删除失败 / bot 重启丢失 goroutine 而残留。
// 这里登记所有 bot 发出的消息到 JSONL 文件（重启不丢），
// 定时清理超过 1 小时的残留，并保留置顶消息（pinned_message）。

type sentMsg struct {
	Chat   int64        `json:"chat"`
	Msg    int          `json:"msg"`
	Ts     int64        `json:"ts"`
	DueAt  int64        `json:"due_at,omitempty"`
	Reason DeleteReason `json:"reason,omitempty"`
}

var (
	msgLogMu   sync.Mutex
	msgLog     = map[string]sentMsg{} // "chat:msg" → 记录
	msgLogPath string
)

const (
	msgLogMaxAge  = 20 // 清理阈值：超过 20 秒（AutoDelete 已尝试后仍残留的即进入兜底）
	msgLogMaxSize = 20000
)

func msgLogKey(chatID int64, msgID int) string {
	return fmt.Sprintf("%d:%d", chatID, msgID)
}

// initMsgLog 初始化登记文件路径并加载历史登记
func initMsgLog() {
	if msgLogPath != "" {
		return
	}
	dir := filepath.Dir(os.Getenv("CONFIG_PATH"))
	if dir == "" || dir == "." {
		dir = "/var/lib/tg-go-bot"
	}
	msgLogPath = filepath.Join(dir, "msglog.jsonl")
	loadMsgLog()
}

func loadMsgLog() {
	if msgLog == nil {
		msgLog = map[string]sentMsg{}
	}
	f, err := os.Open(msgLogPath)
	if err != nil {
		return // 无文件：首次运行
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var m sentMsg
		if json.Unmarshal(line, &m) == nil {
			msgLog[msgLogKey(m.Chat, m.Msg)] = m
		}
	}
	log.Printf("[消息登记] 加载 %d 条历史记录", len(msgLog))
}

func appendMsgLogLocked(m sentMsg) {
	if msgLogPath == "" {
		return
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return
	}
	f, err := os.OpenFile(msgLogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	_ = f.Chmod(0600)
	defer f.Close()
	f.Write(append(raw, '\n'))
}

// rewriteMsgLog 清理后重写登记文件（合并内存最新状态，避免并发新登记丢失）
// 必须在持有 msgLogMu 时调用
func rewriteMsgLogLocked() {
	if msgLogPath == "" {
		return
	}
	tmp := msgLogPath + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return
	}
	w := bufio.NewWriter(f)
	for _, m := range msgLog {
		raw, _ := json.Marshal(m)
		w.Write(append(raw, '\n'))
	}
	w.Flush()
	f.Close()
	os.Rename(tmp, msgLogPath)
}

func logSentMessageAt(chatID int64, messageID int, dueAt int64, reason DeleteReason) {
	if messageID <= 0 {
		return
	}
	initMsgLog()
	m := sentMsg{Chat: chatID, Msg: messageID, Ts: time.Now().Unix(), DueAt: dueAt, Reason: reason}
	key := msgLogKey(chatID, messageID)
	msgLogMu.Lock()
	previous, existed := msgLog[key]
	msgLog[key] = m
	if len(msgLog) > msgLogMaxSize {
		now := time.Now().Unix()
		for k, v := range msgLog {
			if now-v.Ts > 86400 {
				delete(msgLog, k)
			}
		}
	}
	// Do not append the same message twice. This fixes the old
	// SendWithAutoDelete -> AutoDelete double registration.
	if !existed || previous.DueAt != m.DueAt || previous.Reason != m.Reason {
		appendMsgLogLocked(m)
	}
	msgLogMu.Unlock()
}

// LogSentMessage 登记 bot 发出的消息（兼容旧调用方；默认 20 秒后删除）。
func LogSentMessage(chatID int64, messageID int) {
	logSentMessageAt(chatID, messageID, time.Now().Add(20*time.Second).Unix(), DeleteReasonBotMessage)
}

func legacyMessagesSnapshot() []sentMsg {
	msgLogMu.Lock()
	defer msgLogMu.Unlock()
	result := make([]sentMsg, 0, len(msgLog))
	for _, m := range msgLog {
		result = append(result, m)
	}
	return result
}

func removeLegacyMessage(chatID int64, messageID int) {
	msgLogMu.Lock()
	if _, ok := msgLog[msgLogKey(chatID, messageID)]; ok {
		delete(msgLog, msgLogKey(chatID, messageID))
		rewriteMsgLogLocked()
	}
	msgLogMu.Unlock()
}

// CleanupOldMessages 只负责唤醒持久化删除队列，并迁移旧版登记记录。
// 网络请求在独立 worker 执行，避免定时器和消息 worker 被 Telegram API 阻塞。
func CleanupOldMessages(bot *tgbotapi.BotAPI) {
	initMsgLog()
	SweepDeleteQueue(bot)
	log.Printf("[消息清理] 已唤醒持久化删除队列: 待处理 %d", DeleteQueueMetricsSnapshot().Pending)
}
