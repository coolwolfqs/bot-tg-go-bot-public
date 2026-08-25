package platform

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"tg-go-bot/internal/common"
)

// managedGroupRemovalPhase is a small durable saga around an irreversible
// Telegram leave. The intent is written before LeaveChat, so a crash cannot
// leave a successful external action with no local way to finish config
// removal. The config snapshot remains the authority for all derived state.
type managedGroupRemovalPhase string

const (
	managedGroupRemovalLeavePending  managedGroupRemovalPhase = "leave_pending"
	managedGroupRemovalConfigPending managedGroupRemovalPhase = "config_pending"
)

type managedGroupRemoval struct {
	ChatID    int64                    `json:"chat_id"`
	ChatName  string                   `json:"chat_name,omitempty"`
	Reason    string                   `json:"reason"`
	Phase     managedGroupRemovalPhase `json:"phase"`
	CreatedAt string                   `json:"created_at"`
	UpdatedAt string                   `json:"updated_at"`
}

type managedGroupRemovalSnapshot struct {
	Version     int                   `json:"version"`
	GeneratedAt string                `json:"generated_at"`
	Items       []managedGroupRemoval `json:"items"`
}

type managedGroupRemovalStore struct {
	mu      sync.Mutex
	path    string
	loaded  bool
	dirty   bool
	entries map[int64]managedGroupRemoval
}

var pendingManagedGroupRemovalStore = &managedGroupRemovalStore{
	entries: map[int64]managedGroupRemoval{},
}

func managedGroupRemovalPath() string {
	if path := strings.TrimSpace(os.Getenv("MANAGED_GROUP_REMOVALS_PATH")); path != "" {
		return path
	}
	if path := strings.TrimSpace(common.GetConfigPath()); path != "" {
		return filepath.Join(filepath.Dir(path), "managed_group_removals.json")
	}
	return "/var/lib/tg-go-bot/managed_group_removals.json"
}

func (s *managedGroupRemovalStore) ensureLoadedLocked() error {
	path := managedGroupRemovalPath()
	if s.loaded && s.path == path {
		return nil
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("读取托管群退群补偿记录失败: %w", err)
		}
		s.path = path
		s.loaded = true
		s.dirty = false
		s.entries = map[int64]managedGroupRemoval{}
		return nil
	}

	var snapshot managedGroupRemovalSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return fmt.Errorf("解析托管群退群补偿记录失败: %w", err)
	}
	next := make(map[int64]managedGroupRemoval, len(snapshot.Items))
	for _, item := range snapshot.Items {
		if item.ChatID == 0 || item.Reason == "" || (item.Phase != managedGroupRemovalLeavePending && item.Phase != managedGroupRemovalConfigPending) {
			return fmt.Errorf("托管群退群补偿记录包含无效项")
		}
		if _, duplicate := next[item.ChatID]; duplicate {
			return fmt.Errorf("托管群退群补偿记录包含重复群组: %d", item.ChatID)
		}
		next[item.ChatID] = item
	}
	s.path = path
	s.loaded = true
	s.dirty = false
	s.entries = next
	return nil
}

func (s *managedGroupRemovalStore) persistLocked() error {
	items := make([]managedGroupRemoval, 0, len(s.entries))
	for _, item := range s.entries {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ChatID < items[j].ChatID })
	raw, err := json.MarshalIndent(managedGroupRemovalSnapshot{
		Version:     1,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Items:       items,
	}, "", "  ")
	if err == nil {
		err = common.AtomicWriteFile(s.path, raw, 0600)
	}
	if err != nil {
		s.dirty = true
		return err
	}
	s.dirty = false
	return nil
}

// queueManagedGroupRemoval writes an actionable intent before a policy-driven
// LeaveChat. A config_pending event is allowed to upgrade an existing intent,
// but no path can downgrade an already observed successful leave back to a
// leave_pending request.
func queueManagedGroupRemoval(chatID int64, chatName, reason string, phase managedGroupRemovalPhase) error {
	if chatID == 0 || strings.TrimSpace(reason) == "" {
		return fmt.Errorf("托管群退群补偿记录参数无效")
	}
	if phase != managedGroupRemovalLeavePending && phase != managedGroupRemovalConfigPending {
		return fmt.Errorf("托管群退群补偿阶段无效")
	}

	s := pendingManagedGroupRemovalStore
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	item, exists := s.entries[chatID]
	if !exists {
		item = managedGroupRemoval{ChatID: chatID, CreatedAt: now}
	}
	if strings.TrimSpace(chatName) != "" {
		item.ChatName = strings.TrimSpace(chatName)
	}
	item.Reason = strings.TrimSpace(reason)
	if item.Phase != managedGroupRemovalConfigPending {
		item.Phase = phase
	}
	item.UpdatedAt = now
	s.entries[chatID] = item
	s.dirty = true
	return s.persistLocked()
}

func markManagedGroupRemovalConfigPending(chatID int64, chatName, reason string) error {
	return queueManagedGroupRemoval(chatID, chatName, reason, managedGroupRemovalConfigPending)
}

func pendingManagedGroupRemovals() ([]managedGroupRemoval, error) {
	s := pendingManagedGroupRemovalStore
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return nil, err
	}
	if s.dirty {
		if err := s.persistLocked(); err != nil {
			return nil, err
		}
	}
	items := make([]managedGroupRemoval, 0, len(s.entries))
	for _, item := range s.entries {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ChatID < items[j].ChatID })
	return items, nil
}

func completeManagedGroupRemoval(chatID int64) error {
	s := pendingManagedGroupRemovalStore
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return err
	}
	if _, exists := s.entries[chatID]; !exists {
		return nil
	}
	delete(s.entries, chatID)
	s.dirty = true
	return s.persistLocked()
}

func cancelManagedGroupRemoval(chatID int64) error {
	return completeManagedGroupRemoval(chatID)
}

// resetManagedGroupRemovalStoreForTest forgets only process state. The next
// access reloads the same durable file, which lets tests exercise crash/restart
// recovery without touching unrelated paths.
func resetManagedGroupRemovalStoreForTest() {
	s := pendingManagedGroupRemovalStore
	s.mu.Lock()
	s.path = ""
	s.loaded = false
	s.dirty = false
	s.entries = map[int64]managedGroupRemoval{}
	s.mu.Unlock()
}
