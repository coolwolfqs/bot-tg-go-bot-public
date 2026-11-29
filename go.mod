module tg-go-bot

go 1.22.5

// 08-06 本地补丁：官方 v5.5.1 停更于 2021，缺少 Bot API 7.0+ 的 forward_origin / quote 字段。
// 本地 fork 补齐后经 replace 接入（见 third_party/tgbotapi）。
replace github.com/go-telegram-bot-api/telegram-bot-api/v5 => ./third_party/tgbotapi

require github.com/go-telegram-bot-api/telegram-bot-api/v5 v5.0.0-00010101000000-000000000000
