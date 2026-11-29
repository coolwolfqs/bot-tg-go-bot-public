package moderation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/common"
	"tg-go-bot/internal/whitelist"
)

// ── 管理员缓存（08-05 性能优化） ──

func TestAdminCacheSetAndGet(t *testing.T) {
	adminCacheInst.mu.Lock()
	adminCacheInst.byChat = map[int64]map[int64]bool{}
	adminCacheInst.mu.Unlock()

	// 未命中
	if known, _ := adminCacheInst.isAdmin(100, 1); known {
		t.Fatal("空缓存不应命中")
	}
	// 设置管理员/普通用户
	adminCacheInst.setUser(100, 1, true)
	adminCacheInst.setUser(100, 2, false)
	// 命中
	known, isAdm := adminCacheInst.isAdmin(100, 1)
	if !known || !isAdm {
		t.Fatalf("管理员应命中且为 true: known=%v isAdmin=%v", known, isAdm)
	}
	known, isAdm = adminCacheInst.isAdmin(100, 2)
	if !known || isAdm {
		t.Fatalf("普通用户应命中且为 false: known=%v isAdmin=%v", known, isAdm)
	}
	// 不同 chat 隔离
	if known, _ := adminCacheInst.isAdmin(200, 1); known {
		t.Fatal("不同 chat 不应命中")
	}
}

func TestAdminCacheNonAdminCap(t *testing.T) {
	adminCacheInst.mu.Lock()
	adminCacheInst.byChat = map[int64]map[int64]bool{}
	adminCacheInst.mu.Unlock()

	// 填满非管理员缓存
	for i := int64(0); i < adminCacheMaxNonAdmin+10; i++ {
		adminCacheInst.setUser(300, 1000+i, false)
	}
	if n := len(adminCacheInst.byChat[300]); n != adminCacheMaxNonAdmin {
		t.Fatalf("非管理员应封顶 %d, got %d", adminCacheMaxNonAdmin, n)
	}
	// 管理员不受上限限制
	adminCacheInst.setUser(300, 999999, true)
	if known, isAdm := adminCacheInst.isAdmin(300, 999999); !known || !isAdm {
		t.Fatal("管理员不应被上限挡住")
	}
}

func TestAdminCachePrunesUnmanagedGroups(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin_cache.json")
	t.Setenv("ADMIN_CACHE_PATH", path)
	adminCacheInst.mu.Lock()
	adminCacheInst.byChat = map[int64]map[int64]bool{
		100: {1: true},
		200: {2: true},
	}
	adminCacheInst.mu.Unlock()

	if err := adminCacheInst.pruneGroups(map[int64]struct{}{100: {}}); err != nil {
		t.Fatal(err)
	}
	adminCacheInst.mu.RLock()
	_, kept := adminCacheInst.byChat[100]
	_, removed := adminCacheInst.byChat[200]
	adminCacheInst.mu.RUnlock()
	if !kept || removed {
		t.Fatalf("cache should retain only managed groups: kept=%v removed=%v", kept, removed)
	}
}

func TestAdminCachePruneRetriesPersistenceAfterWriteFailure(t *testing.T) {
	dir := t.TempDir()
	blockedPath := filepath.Join(dir, "blocked-cache")
	if err := os.Mkdir(blockedPath, 0700); err != nil {
		t.Fatal(err)
	}
	validPath := filepath.Join(dir, "admin_cache.json")

	adminCacheInst.mu.Lock()
	previous := cloneAdminCacheEntries(adminCacheInst.byChat)
	previousGeneration, previousDirty := adminCacheInst.generation, adminCacheInst.dirty
	adminCacheInst.byChat = map[int64]map[int64]bool{
		100: {1: true},
		200: {2: true},
	}
	adminCacheInst.generation = 1
	adminCacheInst.dirty = false
	adminCacheInst.mu.Unlock()
	t.Cleanup(func() {
		adminCacheInst.mu.Lock()
		adminCacheInst.byChat = previous
		adminCacheInst.generation = previousGeneration
		adminCacheInst.dirty = previousDirty
		adminCacheInst.mu.Unlock()
	})

	t.Setenv("ADMIN_CACHE_PATH", blockedPath)
	if err := adminCacheInst.pruneGroups(map[int64]struct{}{100: {}}); err == nil {
		t.Fatal("persisting to a directory must fail")
	}
	if known, _ := adminCacheInst.isAdmin(200, 2); known {
		t.Fatal("unmanaged group should be removed from memory even before retry")
	}

	t.Setenv("ADMIN_CACHE_PATH", validPath)
	if err := adminCacheInst.pruneGroups(map[int64]struct{}{100: {}}); err != nil {
		t.Fatalf("dirty cache should retry persistence after path recovery: %v", err)
	}
	raw, err := os.ReadFile(validPath)
	if err != nil {
		t.Fatal(err)
	}
	var persisted adminCacheSnapshot
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	if len(persisted.ByChat) != 1 || persisted.ByChat[100][1] != true {
		t.Fatalf("retry persisted the wrong cache snapshot: %+v", persisted.ByChat)
	}
}

