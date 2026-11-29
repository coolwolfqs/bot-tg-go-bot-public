// P1-6 / P2-7：词表业务分层体检与规则健康度聚合（C25）。
// 只读消费 BOT_DATA_DIR/wordlists.json 与 appeals-store（events.jsonl），
// 为控制台「规则 → 健康度与盘点」视图提供统一数据契约。
import fs from 'node:fs'
import path from 'node:path'
import { buildOverview, dataDirOf, RANGE_KEYS } from './appeals-store.js'

export const TAXONOMY_META = [
  { key: 'escort', label: '招嫖 / 色情服务', tone: 'danger' },
  { key: 'gambling', label: '赌博 / 盘口', tone: 'warning' },
  { key: 'gray_market', label: '灰产 / 外挂 / 发票', tone: 'violet' },
  { key: 'lead', label: '引流 / 推广', tone: 'brand' },
  { key: 'other', label: '其他未归类', tone: 'neutral' },
]

const GAMBLING_TERMS = [
  '赌博', '博彩', '菠菜', '盘口', '开元', '棋牌', '百家乐', '德州', '彩票', '时时彩', '六合彩', '捕鱼', '首存', '彩金', '流水', 'pg电子', '体育投注', '竞猜', '滚球', '麻将群',
  '威尼斯人', '新葡京', '北京赛车', '幸运飞艇', '回血上岸', '红单推荐', '足球推荐', '非凡娱乐', '喜爆大奖', '注册就送', '注册送', '杀猪盘',
]
const ESCORT_TERMS = [
  '招嫖', '约炮', '外围', '嫩模', '少妇', '甜妹', '上门', '包夜', '楼凤', '兼职妹', '空降', '修车', '喝茶', '按摩', 'spa', '陪玩', '38d', '胸大', '会叫', '选妃', '资源群',
  '会+所', '在线约', '推荐妹子', '年轻漂亮', '年青漂亮', '青春貌美', '寂寞了男人来', '男人来', '找女搭子', '找男搭子', '处对象', '微醺', '合得来', '不高冷', '好相处', '没架子', '求带走', '撩你', '撩我', '催情药', '听话水', '迷药', '见面', '附近', '七夕', '歪处', '外炪',
]
const GRAY_TERMS = [
  '外挂', 'dma', '透视', '自瞄', '软路由', '雷达', '拉闸', '发票', '代开', '接码', '实名', '成品号', 'tg号', 'u商', '跑分', '洗钱', '四件套', '黑产', '社工库', '查档', '轰炸', '代考', '办证', '银行卡', 'usdt', '搬砖', '承兑',
  '买号', '卖号', '收号', '号出售', '出售成品', '出售账号', '账号出售', '成品卡', '注册卡', '卡商', '国际卡', '企业gv', '企鹅号', '飞机号', '抖音号', 'esim', 'getchatsms', '假币', '假钞', '包过验钞', '套现', '花呗套现', '无抵押贷款', '白户包下', '秒下款', '不看征信', '走私苹果', '免税', '免.税', '水果机', '水果機', '水果..机', '水果折叠', '笑气', '上头电子烟', '摇头丸', '代刷', '代收', '垫付单', '带码收款', '公群交易', '公群担保', '担保做单', '能量批发', '能量收购', '币圈带单', '质押挖矿', '链上收益', '荐股', '保本高息', '稳赚不赔', '零风险', '0风险', '双向软件', '冒充客服', '退款链接', '洗浅', '倒苻', '面付', '面符', '面附', '同城付', '充值卡密', '抖币', '渠道正品', '现货秒发', '现.货.秒.发', '出货可验', '当日下单', '当.日.下.单', '低价出正品', '低價出正品', '转手一台', '轉手一臺', '拿货', 'k.多', 'k多', '五千多',
]
const LEAD_TERMS = [
  '加我', '私聊', '滴滴', '联系', '进群', '频道', '主页', '简介', '竹叶', '蒹介', '代理', '招商', '推广', '投放', '兼职', '日入', '副业', '刷单', '资源', '导航', '停用', '迁移', '特价', '免费领', '福利', '内部', '稳定',
  'qq', '微信', '薇信', '加薇', '加卫星', 'bot发', '加bot', '拉bot', '邀请bot', '机器人发', '发广告', '发完就跑', '发完退群', '进来发', '帮我发', '来发', '加群领', '转发领', '扫码加入', '点击链接', '关注返利', '返利', '佣金', '一单一结', '日结', '日进', '日搞', '日撸', '日新', '每天收入', '每小时', '天天收米', '睡后收', '躺赚', '带你赚钱', '带你入场', '带单赚钱', '赚钱项目', '风口项目', '风口招人', '新项目', '项牧', '搞钱', '净赚', '做单', '做演员', '演员', '打字员', '点赞员', '点赞任务', '手工活', '外包', '招募', '充电宝招人', '内幕群', '开会员找我', '客服', '批量合作', '限时优惠', '限时特惠', '尤惠', '特介', '特芥', '猪叶莱', '仅需', '仅.', '免费搜', '搜想要的', '就进这', '立即注册', '双赢', '不套路', '空闲', '看完别声张', '比我上班强', '真后悔没早到',
]

