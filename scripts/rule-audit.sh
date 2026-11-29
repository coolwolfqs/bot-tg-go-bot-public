#!/usr/bin/env bash
# 定期数据与规则盘点脚本（支持 61 正式服 / 63 预发服）。
# 用法: bash scripts/rule-audit.sh [61|63]   默认 61
set -euo pipefail

HOST="${1:-61}"
if [ "$HOST" = "63" ]; then
  DATA_DIR="/var/lib/tg-bot-staging"
  SERVICE="tg-bot-staging"
  DASHBOARD="/opt/tg-bot-laya-dashboard-current"
else
  DATA_DIR="/opt/tg-unban-bot"
  SERVICE="tg-bot-go"
  DASHBOARD="/opt/tg-bot-admin"
fi

echo "== 规则与数据定期盘点 (host=${HOST}, service=${SERVICE}, data=${DATA_DIR}) =="
ssh "$HOST" "DATA_DIR='$DATA_DIR' SERVICE='$SERVICE' DASHBOARD='$DASHBOARD' python3 - << 'PY'
import json, os, collections, subprocess

data_dir = os.environ['DATA_DIR']
service = os.environ['SERVICE']

print('\n[1] 词表结构与冗余体检')
wl_path = os.path.join(data_dir, 'wordlists.json')
if os.path.exists(wl_path):
    wl = json.load(open(wl_path))
    kws = wl.get('keyword_patterns', [])
    cats = collections.Counter(x.get('category', 'unknown') for x in kws)
    tiers = collections.Counter(round(float(x.get('confidence', 0)), 2) for x in kws)
    seen = collections.Counter(x.get('pattern', '') for x in kws)
    dups = [k for k, v in seen.items() if v > 1]
    def infer_tag(x):
        t = str(x.get('tag') or '').strip().lower()
        if t in ('escort', 'gambling', 'gray_market', 'lead', 'other'): return t
        if str(x.get('category', '')).lower() == 'porn': return 'escort'
        p = str(x.get('pattern', '')).lower()
        if any(w in p for w in ('赌博','博彩','菠菜','盘口','开元','棋牌','百家乐','德州','彩票','时时彩','六合彩','捕鱼','首存','彩金','流水','pg电子','体育投注','竞猜','滚球','威尼斯人','新葡京','北京赛车','幸运飞艇','回血上岸','红单推荐','足球推荐','非凡娱乐','喜爆大奖','注册就送','注册送','杀猪盘')): return 'gambling'
        if any(w in p for w in ('招嫖','约炮','外围','嫩模','少妇','甜妹','上门','包夜','楼凤','兼职妹','空降','修车','喝茶','按摩','spa','陪玩','38d','胸大','会叫','选妃','会+所','在线约','推荐妹子','年轻漂亮','年青漂亮','青春貌美','男人来','找女搭子','找男搭子','处对象','微醺','合得来','不高冷','好相处','没架子','求带走','撩你','撩我','催情药','听话水','迷药','见面','附近','七夕','歪处','外炪')): return 'escort'
        if any(w in p for w in ('外挂','dma','透视','自瞄','软路由','雷达','拉闸','发票','代开','接码','实名','成品号','tg号','u商','跑分','洗钱','四件套','黑产','社工库','查档','轰炸','代考','办证','usdt','承兑','买号','卖号','收号','号出售','出售成品','出售账号','账号出售','成品卡','注册卡','卡商','国际卡','企业gv','企鹅号','飞机号','抖音号','esim','getchatsms','假币','假钞','包过验钞','套现','无抵押贷款','白户包下','秒下款','不看征信','走私苹果','免税','免.税','水果机','水果機','水果..机','水果折叠','笑气','上头电子烟','摇头丸','代刷','代收','垫付单','带码收款','公群交易','公群担保','担保做单','能量批发','能量收购','币圈带单','质押挖矿','链上收益','荐股','保本高息','稳赚不赔','零风险','0风险','双向软件','冒充客服','退款链接','洗浅','倒苻','面付','面符','面附','同城付','充值卡密','抖币','渠道正品','现货秒发','现.货.秒.发','出货可验','当日下单','当.日.下.单','低价出正品','低價出正品','转手一台','轉手一臺','拿货','k.多','k多','五千多')): return 'gray_market'
        if any(w in p for w in ('加我','私聊','滴滴','联系','进群','频道','主页','简介','竹叶','蒹介','代理','招商','推广','投放','兼职','日入','副业','刷单','资源','导航','停用','迁移','特价','免费领','福利','内部','稳定','qq','微信','薇信','加薇','加卫星','bot发','加bot','拉bot','邀请bot','机器人发','发广告','发完就跑','发完退群','进来发','帮我发','来发','加群领','转发领','扫码加入','点击链接','关注返利','返利','佣金','一单一结','日结','日进','日搞','日撸','日新','每天收入','每小时','天天收米','睡后收','躺赚','带你赚钱','带你入场','带单赚钱','赚钱项目','风口项目','风口招人','新项目','项牧','搞钱','净赚','做单','做演员','演员','打字员','点赞员','点赞任务','手工活','外包','招募','充电宝招人','内幕群','开会员找我','客服','批量合作','限时优惠','限时特惠','尤惠','特介','特芥','猪叶莱','仅需','仅.','免费搜','搜想要的','就进这','立即注册','双赢','不套路','空闲','看完别声张','比我上班强','真后悔没早到')): return 'lead'
        return 'other'
    tags = collections.Counter(infer_tag(x) for x in kws)
    print(f'  keyword_patterns={len(kws)} | short_sensitive={len(wl.get(\"short_sensitive\", []))} | fwd_probe={len(wl.get(\"fwd_probe_words\", []))} | known_probe={len(wl.get(\"known_probe_words\", []))}')
    print('  主分类分布:', dict(cats.most_common()))
    print('  业务分层分布:', dict(tags.most_common()))
    print('  置信度分布:', dict(sorted(tiers.items())))
    print(f'  重复词条: {len(dups)}', dups[:10])