func TestReconcileManagedGroupDerivedStatePrunesOnlyDerivedSources(t *testing.T) {
	previousConfig := common.GetConfig()
	t.Cleanup(func() { common.SetConfig(previousConfig) })
	common.SetConfig(&common.Config{ManagedGroups: []common.GroupEntry{{ID: 100, Name: "保留群"}}})

	cachePath := filepath.Join(t.TempDir(), "admin_cache.json")
	t.Setenv("ADMIN_CACHE_PATH", cachePath)
	adminCacheInst.mu.Lock()
	previousCache := cloneAdminCacheEntries(adminCacheInst.byChat)
	previousGeneration, previousDirty := adminCacheInst.generation, adminCacheInst.dirty
	adminCacheInst.byChat = map[int64]map[int64]bool{
		100: {1: true},
		200: {2: true},
	}
	adminCacheInst.generation = 1
	adminCacheInst.dirty = false
	adminCacheInst.mu.Unlock()
	t.Cleanup(func() {
		adminCacheInst.mu.Lock()
		adminCacheInst.byChat = previousCache
		adminCacheInst.generation = previousGeneration
		adminCacheInst.dirty = previousDirty
		adminCacheInst.mu.Unlock()
	})

	whitelist.ResetForTest()
	t.Cleanup(whitelist.ResetForTest)
	if err := whitelist.Configure(filepath.Join(t.TempDir(), "whitelist.json")); err != nil {
		t.Fatal(err)
	}
	if err := whitelist.AddManual(whitelist.Entry{UserID: 1, Name: "手工管理员"}); err != nil {
		t.Fatal(err)
	}
	if err := whitelist.SyncAdminGroup(200, []whitelist.AdminIdentity{{UserID: 1}, {UserID: 2}}); err != nil {
		t.Fatal(err)
	}

	if err := ReconcileManagedGroupDerivedState(); err != nil {
		t.Fatal(err)
	}
	if known, _ := adminCacheInst.isAdmin(200, 2); known {
		t.Fatal("derived admin cache for removed group was retained")
	}
	entries := whitelist.Snapshot()
	if len(entries) != 1 || entries[0].UserID != 1 || !entries[0].Manual || len(entries[0].AdminGroups) != 0 {
		t.Fatalf("reconciliation must preserve manual source and remove automatic source: %+v", entries)
	}
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("pruned cache was not persisted: %v", err)
	}
}

func cloneAdminCacheEntries(src map[int64]map[int64]bool) map[int64]map[int64]bool {
	copy := make(map[int64]map[int64]bool, len(src))
	for chatID, users := range src {
		copyUsers := make(map[int64]bool, len(users))
		for userID, isAdmin := range users {
			copyUsers[userID] = isAdmin
		}
		copy[chatID] = copyUsers
	}
	return copy
}

func TestAdminCacheRefreshMerge(t *testing.T) {
	adminCacheInst.mu.Lock()
	adminCacheInst.byChat = map[int64]map[int64]bool{}
	adminCacheInst.mu.Unlock()

	// 模拟 ChatMember 事件写入的回退条目（管理员 + 普通用户）
	adminCacheInst.setUser(400, 1, true)  // 管理员（与刷新列表一致）
	adminCacheInst.setUser(400, 2, false) // 普通用户（刷新列表没有，应保留）
	adminCacheInst.setUser(400, 3, false) // 普通用户（刷新列表没有，应保留）

	// 模拟 GetChatAdministrators 结果：管理员 1、4
	members := []struct {
		id     int64
		status string
	}{
		{1, "administrator"},
		{4, "creator"},
	}
	newSet := make(map[int64]bool, len(members))
	for _, m := range members {
		newSet[m.id] = true
	}
	adminCacheInst.mu.Lock()
	old := adminCacheInst.byChat[400]
	merged := make(map[int64]bool, len(newSet))
	for k, v := range newSet {
		merged[k] = v
	}
	for uid, isAdm := range old {
		if !isAdm && len(merged) < adminCacheMaxNonAdmin {
			merged[uid] = false
		}
	}
	adminCacheInst.byChat[400] = merged
	adminCacheInst.mu.Unlock()

	if known, isAdm := adminCacheInst.isAdmin(400, 1); !known || !isAdm {
		t.Fatal("管理员 1 应命中")
	}
	if known, isAdm := adminCacheInst.isAdmin(400, 4); !known || !isAdm {
		t.Fatal("新管理员 4 应命中")
	}
	if known, isAdm := adminCacheInst.isAdmin(400, 2); !known || isAdm {
		t.Fatalf("普通用户 2 应保留为非管理员: known=%v isAdmin=%v", known, isAdm)
	}
	if known, _ := adminCacheInst.isAdmin(400, 99); known {
		t.Fatal("不在列表的用户不应命中")
	}
}

