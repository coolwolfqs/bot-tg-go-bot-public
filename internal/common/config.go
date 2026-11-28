package common

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ── 配置结构 ──────────────────────────────────────────────

type GroupEntry struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type Config struct {
	Version       int64        `json:"version,omitempty"`
	ManagedGroups []GroupEntry `json:"managed_groups"`
	BotToken      string       `json:"-"`
	APIBase       string       `json:"-"`
	APIKey        string       `json:"-"`
	AIModel       string       `json:"-"`
	// AIFallbackModels 备用 AI 模型列表（AI_MODEL_FALLBACK 环境变量，逗号分隔，08-07）：
	// 主模型调用失败（网络错误/HTTP 非 2xx/超时/响应解析失败）时按顺序回退重试。
	AIFallbackModels []string `json:"-"`
	// OwnerID 机器人主人 Telegram ID：配置后机器人只在主人仍在群内的群运行；
	// 主人离群时自动退出。ManagedGroups 仅表示已纳管群，不参与新群邀请准入。
	OwnerID int64 `json:"owner_id"`
}

// ── 词表外置 + 热加载（08-09 优化建议 4.2） ─────────────────
//
// 背景：5 张手工词表硬编码在 Go 源码（KeywordPatterns ~150 条、shortSensitiveWords ~55、
// usernameScore ~50、bioScore ~60、shortWhitelist ~200）→ 每次加词都要重新编译+部署
// （8 月已上线 5 次），部署窗口丢更新。
//
// 方案：wordlists.json 外置覆盖（路径 WORDLISTS_PATH 环境变量，默认 /opt/tg-unban-bot/wordlists.json），
// 支持热加载——检测到文件变化重编译 AC 自动机（构建 ~ms 级），零重启。
//
// 语义：文件存在的节（非空）整体替换内置默认（单一数据源，可完整增删该节）；
// 节缺失/为空 → 保持内置默认。文件缺失/解析失败 → 全部内置默认（行为与旧版完全一致）。

type WordlistEntry struct {
	Pattern    string  `json:"pattern"`
	Category   string  `json:"category"`
	Confidence float64 `json:"confidence"`
	// Tag R154（P1-6）：业务细分大类（escort/gambling/gray_market/lead/other），
	// 可选字段，完全兼容原有 ad/porn 处置主分类。
	Tag string `json:"tag,omitempty"`
}

