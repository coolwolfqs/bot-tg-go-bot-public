package moderation

// R94 图片进 AI（09-29 用户实锤：网关 qwen3.6/Hermes3.6-35B 实测支持多模态——
// 用漏判原图测试直接返回 {"nsfw":true,"category":"porn"}）。
// 纯图/带图消息此前只能凭账号画像与文本先验判断，图片本体是盲区；
// 本文件负责把消息图片下载、压缩到限额内并转成 data URL 交给多模态 AI。

import (
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
)

const (
	// visionPhotoMaxBytes 原图读取上限：512KB → base64 ≈ 699KB，
	// 与 model 层 maxImageURLChars(700KB) 对齐，避免网关请求体超限。
	visionPhotoMaxBytes = 512 << 10
	// visionDownloadTimeout 文件下载超时；AI worker 内执行，不阻塞消息处理。
	visionDownloadTimeout = 15 * time.Second
)

// visionHTTPClient 文件下载专用客户端：独立连接池，不与 AI 请求/Telegram API 混用。
var visionHTTPClient = &http.Client{
	Timeout: visionDownloadTimeout,
	Transport: &http.Transport{
		DisableKeepAlives:   true,
		ForceAttemptHTTP2:   false,
		MaxIdleConns:        4,
		MaxIdleConnsPerHost: 4,
	},
}

// pickVisionPhoto 选择用于视觉审核的图片尺寸：最大的已知体积 ≤ 上限；
// FileSize 全部未知时取最大尺寸，靠读取限额兜底（超限即降级为纯文本）。
func pickVisionPhoto(photos []tgbotapi.PhotoSize) (tgbotapi.PhotoSize, bool) {
	if len(photos) == 0 {
		return tgbotapi.PhotoSize{}, false
	}
	// Telegram 上传同一张图的多个尺寸按小到大排列，倒序找最大合规尺寸。
	for i := len(photos) - 1; i >= 0; i-- {
		p := photos[i]
		if p.FileID == "" {
			continue
		}
		if p.FileSize > 0 && p.FileSize <= visionPhotoMaxBytes {
			return p, true
		}
	}
	// 无 ≤ 上限的已知尺寸：用最大尺寸 + 读取限额兜底（未知体积或全都偏大）。
	last := photos[len(photos)-1]
	if last.FileID == "" {
		return tgbotapi.PhotoSize{}, false
	}
	return last, true
}

// fetchPhotoDataURL getFile → 下载 → base64 data URL。
// 返回 (dataURL, 原图字节数, error)；任何一步失败都降级为纯文本审核，绝不阻塞判定。
func fetchPhotoDataURL(bot *tgbotapi.BotAPI, photos []tgbotapi.PhotoSize) (string, int, error) {
	if bot == nil {
		return "", 0, fmt.Errorf("bot 为空")
	}
	photo, ok := pickVisionPhoto(photos)
	if !ok {
		return "", 0, fmt.Errorf("无可下载的图片尺寸")
	}
	file, err := bot.GetFile(tgbotapi.FileConfig{FileID: photo.FileID})
	if err != nil {
		return "", 0, fmt.Errorf("getFile: %w", err)
	}
	if file.FilePath == "" {
		return "", 0, fmt.Errorf("getFile 返回空路径")
	}
	// 用实例 endpoint 派生下载地址：生产走 api.telegram.org，
	// 黑盒测试走 mock server（File.Link 硬编码公网地址，测试不可用）。
	req, err := http.NewRequest(http.MethodGet, bot.GetFileURL(file.FilePath), nil)
	if err != nil {
		return "", 0, fmt.Errorf("构建下载请求: %w", err)
	}
	resp, err := visionHTTPClient.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("下载图片: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("下载图片 HTTP %d", resp.StatusCode)
	}
	// LimitReader 超限即报错：宁可丢图走纯文本，也不让超大图片撑爆网关请求体。
	data, err := io.ReadAll(io.LimitReader(resp.Body, visionPhotoMaxBytes+1))
	if err != nil {
		return "", 0, fmt.Errorf("读取图片: %w", err)
	}
	if len(data) > visionPhotoMaxBytes {
		return "", 0, fmt.Errorf("图片超过 %dKB 上限", visionPhotoMaxBytes>>10)
	}
	if len(data) == 0 {
		return "", 0, fmt.Errorf("图片内容为空")
	}
	mime := http.DetectContentType(data)
	if !strings.HasPrefix(mime, "image/") {
		return "", 0, fmt.Errorf("非图片内容: %s", mime)
	}
	dataURL := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
	return dataURL, len(data), nil
}