func TestHandleChatMemberUpdate(t *testing.T) {
	adminCacheInst.mu.Lock()
	adminCacheInst.byChat = map[int64]map[int64]bool{}
	adminCacheInst.mu.Unlock()

	// 晋升管理员 → 缓存 true
	handleChatMemberUpdate(&tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: 500},
		NewChatMember: tgbotapi.ChatMember{User: &tgbotapi.User{ID: 11}, Status: "administrator"},
	})
	if known, isAdm := adminCacheInst.isAdmin(500, 11); !known || !isAdm {
		t.Fatal("晋升后应识别为管理员")
	}
	// 降职/退群 → 缓存 false
	handleChatMemberUpdate(&tgbotapi.ChatMemberUpdated{
		Chat:          tgbotapi.Chat{ID: 500},
		NewChatMember: tgbotapi.ChatMember{User: &tgbotapi.User{ID: 11}, Status: "member"},
	})
	if known, isAdm := adminCacheInst.isAdmin(500, 11); !known || isAdm {
		t.Fatalf("降职后应非管理员: known=%v isAdmin=%v", known, isAdm)
	}
}

func TestAdminCachePersistsAndReloads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin_cache.json")
	t.Setenv("ADMIN_CACHE_PATH", path)
	adminCacheInst.mu.Lock()
	adminCacheInst.byChat = map[int64]map[int64]bool{}
	adminCacheInst.mu.Unlock()
	adminCacheInst.setUser(600, 42, true)
	if err := adminCacheInst.persist(); err != nil {
		t.Fatalf("persist admin cache: %v", err)
	}
	if mode, err := os.Stat(path); err != nil || mode.Mode().Perm() != 0o600 {
		t.Fatalf("admin cache must be private, stat=%v err=%v", mode, err)
	}

	adminCacheInst.mu.Lock()
	adminCacheInst.byChat = map[int64]map[int64]bool{}
	adminCacheInst.mu.Unlock()
	adminCacheInst.loadPersisted()
	if known, isAdm := adminCacheInst.isAdmin(600, 42); !known || !isAdm {
		t.Fatalf("persisted administrator not restored: known=%v admin=%v", known, isAdm)
	}
}

func TestUnknownAdminDoesNotFallbackToNetwork(t *testing.T) {
	adminCacheInst.mu.Lock()
	adminCacheInst.byChat = map[int64]map[int64]bool{}
	adminCacheInst.mu.Unlock()
	if isAdmin, known := isChatAdmin(nil, 601, 43); known || isAdmin {
		t.Fatalf("unknown identity must remain ordinary/unknown: admin=%v known=%v", isAdmin, known)
	}
}

// ── AI 提示前缀（08-05 性能优化：静态部分缓存，内容不得退化） ──

func TestAIPromptPrefixContent(t *testing.T) {
	if !strings.HasPrefix(aiPromptPrefix, "你是 Telegram 城市生活群的资深内容审核员") {
		t.Error("前缀应保留完整开场白")
	}
	for _, must := range []string{
		"核心判断思路", "重点识别以下含蓄引流套路", "判断依据", "避免误杀",
		"姓名 × 广告", "多账号轮换试探", "无意义英文字母/数字试探",
	} {
		if !strings.Contains(aiPromptPrefix, must) {
			t.Errorf("前缀缺少关键段落: %q", must)
		}
	}
	if strings.Contains(aiPromptPrefix, "\n最新消息：") {
		t.Error("「\n最新消息：」是动态部分，不应进入静态前缀")
	}
}