// InferWordlistTag 根据词条文本与主分类自动推断业务细分大类（escort/gambling/gray_market/lead/other）。
func InferWordlistTag(pattern, category string) string {
	p := strings.ToLower(strings.TrimSpace(pattern))
	cat := strings.ToLower(strings.TrimSpace(category))
	if cat == "porn" {
		return "escort"
	}
	gamblingTerms := []string{
		"赌博", "博彩", "菠菜", "盘口", "开元", "棋牌", "百家乐", "德州", "彩票", "时时彩",
		"六合彩", "捕鱼", "首存", "彩金", "流水", "pg电子", "体育投注", "竞猜", "滚球", "麻将群",
		"威尼斯人", "新葡京", "北京赛车", "幸运飞艇", "回血上岸", "红单推荐", "足球推荐", "非凡娱乐", "喜爆大奖", "注册就送", "注册送", "杀猪盘",
	}
	for _, t := range gamblingTerms {
		if strings.Contains(p, t) {
			return "gambling"
		}
	}
	escortTerms := []string{
		"招嫖", "约炮", "外围", "嫩模", "少妇", "甜妹", "上门", "包夜", "楼凤", "兼职妹",
		"空降", "修车", "喝茶", "按摩", "spa", "陪玩", "38d", "胸大", "会叫", "选妃", "资源群",
		"会+所", "在线约", "推荐妹子", "年轻漂亮", "年青漂亮", "青春貌美", "寂寞了男人来", "男人来",
		"找女搭子", "找男搭子", "处对象", "微醺", "合得来", "不高冷", "好相处", "没架子", "求带走",
		"撩你", "撩我", "催情药", "听话水", "迷药", "见面", "附近", "七夕", "歪处", "外炪",
	}
	for _, t := range escortTerms {
		if strings.Contains(p, t) {
			return "escort"
		}
	}
	grayTerms := []string{
		"外挂", "dma", "透视", "自瞄", "软路由", "雷达", "拉闸", "发票", "代开", "接码",
		"实名", "成品号", "tg号", "u商", "跑分", "洗钱", "四件套", "黑产", "社工库", "查档",
		"轰炸", "代考", "办证", "银行卡", "usdt", "搬砖", "承兑",
		"买号", "卖号", "收号", "号出售", "出售成品", "出售账号", "账号出售", "成品卡", "注册卡", "卡商",
		"国际卡", "企业gv", "企鹅号", "飞机号", "抖音号", "esim", "getchatsms", "假币", "假钞", "包过验钞",
		"套现", "花呗套现", "无抵押贷款", "白户包下", "秒下款", "不看征信", "走私苹果", "免税", "免.税",
		"水果机", "水果機", "水果..机", "水果折叠", "笑气", "上头电子烟", "摇头丸", "代刷", "代收", "垫付单",
		"带码收款", "公群交易", "公群担保", "担保做单", "能量批发", "能量收购", "币圈带单", "质押挖矿",
		"链上收益", "荐股", "保本高息", "稳赚不赔", "零风险", "0风险", "双向软件", "冒充客服", "退款链接",
		"洗浅", "倒苻", "面付", "面符", "面附", "同城付", "充值卡密", "抖币", "渠道正品", "现货秒发",
		"现.货.秒.发", "出货可验", "当日下单", "当.日.下.单", "低价出正品", "低價出正品", "转手一台", "轉手一臺",
		"拿货", "k.多", "k多", "五千多",
	}
	for _, t := range grayTerms {
		if strings.Contains(p, t) {
			return "gray_market"
		}
	}
	leadTerms := []string{
		"加我", "私聊", "滴滴", "联系", "进群", "频道", "主页", "简介", "竹叶", "蒹介",
		"代理", "招商", "推广", "投放", "兼职", "日入", "副业", "刷单", "资源", "导航",
		"停用", "迁移", "特价", "免费领", "福利", "内部", "稳定",
		"qq", "微信", "薇信", "加薇", "加卫星", "bot发", "加bot", "拉bot", "邀请bot", "机器人发",
		"发广告", "发完就跑", "发完退群", "进来发", "帮我发", "来发", "加群领", "转发领", "扫码加入",
		"点击链接", "关注返利", "返利", "佣金", "一单一结", "日结", "日进", "日搞", "日撸", "日新",
		"每天收入", "每小时", "天天收米", "睡后收", "躺赚", "带你赚钱", "带你入场", "带单赚钱", "赚钱项目",
		"风口项目", "风口招人", "新项目", "项牧", "搞钱", "净赚", "做单", "做演员", "演员", "打字员",
		"点赞员", "点赞任务", "手工活", "外包", "招募", "充电宝招人", "内幕群", "开会员找我", "客服",
		"批量合作", "限时优惠", "限时特惠", "尤惠", "特介", "特芥", "猪叶莱", "仅需", "仅.",
		"免费搜", "搜想要的", "就进这", "立即注册", "双赢", "不套路", "空闲", "看完别声张", "比我上班强", "真后悔没早到",
	}
	for _, t := range leadTerms {
		if strings.Contains(p, t) {
			return "lead"
		}
	}
	return "other"
}

// WordlistsFile 外置词表文件结构（各节对应内置词表的覆盖源）
type WordlistsFile struct {
	Version         int64           `json:"version,omitempty"`
	UpdatedAt       string          `json:"updated_at,omitempty"`
	KeywordPatterns []WordlistEntry `json:"keyword_patterns"`
	ShortSensitive  []string        `json:"short_sensitive"`
	FwdProbeWords   []string        `json:"fwd_probe_words"`
	KnownProbeWords []string        `json:"known_probe_words"`
}

var wordlistsMu sync.Mutex

// WordlistsPath 词表文件路径（可用 WORDLISTS_PATH 覆盖）
func WordlistsPath() string {
	if p := os.Getenv("WORDLISTS_PATH"); p != "" {
		return p
	}
	return "/opt/tg-unban-bot/wordlists.json"
}

// LoadWordlistsFile 读取词表文件；文件缺失/解析失败 → 返回 nil（调用方用内置默认）。
func LoadWordlistsFile() *WordlistsFile {
	wordlistsMu.Lock()
	defer wordlistsMu.Unlock()
	return loadWordlistsFileLocked()
}

func loadWordlistsFileLocked() *WordlistsFile {
	data, err := os.ReadFile(WordlistsPath())
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			// 权限/IO 错误必须显式告警，不能伪装成“文件不存在”（63 曾因 root 属主 EACCES 导致词表为空）。
			log.Printf("[词表] ⚠️ 读取失败（权限或 IO 错误，使用内置默认）: %v", err)
		}
		return nil
	}
	var f WordlistsFile
	if err := json.Unmarshal(data, &f); err != nil {
		log.Printf("[词表] 解析失败（忽略，使用内置默认）: %v", err)
		return nil
	}
	if f.Version <= 0 {
		f.Version = 1
	}
	return &f
}

