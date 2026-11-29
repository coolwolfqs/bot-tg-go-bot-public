package common

import "sync"

// NoBanGroupsMu guards NoBanGroups。审核/AI worker goroutine 只读，测试与
// 控制面发布会写；无锁并发读写曾触发 -race（R70 合并批次 09-29）。
var NoBanGroupsMu sync.RWMutex

// IsNoBanGroup 加锁读取不封禁群标记。
func IsNoBanGroup(chatID int64) bool {
	NoBanGroupsMu.RLock()
	defer NoBanGroupsMu.RUnlock()
	return NoBanGroups[chatID]
}

// SetNoBanGroup 加锁写入不封禁群标记（on=false 时删除）。
func SetNoBanGroup(chatID int64, on bool) {
	NoBanGroupsMu.Lock()
	defer NoBanGroupsMu.Unlock()
	if on {
		NoBanGroups[chatID] = true
		return
	}
	delete(NoBanGroups, chatID)
}