const VALID_TAGS = new Set(TAXONOMY_META.map(item => item.key))

// C30：日常高频词与口癖脏话误入直封档（≥0.85）的防呆扫描表
const COLLOQUIAL_DIRECT_BAN_TERMS = new Set([
  '附近', '搞钱', '双赢', '免税', '拿货', '仅需', '空姐', '大长腿', '蜜糖', '可飞',
  '萝莉', '洛丽塔', '童颜', '反差婊', '反差女',
  'jb', '鸡巴', '操逼', '草逼', '骚逼', '屁眼', '日批', '日搞',
])

export function inspectDirectBanRisk(pattern, confidence) {
  const conf = Number(confidence) || 0
  if (conf < 0.85) return null
  const raw = String(pattern || '').trim()
  if (!raw) return null
  const lower = raw.toLowerCase()
  if (COLLOQUIAL_DIRECT_BAN_TERMS.has(lower)) {
    return '日常词/口癖脏话进入直封档，极易误伤正常群友'
  }
  const stripped = raw.replace(/[\s\p{Emoji_Presentation}\p{Extended_Pictographic}]/gu, '')
  if ([...stripped].length <= 2) {
    return '≤2 字超短直封词，易产生子串误伤'
  }
  return null
}

export function inferWordlistTag(pattern, category, explicitTag = '') {
  const tag = String(explicitTag || '').trim().toLowerCase()
  if (VALID_TAGS.has(tag)) return tag
  const cat = String(category || '').trim().toLowerCase()
  if (cat === 'porn') return 'escort'
  const p = String(pattern || '').trim().toLowerCase()
  if (GAMBLING_TERMS.some(t => p.includes(t))) return 'gambling'
  if (ESCORT_TERMS.some(t => p.includes(t))) return 'escort'
  if (GRAY_TERMS.some(t => p.includes(t))) return 'gray_market'
  if (LEAD_TERMS.some(t => p.includes(t))) return 'lead'
  return 'other'
}

const ratioOf = (n, d) => (d > 0 ? Math.round((n / d) * 1e4) / 1e4 : 0)