// PublishWordlists 是控制面的唯一词表写入入口；使用同目录原子替换，
// moderation 的热加载 watcher 会在下一周期应用新版本。
func PublishWordlists(next WordlistsFile) error {
	wordlistsMu.Lock()
	defer wordlistsMu.Unlock()
	current := loadWordlistsFileLocked()
	currentVersion := int64(1)
	if current != nil && current.Version > 0 {
		currentVersion = current.Version
	}
	next.Version = currentVersion + 1
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return writeWordlistsLocked(next, "wordlists_publish")
}

// RestoreWordlists restores a prior file snapshot during a compensating
// ChangeSet rollback. A nil snapshot means the resource did not exist before
// the transaction and should be removed.
func RestoreWordlists(previous *WordlistsFile) error {
	wordlistsMu.Lock()
	defer wordlistsMu.Unlock()
	if previous == nil {
		if err := os.Remove(WordlistsPath()); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	next := *previous
	if next.Version <= 0 {
		next.Version = 1
	}
	return writeWordlistsLocked(next, "wordlists_restore")
}

// WordlistsVersion returns the durable resource version. A missing legacy
// file is treated as version 1 so introducing the catalog does not mutate the
// first boot behavior.
func WordlistsVersion() int64 {
	wordlistsMu.Lock()
	defer wordlistsMu.Unlock()
	if current := loadWordlistsFileLocked(); current != nil && current.Version > 0 {
		return current.Version
	}
	return 1
}

func writeWordlistsLocked(next WordlistsFile, action string) error {
	for _, entry := range next.KeywordPatterns {
		if strings.TrimSpace(entry.Pattern) == "" || entry.Confidence < 0 || entry.Confidence > 1 {
			return fmt.Errorf("关键词条目无效")
		}
	}
	target := WordlistsPath()
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := AtomicWriteFile(target, raw, 0600); err != nil {
		return err
	}
	_ = AppendAudit(filepath.Join(filepath.Dir(target), "wordlists-audit.jsonl"), map[string]any{
		"action":  action,
		"version": next.Version,
		"at":      next.UpdatedAt,
	})
	return nil
}

// ApplyKeywordPatterns 应用关键词词表并重建 AC 自动机（启动 + 热加载调用）
func ApplyKeywordPatterns(entries []WordlistEntry) {
	kws := make([]KeywordHit, 0, len(entries))
	for _, p := range entries {
		if p.Pattern == "" {
			continue
		}
		kws = append(kws, KeywordHit{Pattern: p.Pattern, Category: p.Category, Confidence: p.Confidence})
	}
	ReloadKeywordAC(kws)
}

// ── 全局状态（线程安全） ──────────────────────────────────

var (
	cfgMu        sync.RWMutex
	cfg          *Config
	configPath   string
	configSaveMu sync.Mutex

	managedGroupSubscriberMu   sync.RWMutex
	managedGroupSubscribers    = map[uint64]ManagedGroupChangeSubscriber{}
	managedGroupSubscriberNext uint64
)

// ManagedGroupChangeSubscriber observes a successfully published managed-group
// snapshot.  Subscribers are invoked only after config.json and the in-memory
// snapshot agree, and outside the config locks; consumers therefore cannot
// accidentally turn a derived-state failure into a failed configuration write.
//
// The callback is a composition-root seam, not a dependency edge: common does
// not import moderation, whitelist, or platform merely to notify their owners.
type ManagedGroupChangeSubscriber func(*Config)

// SubscribeManagedGroupChanges registers a best-effort observer and returns
// an idempotent unsubscribe function.  A subscriber panic is isolated so a
// published configuration remains authoritative even if a derived-state worker
// has a defect.
func SubscribeManagedGroupChanges(subscriber ManagedGroupChangeSubscriber) func() {
	if subscriber == nil {
		return func() {}
	}
	managedGroupSubscriberMu.Lock()
	managedGroupSubscriberNext++
	id := managedGroupSubscriberNext
	managedGroupSubscribers[id] = subscriber
	managedGroupSubscriberMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			managedGroupSubscriberMu.Lock()
			delete(managedGroupSubscribers, id)
			managedGroupSubscriberMu.Unlock()
		})
	}
}

