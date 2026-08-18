package agent

import (
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/registry"
)

var groupAgentCommands = map[string]bool{"/chat": true, "/ask": true, "/agent": true, "/new": true}

// Register attaches the conversational module without changing the registry
// or moderation package. Explicit group commands are handled before platform
// commands; mentions run only after moderation has classified a safe message.
func Register(r *registry.Registry) {
	r.Register(&registry.Handler{
		Name:  "agent:private-message",
		Stage: registry.StageCommand, EventKinds: []registry.EventKind{registry.EventMessage}, Priority: 2,
		Match: func(u tgbotapi.Update) bool {
			msg := u.Message
			if msg == nil || msg.Chat == nil || !msg.Chat.IsPrivate() || msg.From == nil || msg.From.IsBot {
				return false
			}
			text := strings.TrimSpace(msg.Text)
			if strings.HasPrefix(text, "/") {
				command, _ := parseCommand(text)
				return groupAgentCommands[command]
			}
			return text != ""
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			msg := u.Message
			text := strings.TrimSpace(msg.Text)
			if command, args := parseCommand(text); command != "" {
				switch command {
				case "/new":
					if clearSession(msg.Chat.ID, msg.From.ID) {
						sendText(bot, msg.Chat.ID, "已取消当前 Agent 请求并清空本次对话。", msg.MessageID)
					} else {
						sendText(bot, msg.Chat.ID, "已清空本次 Agent 对话。", msg.MessageID)
					}
					return true
				case "/chat", "/ask", "/agent":
					if strings.TrimSpace(args) == "" {
						sendText(bot, msg.Chat.ID, "用法：/chat 你的问题\n发送 /new 可清空当前对话。", msg.MessageID)
						return true
					}
					return handleText(bot, msg, args, false)
				}
			}
			return handleText(bot, msg, text, false)
		},
	})

	r.Register(&registry.Handler{
		Name:  "agent:group-command",
		Stage: registry.StageCommand, EventKinds: []registry.EventKind{registry.EventMessage}, Priority: 2,
		Match: func(u tgbotapi.Update) bool {
			msg := u.Message
			if msg == nil || msg.Chat == nil || msg.From == nil || msg.From.IsBot || !isGroup(msg.Chat) {
				return false
			}
			command, _ := parseCommand(strings.TrimSpace(msg.Text))
			return groupAgentCommands[command]
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			msg := u.Message
			policy := Snapshot().Policy
			if !common.IsManagedGroup(msg.Chat.ID) || !policy.Enabled || !policy.GroupEnabled || !policy.GroupAllowCommands {
				return false
			}
			command, args := parseCommand(strings.TrimSpace(msg.Text))
			if command == "/new" {
				if clearSession(msg.Chat.ID, msg.From.ID) {
					sendText(bot, msg.Chat.ID, "已取消当前 Agent 请求并清空你在本群的对话。", msg.MessageID)
				} else {
					sendText(bot, msg.Chat.ID, "已清空你在本群的 Agent 对话。", msg.MessageID)
				}
				return true
			}
			if strings.TrimSpace(args) == "" {
				sendText(bot, msg.Chat.ID, "用法：/chat 你的问题\n也可以在群里 @我 提问。", msg.MessageID)
				return true
			}
			return handleText(bot, msg, args, true)
		},
	})

	r.Register(&registry.Handler{
		Name:  "agent:group-text",
		Stage: registry.StageContent, EventKinds: []registry.EventKind{registry.EventMessage}, Priority: 7,
		Match: func(u tgbotapi.Update) bool {
			msg := u.Message
			if msg == nil || msg.Chat == nil || msg.From == nil || msg.From.IsBot || !isGroup(msg.Chat) {
				return false
			}
			policy := Snapshot().Policy
			if !policy.Enabled || !policy.GroupEnabled {
				return false
			}
			text := strings.TrimSpace(msg.Text)
			if strings.HasPrefix(text, "/") {
				return false
			}
			return !policy.GroupRequireMention || hasMentionToken(text)
		},
		Handle: func(bot *tgbotapi.BotAPI, u tgbotapi.Update) bool {
			msg := u.Message
			if !common.IsManagedGroup(msg.Chat.ID) {
				return false
			}
			text, ok := groupTriggerText(msg, bot, Snapshot().Policy.GroupRequireMention)
			if !ok {
				return false
			}
			return handleText(bot, msg, text, true)
		},
	})
}

func isGroup(chat *tgbotapi.Chat) bool { return chat != nil && (chat.IsGroup() || chat.IsSuperGroup()) }

func hasMentionToken(text string) bool {
	for _, token := range strings.Fields(text) {
		if strings.HasPrefix(token, "@") && len(token) > 1 {
			return true
		}
	}
	return false
}

func groupTriggerText(msg *tgbotapi.Message, bot *tgbotapi.BotAPI, requireMention bool) (string, bool) {
	if msg == nil {
		return "", false
	}
	text := strings.TrimSpace(msg.Text)
	if text == "" || strings.HasPrefix(text, "/") {
		return "", false
	}
	if !requireMention {
		return text, true
	}
	if !hasMentionToken(text) {
		return "", false
	}
	text = mentionText(text, botUsername(bot))
	return text, text != ""
}

func parseCommand(text string) (string, string) {
	parts := strings.Fields(text)
	if len(parts) == 0 || !strings.HasPrefix(parts[0], "/") {
		return "", text
	}
	command := strings.ToLower(strings.Split(parts[0], "@")[0])
	args := strings.TrimSpace(strings.TrimPrefix(text, parts[0]))
	return command, args
}

func botUsername(bot *tgbotapi.BotAPI) string {
	if bot == nil {
		return "bot"
	}
	return strings.TrimPrefix(bot.Self.UserName, "@")
}

func mentionText(text, username string) string {
	text = strings.TrimSpace(text)
	username = strings.TrimSpace(strings.TrimPrefix(username, "@"))
	if text == "" || username == "" {
		return ""
	}
	for _, token := range strings.Fields(text) {
		if strings.EqualFold(strings.TrimPrefix(token, "@"), username) {
			return strings.TrimSpace(strings.Replace(text, token, "", 1))
		}
	}
	return ""
}