export function summarizeWordlists(wordlists = {}) {
  const kws = Array.isArray(wordlists?.keyword_patterns) ? wordlists.keyword_patterns : []
  const shortSensitive = Array.isArray(wordlists?.short_sensitive) ? wordlists.short_sensitive : []
  const fwdProbe = Array.isArray(wordlists?.fwd_probe_words) ? wordlists.fwd_probe_words : []
  const knownProbe = Array.isArray(wordlists?.known_probe_words) ? wordlists.known_probe_words : []

  const seen = new Map()
  const taxMap = new Map(TAXONOMY_META.map(meta => [meta.key, { ...meta, count: 0, adCount: 0, pornCount: 0 }]))
  const tiers = [
    { key: 'high', label: '≥ 0.90 强拦截', count: 0 },
    { key: 'mid_high', label: '0.80 ~ 0.89 常规拦截', count: 0 },
    { key: 'mid', label: '0.60 ~ 0.79 中置信复核', count: 0 },
    { key: 'low', label: '< 0.60 弱信号 / 待体检', count: 0 },
  ]
  const lowConfidenceCandidates = []
  const unclassifiedCandidates = []
  const highRiskDirectBanCandidates = []
  let highRiskDirectBanTotal = 0

  for (const entry of kws) {
    const pattern = String(entry?.pattern || '').trim()
    const category = String(entry?.category || 'ad').trim()
    const confidence = Number(entry?.confidence) || 0
    if (pattern) seen.set(pattern, (seen.get(pattern) || 0) + 1)

    const tag = inferWordlistTag(pattern, category, entry?.tag)
    const bucket = taxMap.get(tag) || taxMap.get('other')
    bucket.count++
    if (category === 'porn') bucket.pornCount++
    else bucket.adCount++

    const directBanRisk = inspectDirectBanRisk(pattern, confidence)
    if (directBanRisk) {
      highRiskDirectBanTotal++
      if (highRiskDirectBanCandidates.length < 40) {
        highRiskDirectBanCandidates.push({ pattern, category, tag, confidence, reason: directBanRisk })
      }
    }

    if (tag === 'other' && pattern && unclassifiedCandidates.length < 40) {
      unclassifiedCandidates.push({ pattern, category, tag, confidence })
    }

    if (confidence >= 0.9) tiers[0].count++
    else if (confidence >= 0.8) tiers[1].count++
    else if (confidence >= 0.6) tiers[2].count++
    else {
      tiers[3].count++
      if (pattern && lowConfidenceCandidates.length < 30) {
        lowConfidenceCandidates.push({ pattern, category, tag, confidence })
      }
    }
  }

  const allDuplicates = [...seen.entries()]
    .filter(([, count]) => count > 1)
    .map(([pattern, count]) => ({ pattern, count }))
  const duplicates = allDuplicates.slice(0, 30)

  const total = kws.length
  const taxonomy = TAXONOMY_META.map(meta => {
    const item = taxMap.get(meta.key)
    return { ...item, ratio: ratioOf(item.count, total) }
  })
  const confidenceTiers = tiers.map(item => ({ ...item, ratio: ratioOf(item.count, total) }))

  return {
    counts: {
      totalKeywords: total,
      shortSensitive: shortSensitive.length,
      fwdProbe: fwdProbe.length,
      knownProbe: knownProbe.length,
      duplicatesCount: allDuplicates.length,
      lowConfidenceCount: tiers[3].count,
      highRiskDirectBanCount: highRiskDirectBanTotal,
    },
    taxonomy,
    confidenceTiers,
    duplicates,
    lowConfidenceCandidates,
    unclassifiedCandidates,
    highRiskDirectBanCandidates,
  }
}

// 解析 journalctl 近 24h 被放行转发日志，供控制台 P5 抽检卡片展示（脱敏且有界）。
export function parseForwardPassSamples(rawOutput, limit = 25) {
  const lines = String(rawOutput || '').split('\n')
  const out = []
  const re = /(\d{4}\/\d{2}\/\d{2}\s+\d{2}:\d{2}:\d{2})\.\d+\s+\[转发\]\s+(.+?)\s+in\s+(.+?)\s+放行\s*\|\s*(.*)$/
  for (let i = lines.length - 1; i >= 0 && out.length < limit; i--) {
    const line = lines[i]
    if (!line.includes('[转发]') || !line.includes('放行')) continue
    const m = line.match(re)
    if (m) {
      out.push({
        time: m[1].slice(5, 16),
        sender: m[2].trim().slice(0, 80),
        group: m[3].trim().slice(0, 40),
        text: m[4].trim().slice(0, 120),
      })
    }
  }
  return out
}

const strategyTelemetryCache = new Map()
const STRATEGY_CACHE_TTL_MS = 15000