func notifyManagedGroupChange(snapshot *Config) {
	managedGroupSubscriberMu.RLock()
	subscribers := make([]ManagedGroupChangeSubscriber, 0, len(managedGroupSubscribers))
	for _, subscriber := range managedGroupSubscribers {
		subscribers = append(subscribers, subscriber)
	}
	managedGroupSubscriberMu.RUnlock()

	for _, subscriber := range subscribers {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					log.Printf("[托管群] 派生状态订阅者 panic 已隔离: %v", recovered)
				}
			}()
			subscriber(cloneConfig(snapshot))
		}()
	}
}

// cloneConfig 返回配置的深拷贝。
//
// 配置会被审核、控制面和入群事件并发读取；如果把全局指针直接暴露出去，
// 任一业务线对 ManagedGroups/AIFallbackModels 的修改都会绕过 cfgMu，造成
// 竞态，甚至让 SaveConfig 在序列化过程中读到半更新的切片。所有读取方只拿
// 快照，修改必须走 AddGroup/RemoveGroup/SetConfig。
func cloneConfig(c *Config) *Config {
	if c == nil {
		return nil
	}
	out := *c
	out.ManagedGroups = append([]GroupEntry(nil), c.ManagedGroups...)
	out.AIFallbackModels = append([]string(nil), c.AIFallbackModels...)
	return &out
}

// GetConfig 返回当前配置的只读快照，修改请用 AddGroup/RemoveGroup。
func GetConfig() *Config {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return cloneConfig(cfg)
}

// SetConfig 设置配置；保存调用方切片的深拷贝，避免外部继续修改全局状态。
func SetConfig(c *Config) {
	configSaveMu.Lock()
	defer configSaveMu.Unlock()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	if c != nil && c.Version <= 0 {
		c = cloneConfig(c)
		c.Version = 1
	}
	cfg = cloneConfig(c)
}

// ConfigVersion 返回托管群配置资源的独立版本。它不能复用 settings.json
// 的版本，否则新增/移除群组会和策略发布互相制造无关的乐观锁冲突。
func ConfigVersion() int64 {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	if cfg == nil || cfg.Version <= 0 {
		return 1
	}
	return cfg.Version
}

// SetConfigPath 保存配置文件路径
func SetConfigPath(path string) {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	configPath = path
}

// GetConfigPath 获取配置文件路径
func GetConfigPath() string {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return configPath
}

// ── JSON 配置格式（只包含可序列化字段） ───────────────────

type jsonConfig struct {
	Version int64        `json:"version,omitempty"`
	Groups  []GroupEntry `json:"managed_groups"`
	OwnerID int64        `json:"owner_id,omitempty"`
}

// LoadJSONConfig 从 config.json 加载配置（通过环境变量指定路径）
func LoadJSONConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置失败: %w", err)
	}

	var jc jsonConfig
	if err := json.Unmarshal(data, &jc); err != nil {
		return nil, fmt.Errorf("解析配置失败: %w", err)
	}

	version := jc.Version
	if version <= 0 {
		version = 1
	}
	return &Config{
		Version:          version,
		ManagedGroups:    jc.Groups,
		OwnerID:          jc.OwnerID,
		BotToken:         os.Getenv("BOT_TOKEN"),
		APIBase:          os.Getenv("API_BASE"),
		APIKey:           os.Getenv("API_KEY"),
		AIModel:          os.Getenv("AI_MODEL"),
		AIFallbackModels: ParseModelList(os.Getenv("AI_MODEL_FALLBACK")),
	}, nil
}