// visionPhotosFromMessage 提取可用于视觉审核的图片列表：优先原图 Photo，
// 若无 Photo（如视频/GIF/文档广告）则降级取其 Thumbnail 缩略图，消除无图盲区。
func visionPhotosFromMessage(msg *tgbotapi.Message) []tgbotapi.PhotoSize {
	if msg == nil {
		return nil
	}
	if len(msg.Photo) > 0 {
		return msg.Photo
	}
	if msg.Video != nil && msg.Video.Thumbnail != nil && msg.Video.Thumbnail.FileID != "" {
		return []tgbotapi.PhotoSize{*msg.Video.Thumbnail}
	}
	if msg.Animation != nil && msg.Animation.Thumbnail != nil && msg.Animation.Thumbnail.FileID != "" {
		return []tgbotapi.PhotoSize{*msg.Animation.Thumbnail}
	}
	if msg.Document != nil && msg.Document.Thumbnail != nil && msg.Document.Thumbnail.FileID != "" {
		return []tgbotapi.PhotoSize{*msg.Document.Thumbnail}
	}
	return nil
}

// shouldUseVisionForTask R153（P1-5）：按需视觉审核门控，控制多模态调用成本与延迟。
// 仅对「高风险发送者（新号/低历史/风险昵称或简介/已有试探或观察期/跨群风险/命中词表）」
// 发送的「无字/极短配文图或转发图」拉取原图走多模态视觉审核；
// 正常老群友分享的日常图片跳过昂贵的视觉下载与多模态 token 消耗。
func shouldUseVisionForTask(task *aiTask) (bool, string) {
	if task == nil || task.msg == nil || len(visionPhotosFromMessage(task.msg)) == 0 {
		return false, "no_photo"
	}
	trimmed := strings.TrimSpace(task.text)
	isNoOrShortCaption := trimmed == "" || strings.HasPrefix(trimmed, "[纯图") || utf8.RuneCountInString(trimmed) <= 8
	isPhotoCandidate := isNoOrShortCaption || task.isForward || task.editedReview

	highRiskReason := ""
	switch {
	case task.isNewcomer || len(task.history) <= 2:
		highRiskReason = "newcomer"
	case task.uScore >= probeWatchNickRiskThreshold:
		highRiskReason = "risky_nick"
	case task.bioScore >= 25:
		highRiskReason = "risky_bio"
	case task.adJudged || probeCount(task.userID) > 0 || isProbeWatched(task.userID):
		highRiskReason = "probe_or_watch"
	case func() bool { b, _ := crossGroupNoBanRiskBoost(task.userID, task.chatID); return b > 0 }():
		highRiskReason = "cross_group_risk"
	case task.kwHint != nil:
		highRiskReason = "keyword_hint"
	}

	if isPhotoCandidate && highRiskReason != "" {
		return true, highRiskReason
	}
	return false, "low_risk_veteran_skip"
}

// visionPhotoForTask 在 AI worker 中为带图任务按需取图片 data URL；
// 低风险老群友日常图跳过下载；高风险图下载失败/超限自动降级纯文本审核。
func visionPhotoForTask(task *aiTask) []string {
	if task == nil || task.msg == nil {
		return nil
	}
	photos := visionPhotosFromMessage(task.msg)
	if len(photos) == 0 {
		return nil
	}
	useVision, reason := shouldUseVisionForTask(task)
	if !useVision {
		log.Printf("[图片识别] 跳过视觉下载(%s) | user=%d", reason, task.userID)
		return nil
	}
	dataURL, size, err := fetchPhotoDataURL(task.bot, photos)
	if err != nil {
		log.Printf("[图片识别] 图片下载失败，降级纯文本审核 | user=%d err=%v", task.userID, err)
		return nil
	}
	log.Printf("[图片识别] %s(%d) in %s 按需视觉送审(%s, %dB) | %s",
		task.userName, task.userID, common.GetGroupName(task.chatID), reason, size, truncate(task.text, 30))
	return []string{dataURL}
}