// C31/C33：聚合 events.jsonl 窗口内的策略护栏遥测（R158 关联频道 / R159 老群友护盾 / R160 投票 0 票超时）。
// 使用 try/finally 释放 FD、循环处理短读、支持 15s TTL 缓存，避免高频轮询阻塞事件循环。
export function summarizeStrategyTelemetry(dataDir, cutoffMs = 0) {
  const cacheKey = `${dataDir}:${cutoffMs}`
  const cached = strategyTelemetryCache.get(cacheKey)
  if (cached && Date.now() - cached.at < STRATEGY_CACHE_TTL_MS) return cached.value

  const result = {
    veteranShieldCount: 0,
    personalChatHitCount: 0,
    voteTimeoutTotal: 0,
    voteTimeoutZeroCount: 0,
    voteTimeoutZeroRate: 0,
  }
  const eventsPath = path.join(dataDir, 'events.jsonl')
  if (!fs.existsSync(eventsPath)) return result
  let fd = null
  try {
    const stat = fs.statSync(eventsPath)
    const maxBytes = 4 * 1024 * 1024
    const start = Math.max(0, stat.size - maxBytes)
    const totalToRead = stat.size - start
    if (totalToRead <= 0) return result
    fd = fs.openSync(eventsPath, 'r')
    const buf = Buffer.alloc(totalToRead)
    let offset = 0
    while (offset < totalToRead) {
      const n = fs.readSync(fd, buf, offset, totalToRead - offset, start + offset)
      if (n <= 0) break
      offset += n
    }
    const raw = buf.toString('utf8', 0, offset)
    const firstNl = start > 0 ? raw.indexOf('\n') : -1
    const lines = start > 0 ? (firstNl >= 0 ? raw.slice(firstNl + 1).split('\n') : []) : raw.split('\n')
    for (const line of lines) {
      if (!line || (!line.includes('veteran_shield') && !line.includes('personal_chat_hit') && !line.includes('vote_timeout'))) continue
      try {
        const ev = JSON.parse(line)
        if (cutoffMs > 0) {
          const ts = Date.parse(ev.at || '')
          if (Number.isFinite(ts) && ts < cutoffMs) continue
        }
        if (ev.type === 'veteran_shield') result.veteranShieldCount++
        else if (ev.type === 'personal_chat_hit') result.personalChatHitCount++
        else if (ev.type === 'vote_timeout') {
          result.voteTimeoutTotal++
          if (String(ev.outcome || '') === 'tier_0' || String(ev.detail || '').startsWith('tier=0')) {
            result.voteTimeoutZeroCount++
          }
        }
      } catch {}
    }
  } catch {} finally {
    if (fd !== null) {
      try { fs.closeSync(fd) } catch {}
    }
  }
  result.voteTimeoutZeroRate = ratioOf(result.voteTimeoutZeroCount, result.voteTimeoutTotal)
  if (strategyTelemetryCache.size > 32) strategyTelemetryCache.clear()
  strategyTelemetryCache.set(cacheKey, { at: Date.now(), value: result })
  return result
}

// C32：数据目录体积与大文件存储健康巡检（events.jsonl / automatic_bans.json / captcha_state.json 等）。
export function summarizeStorageHealth(dataDir) {
  const watched = [
    { file: 'events.jsonl', label: '运行事件日志', warnMb: 48 },
    { file: 'automatic_bans.json', label: '自动封禁账本', warnMb: 48 },
    { file: 'captcha_state.json', label: '入群验证状态', warnMb: 8 },
    { file: 'probe_state.json', label: '试探观察账本', warnMb: 8 },
    { file: 'risk_memory.json', label: '跨群风险记忆', warnMb: 4 },
    { file: 'wordlists.json', label: '拦截词表', warnMb: 2 },
  ]
  const files = []
  let totalBytes = 0
  let warnCount = 0
  for (const item of watched) {
    let bytes = 0
    try {
      bytes = fs.statSync(path.join(dataDir, item.file)).size || 0
    } catch {}
    const mb = Math.round((bytes / (1024 * 1024)) * 100) / 100
    const status = mb >= item.warnMb ? 'warn' : 'ok'
    if (status === 'warn') warnCount++
    totalBytes += bytes
    files.push({ file: item.file, label: item.label, bytes, mb, warnMb: item.warnMb, status })
  }
  const totalMb = Math.round((totalBytes / (1024 * 1024)) * 100) / 100
  return {
    totalBytes,
    totalMb,
    warnCount,
    status: warnCount > 0 || totalMb >= 100 ? 'warn' : 'ok',
    files,
  }
}

