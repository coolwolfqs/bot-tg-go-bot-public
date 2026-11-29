package moderation

import (
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// R155（P3-1）：黑产昵称家族集群联防（专治「小十七49.9 果料 萝莉」等多马甲轮番刷屏）。
//
// 机制与防误杀边界：
//   - 仅在高置信自动处置（executeScoredRestriction / executeNoBanRestrictionNotice）时
//     登记发送者的归一化昵称骨架（去数字/emoji/标点/空格，要求 ≥4 字），正常群友永不建档。
//   - 60 分钟滑动窗口内，当同一昵称骨架（或共享 ≥5 字核心子串）出现 ≥2 个不同违规账号时，
//     激活该家族的跨群警戒。
//   - 后续同家族新马甲在任何托管群首条发言即触发集群拦截（普通群直封、NoBan 群立刻删除+15分钟冷却），
//     老群友（isVeteranCleanMember）100% 豁免。

const (
	familyClusterWindow          = 60 * time.Minute
	familyClusterMinClones       = 2
	familyClusterMinSkeletonLen  = 4
	familyClusterMinSubstringLen = 5
	familyClusterMaxSkeletons    = 1024
)

type familyClusterEntry struct {
	users     map[int64]time.Time
	updatedAt time.Time
}

var (
	familyClusterMu  sync.Mutex
	familyClusterMap = map[string]*familyClusterEntry{}
	familyClusterNow = time.Now
)

func resetFamilyClusterForTest() {
	familyClusterMu.Lock()
	familyClusterMap = map[string]*familyClusterEntry{}
	familyClusterNow = time.Now
	familyClusterMu.Unlock()
}

// normalizeFamilySkeleton 提取昵称核心词根骨架：去掉 (@handle)、数字、emoji、空白与符号，
// 仅保留汉字与小写英文字母，用于识别「小十七49.9 果料 萝莉」「嫩妹 小十七萝莉网课49.9」类同家族马甲。
func normalizeFamilySkeleton(displayName string) string {
	s := strings.TrimSpace(displayName)
	if idx := strings.Index(s, "(@"); idx >= 0 {
		s = s[:idx]
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if unicode.Is(unicode.Han, r) || (r >= 'a' && r <= 'z') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// familySkeletonsMatch 判断两个归一化骨架是否属于同一黑产家族：
// 1) 完全相等；2) 共享 ≥4 字连续词根；3) 共享 ≥5 个不同汉字且重叠率 ≥55%（抗插词变形，如「小十七果料萝莉」vs「嫩妹小十七萝莉网课」）。
func familySkeletonsMatch(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	ra := []rune(a)
	rb := []rune(b)
	const subLen = 4
	if len(ra) >= subLen && len(rb) >= subLen {
		shorter, longer := ra, string(rb)
		if len(rb) < len(ra) {
			shorter, longer = rb, string(ra)
		}
		for i := 0; i+subLen <= len(shorter); i++ {
			if strings.Contains(longer, string(shorter[i:i+subLen])) {
				return true
			}
		}
	}
	// 汉字集合重叠率匹配（要求至少 5 个共享汉字且覆盖较短骨架 ≥55%，防正常昵称误撞）
	setA := map[rune]struct{}{}
	for _, r := range ra {
		if unicode.Is(unicode.Han, r) {
			setA[r] = struct{}{}
		}
	}
	setB := map[rune]struct{}{}
	for _, r := range rb {
		if unicode.Is(unicode.Han, r) {
			setB[r] = struct{}{}
		}
	}
	minSet := len(setA)
	if len(setB) < minSet {
		minSet = len(setB)
	}
	if minSet < familyClusterMinSubstringLen {
		return false
	}
	shared := 0
	for r := range setA {
		if _, ok := setB[r]; ok {
			shared++
		}
	}
	return shared >= familyClusterMinSubstringLen && float64(shared)/float64(minSet) >= 0.55
}

func pruneFamilyClusterLocked(now time.Time) {
	cutoff := now.Add(-familyClusterWindow)
	for skel, entry := range familyClusterMap {
		for uid, ts := range entry.users {
			if !ts.After(cutoff) {
				delete(entry.users, uid)
			}
		}
		if len(entry.users) == 0 {
			delete(familyClusterMap, skel)
		}
	}
}

// recordFamilySpamHit 在高置信拦截后记录该账号的昵称家族骨架。
func recordFamilySpamHit(userID int64, displayName string) {
	if userID <= 0 {
		return
	}
	skel := normalizeFamilySkeleton(displayName)
	if utf8.RuneCountInString(skel) < familyClusterMinSkeletonLen {
		return
	}
	now := familyClusterNow()
	familyClusterMu.Lock()
	defer familyClusterMu.Unlock()

	if len(familyClusterMap) >= familyClusterMaxSkeletons {
		pruneFamilyClusterLocked(now)
		if len(familyClusterMap) >= familyClusterMaxSkeletons {
			familyClusterMap = map[string]*familyClusterEntry{}
		}
	}

	// 若与已有活跃家族骨架匹配，合并到同一家族桶下以累计不同马甲数。
	targetKey := skel
	for existingKey := range familyClusterMap {
		if familySkeletonsMatch(existingKey, skel) {
			targetKey = existingKey
			break
		}
	}
	entry := familyClusterMap[targetKey]
	if entry == nil {
		entry = &familyClusterEntry{users: map[int64]time.Time{}}
		familyClusterMap[targetKey] = entry
	}
	entry.users[userID] = now
	entry.updatedAt = now
	markRiskMemoryDirty()
}

// checkFamilyClusterAlert 检查新消息发送者是否命中活跃黑产昵称家族（≥2 个不同马甲在 60m 内高置信违规）。
// 老群友（isVeteranCleanMember）直接豁免。
func checkFamilyClusterAlert(userID int64, displayName string, historyLen int) (matched bool, skeleton string, cloneCount int) {
	if userID <= 0 || isVeteranCleanMember(userID, historyLen) {
		return false, "", 0
	}
	skel := normalizeFamilySkeleton(displayName)
	if utf8.RuneCountInString(skel) < familyClusterMinSkeletonLen {
		return false, "", 0
	}
	now := familyClusterNow()
	familyClusterMu.Lock()
	defer familyClusterMu.Unlock()
	pruneFamilyClusterLocked(now)

	for existingKey, entry := range familyClusterMap {
		if !familySkeletonsMatch(existingKey, skel) {
			continue
		}
		if len(entry.users) >= familyClusterMinClones {
			return true, existingKey, len(entry.users)
		}
	}
	return false, "", 0
}