// ParseModelList 解析逗号分隔的模型列表（去空白/去空项）——
// 供 AI_MODEL_FALLBACK（备用模型链）使用。
func ParseModelList(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// SaveConfig 将当前配置写入磁盘
func SaveConfig(path string) error {
	if path == "" {
		return fmt.Errorf("配置路径为空")
	}
	// 多个业务线可能同时触发保存（入群事件、/target、控制台热更新）。
	// 只用临时文件仍可能出现“旧快照最后 rename”覆盖新快照，因此把整个
	// snapshot→write→rename 序列串行化。
	configSaveMu.Lock()
	defer configSaveMu.Unlock()
	cfgMu.RLock()
	snapshot := cloneConfig(cfg)
	cfgMu.RUnlock()
	if snapshot == nil {
		return fmt.Errorf("配置尚未初始化")
	}
	return saveConfigSnapshot(path, snapshot)
}

func saveConfigSnapshot(path string, snapshot *Config) error {
	if snapshot == nil {
		return fmt.Errorf("配置快照为空")
	}
	version := snapshot.Version
	if version <= 0 {
		version = 1
	}
	jc := jsonConfig{Version: version, Groups: snapshot.ManagedGroups, OwnerID: snapshot.OwnerID}
	data, err := json.MarshalIndent(jc, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化配置失败: %w", err)
	}

	// 配置被控制面和入群事件共同更新，统一通过原子持久化工具替换，
	// 避免热加载或重启时读到截断 JSON。
	if err := AtomicWriteFile(path, data, 0600); err != nil {
		return fmt.Errorf("写入配置失败: %w", err)
	}
	return nil
}

// ValidateManagedGroups 校验控制面提交的托管群快照。群组配置是完整替换，
// 不接受重复 ID、空名称或零 ID，避免控制台把机器人切换到不可解释的部分状态。
func ValidateManagedGroups(groups []GroupEntry) error {
	if len(groups) > 1000 {
		return fmt.Errorf("托管群组数量超过上限")
	}
	seen := make(map[int64]struct{}, len(groups))
	for i := range groups {
		name := strings.TrimSpace(groups[i].Name)
		if groups[i].ID == 0 || name == "" || len([]rune(name)) > 200 {
			return fmt.Errorf("第 %d 个群组必须包含有效 ID 和名称", i+1)
		}
		if _, ok := seen[groups[i].ID]; ok {
			return fmt.Errorf("群组 %d 重复", groups[i].ID)
		}
		seen[groups[i].ID] = struct{}{}
	}
	return nil
}

// PublishManagedGroups 是托管群配置的唯一控制面发布入口。
// 它使用独立的 config version，并在写盘成功后才替换内存快照。
func PublishManagedGroups(expectedVersion int64, groups []GroupEntry, ownerID int64, note string) (*Config, error) {
	normalizedGroups := append([]GroupEntry(nil), groups...)
	for i := range normalizedGroups {
		normalizedGroups[i].Name = strings.TrimSpace(normalizedGroups[i].Name)
	}
	if err := ValidateManagedGroups(normalizedGroups); err != nil {
		return GetConfig(), err
	}
	configSaveMu.Lock()
	cfgMu.Lock()
	if cfg == nil {
		cfgMu.Unlock()
		configSaveMu.Unlock()
		return nil, fmt.Errorf("配置尚未初始化")
	}
	currentVersion := cfg.Version
	if currentVersion <= 0 {
		currentVersion = 1
	}
	if currentVersion != expectedVersion {
		current := cloneConfig(cfg)
		cfgMu.Unlock()
		configSaveMu.Unlock()
		return current, fmt.Errorf("resource version conflict: current=%d expected=%d", currentVersion, expectedVersion)
	}
	path := configPath
	if path == "" {
		current := cloneConfig(cfg)
		cfgMu.Unlock()
		configSaveMu.Unlock()
		return current, fmt.Errorf("配置路径为空")
	}
	next := cloneConfig(cfg)
	next.Version = currentVersion + 1
	next.ManagedGroups = normalizedGroups
	next.OwnerID = ownerID
	if err := saveConfigSnapshot(path, next); err != nil {
		current := cloneConfig(cfg)
		cfgMu.Unlock()
		configSaveMu.Unlock()
		return current, err
	}
	cfg = cloneConfig(next)
	published := cloneConfig(next)
	cfgMu.Unlock()
	writeConfigAudit(path, next.Version, note)
	configSaveMu.Unlock()

	notifyManagedGroupChange(published)
	return published, nil
}

// AddManagedGroup publishes one group mutation through the same versioned,
// audited path used by the control API. It is the adapter entry point for
// Telegram membership events and legacy /target commands.
func AddManagedGroup(id int64, name string, ownerID int64, note string) (*Config, bool, error) {
	cfg := GetConfig()
	if cfg == nil {
		return nil, false, fmt.Errorf("配置尚未初始化")
	}
	for _, group := range cfg.ManagedGroups {
		if group.ID == id {
			return cfg, false, nil
		}
	}
	next := append([]GroupEntry(nil), cfg.ManagedGroups...)
	next = append(next, GroupEntry{ID: id, Name: name})
	published, err := PublishManagedGroups(cfg.Version, next, ownerID, note)
	return published, err == nil, err
}

// RemoveManagedGroup publishes one group removal and returns the previous
// display name for the Telegram adapter response.
func RemoveManagedGroup(id int64, ownerID int64, note string) (*Config, string, bool, error) {
	cfg := GetConfig()
	if cfg == nil {
		return nil, "", false, fmt.Errorf("配置尚未初始化")
	}
	name := "未知群组"
	found := false
	next := make([]GroupEntry, 0, len(cfg.ManagedGroups))
	for _, group := range cfg.ManagedGroups {
		if group.ID == id {
			name = group.Name
			found = true
			continue
		}
		next = append(next, group)
	}
	if !found {
		return cfg, name, false, nil
	}
	published, err := PublishManagedGroups(cfg.Version, next, ownerID, note)
	return published, name, err == nil, err
}

// ReloadConfig validates and swaps a complete config snapshot without writing
// it back. Reload is an explicit operator action; it must never silently
// discard malformed or structurally unsafe state.
func ReloadConfig(path string) (*Config, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("配置路径为空")
	}
	next, err := LoadJSONConfig(path)
	if err != nil {
		return nil, err
	}
	groups := append([]GroupEntry(nil), next.ManagedGroups...)
	for i := range groups {
		groups[i].Name = strings.TrimSpace(groups[i].Name)
	}
	if err := ValidateManagedGroups(groups); err != nil {
		return nil, err
	}
	next.ManagedGroups = groups
	SetConfigPath(path)
	SetConfig(next)
	published := GetConfig()
	notifyManagedGroupChange(published)
	return published, nil
}

