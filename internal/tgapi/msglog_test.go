package tgapi

import (
	"os"
	"testing"
)

// msglog: 登记 → 持久化 → 重启加载
func TestMsgLogPersistence(t *testing.T) {
	dir := t.TempDir()
	msgLogPath = dir + "/msglog.jsonl"
	msgLog = map[string]sentMsg{}

	LogSentMessage(-1001, 111)
	LogSentMessage(-1001, 222)
	LogSentMessage(-1002, 333)

	// 模拟重启：清空内存，从文件重新加载
	msgLog = map[string]sentMsg{}
	loadMsgLog()

	if len(msgLog) != 3 {
		t.Fatalf("重启加载后应有 3 条登记, got %d", len(msgLog))
	}
	if _, ok := msgLog[msgLogKey(-1001, 222)]; !ok {
		t.Error("登记 -1001:222 应存在")
	}
}

// msglog: 清理后重写文件（剔除过期，保留置顶）
func TestMsgLogRewrite(t *testing.T) {
	dir := t.TempDir()
	msgLogPath = dir + "/msglog.jsonl"
	msgLog = map[string]sentMsg{}

	LogSentMessage(-1001, 111)
	LogSentMessage(-1001, 222)

	// 模拟清理：剔除 111（过期），保留 222（置顶）
	msgLogMu.Lock()
	delete(msgLog, msgLogKey(-1001, 111))
	rewriteMsgLogLocked()
	msgLogMu.Unlock()

	// 重新加载验证
	msgLog = map[string]sentMsg{}
	loadMsgLog()
	if _, ok := msgLog[msgLogKey(-1001, 222)]; !ok {
		t.Error("置顶消息 222 应保留")
	}
	if _, ok := msgLog[msgLogKey(-1001, 111)]; ok {
		t.Error("过期消息 111 应剔除")
	}
}

// msglog: 文件路径初始化（CONFIG_PATH 同目录）
func TestMsgLogInit(t *testing.T) {
	os.Setenv("CONFIG_PATH", "/tmp/test-config.json")
	msgLogPath = ""
	initMsgLog()
	if msgLogPath == "" {
		t.Error("msgLogPath 应初始化")
	}
	if msgLogPath != "/tmp/msglog.jsonl" {
		t.Errorf("路径应为 CONFIG_PATH 同目录, got %s", msgLogPath)
	}
}