else:
    print('  未找到 wordlists.json')

print('\n[2] 近 7 天处置与关联解封')
module = os.path.join(os.environ['DASHBOARD'], 'server', 'appeals-store.js')
query = r\"\"\"
import { pathToFileURL } from 'node:url'
const { buildOverview } = await import(pathToFileURL(process.argv[1]).href)
const result = buildOverview({ dataDir: process.argv[2], range: '7d' })
console.log(JSON.stringify({ range: result.range, rules: result.banReasons, funnel: result.funnel }))
\"\"\"
summary = json.loads(subprocess.check_output(
    ['node', '--input-type=module', '-e', query, module, data_dir], text=True))
window = summary['range']
if window['coverageLimited'] or window['truncated'] or not window['dataFrom']:
    print('  日志覆盖不足，以下仅代表当前留存记录')
print('  留存区间:', window['dataFrom'], '至', window['dataTo'])
for row in summary['rules']:
    flag = ' · 解封偏高，需复核' if row['highFalsePositive'] else ''
    values = (row['label'] or row['rule'], row['count'], row['grantedCount'], row['unbanRate'], flag)
    print('  %s 处置 %d，关联解封 %d（%.1f%%）%s' % (values[0], values[1], values[2], values[3] * 100, values[4]))
matched = sum(row['grantedCount'] for row in summary['rules'])
print('  解封事件数:', summary['funnel']['granted'], '纳入规则统计的唯一处置数:', matched)
print('  申诉流程计数:', summary['funnel'])

print('\n[3] 近 24h 被放行转发抽检（排查新型纯表情/空媒体绕过）')
cmd = ['journalctl', '-u', service, '--since', '24 hours ago', '--no-pager']
out = subprocess.run(cmd, capture_output=True, text=True).stdout
fwd_pass = [l for l in out.splitlines() if '[转发]' in l and '放行' in l]
print(f'  24h 转发放行总数: {len(fwd_pass)}')
for l in fwd_pass[-12:]:
    print(' ', l.split('tg-bot')[-1][:120])
PY"