func writeConfigAudit(path string, version int64, note string) {
	row := map[string]any{
		"at":      time.Now().UTC().Format(time.RFC3339Nano),
		"action":  "managed_groups_publish",
		"version": version,
		"note":    note,
	}
	audit := filepath.Join(filepath.Dir(path), "config-audit.jsonl")
	_ = AppendAudit(audit, row)
}

// ── 群组管理 ──────────────────────────────────────────────

// GetManagedGroupIDs 返回所有托管群 ID 列表
func GetManagedGroupIDs() []int64 {
	cfg := GetConfig()
	if cfg == nil {
		return nil
	}
	ids := make([]int64, len(cfg.ManagedGroups))
	for i, g := range cfg.ManagedGroups {
		ids[i] = g.ID
	}
	return ids
}

// GetGroupName 根据群 ID 获取群名
func GetGroupName(cid int64) string {
	cfg := GetConfig()
	if cfg == nil {
		return "未知群组"
	}
	for _, g := range cfg.ManagedGroups {
		if g.ID == cid {
			return g.Name
		}
	}
	return "未知群组"
}

// GetOwnerID 机器人主人 ID（0 = 未配置；此时拒绝自动接管新群）
func GetOwnerID() int64 {
	cfg := GetConfig()
	if cfg == nil {
		return 0
	}
	return cfg.OwnerID
}

// IsManagedGroup 检查群是否在托管列表中
func IsManagedGroup(cid int64) bool {
	cfg := GetConfig()
	if cfg == nil {
		return false
	}
	for _, g := range cfg.ManagedGroups {
		if g.ID == cid {
			return true
		}
	}
	return false
}

// AddGroup 添加群到托管列表（线程安全）
func AddGroup(id int64, name string) bool {
	// 与 SaveConfig/PublishManagedGroups 使用同一把保存锁，避免“内存已追加、
	// 旧快照随后落盘”把并发入群更新覆盖掉。
	configSaveMu.Lock()
	defer configSaveMu.Unlock()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	if cfg == nil || id == 0 || strings.TrimSpace(name) == "" {
		return false
	}

	// 检查是否已存在
	for _, g := range cfg.ManagedGroups {
		if g.ID == id {
			return false // 已存在
		}
	}

	cfg.ManagedGroups = append(cfg.ManagedGroups, GroupEntry{ID: id, Name: strings.TrimSpace(name)})
	if cfg.Version <= 0 {
		cfg.Version = 1
	}
	cfg.Version++
	return true
}

// RemoveGroup 从托管列表移除群（线程安全）
func RemoveGroup(id int64) bool {
	configSaveMu.Lock()
	defer configSaveMu.Unlock()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	if cfg == nil {
		return false
	}

	for i, g := range cfg.ManagedGroups {
		if g.ID == id {
			cfg.ManagedGroups = append(cfg.ManagedGroups[:i], cfg.ManagedGroups[i+1:]...)
			if cfg.Version <= 0 {
				cfg.Version = 1
			}
			cfg.Version++
			return true
		}
	}
	return false // 未找到
}