export function buildRuleHealth({ dataDir, range = '30d', now = Date.now() } = {}) {
  const dir = dataDirOf(dataDir)
  const key = RANGE_KEYS.includes(range) ? range : '30d'
  let wordlists = {}
  const dataWarnings = []
  try {
    wordlists = JSON.parse(fs.readFileSync(path.join(dir, 'wordlists.json'), 'utf8')) || {}
  } catch (error) {
    // 缺文件是正常的（使用内置词表）；权限/IO/JSON 损坏必须显式暴露，而不是静默呈现“空规则”。
    if (error?.code !== 'ENOENT') {
      dataWarnings.push({ file: 'wordlists.json', code: String(error?.code || error?.name || 'ERROR'), message: String(error?.message || error).slice(0, 160) })
    }
  }
  let wordHits = {}
  try {
    const parsedHits = JSON.parse(fs.readFileSync(path.join(dir, 'word_hits.json'), 'utf8'))
    if (parsedHits && typeof parsedHits.patterns === 'object' && parsedHits.patterns) wordHits = parsedHits.patterns
  } catch (error) {
    dataWarnings.push({ file: 'word_hits.json', code: String(error?.code || error?.name || 'ERROR') })
  }
  const wl = summarizeWordlists(wordlists)
  const topHitPatterns = Object.entries(wordHits)
    .map(([pattern, entry]) => ({ pattern, hits: Number(entry?.hits) || 0, lastHitAt: String(entry?.last_hit_at || '') }))
    .filter(item => item.hits > 0)
    .sort((a, b) => b.hits - a.hits || a.pattern.localeCompare(b.pattern))
    .slice(0, 20)
  const kws = Array.isArray(wordlists?.keyword_patterns) ? wordlists.keyword_patterns : []
  const zeroHitCandidates = Object.keys(wordHits).length > 0
    ? kws.filter(e => e?.pattern && !wordHits[e.pattern]).slice(0, 30).map(e => ({
        pattern: String(e.pattern),
        category: String(e.category || 'ad'),
        tag: inferWordlistTag(e.pattern, e.category, e.tag),
        confidence: Number(e.confidence) || 0,
      }))
    : []
  const appeals = buildOverview({ dataDir: dir, range: key, now })
  const cutoffMs = appeals?.range?.since ? Date.parse(appeals.range.since) : 0
  const strategyTelemetry = summarizeStrategyTelemetry(dir, Number.isFinite(cutoffMs) ? cutoffMs : 0)
  const storageHealth = summarizeStorageHealth(dir)
  const ruleStats = (Array.isArray(appeals?.banReasons) ? appeals.banReasons : []).map(item => {
    const status = item.highFalsePositive
      ? 'danger'
      : item.grantedCount > 0 && item.unbanRate >= 0.02
        ? 'warn'
        : 'ok'
    return {
      rule: item.rule,
      label: item.label || item.rule,
      hits: Number(item.count) || 0,
      ratio: Number(item.ratio) || 0,
      grantedCount: Number(item.grantedCount) || 0,
      unbanRate: Number(item.unbanRate) || 0,
      highFalsePositive: Boolean(item.highFalsePositive),
      status,
    }
  })

  return {
    schemaVersion: 1,
    generatedAt: new Date(now).toISOString(),
    range: appeals.range,
    dataWarnings,
    summary: {
      ...wl.counts,
      highFpRulesCount: ruleStats.filter(r => r.highFalsePositive).length,
      totalDecisions: ruleStats.reduce((sum, r) => sum + r.hits, 0),
      totalGrantedAppeals: Number(appeals?.funnel?.granted || 0),
    },
    taxonomy: wl.taxonomy,
    confidenceTiers: wl.confidenceTiers,
    duplicates: wl.duplicates,
    lowConfidenceCandidates: wl.lowConfidenceCandidates,
    unclassifiedCandidates: wl.unclassifiedCandidates,
    highRiskDirectBanCandidates: wl.highRiskDirectBanCandidates,
    strategyTelemetry,
    storageHealth,
    topHitPatterns,
    zeroHitCandidates,
    ruleStats,
  }
}
