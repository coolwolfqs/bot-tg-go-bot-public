package common

import "strings"

// ── 城市群跳转链接表 ─────────────────────────────────────
//
// 欢迎词模板支持 {groups} 占位符，渲染为各城市群的 t.me 跳转链接。
// username 是群组的公开 @username（用户维护的清单）。

type CityGroup struct {
	City     string
	Username string
	Icon     string
}

// CityGroups 城市群 @用户名清单（欢迎词跳转用），图标按地区特色
// 北京有两个群：正常群组(@example_beijing) + 话题群(@example_beijing_topic)，分别列出
var CityGroups = []CityGroup{
	{"搜索索引", "example_search_index", "🔍"},
	{"中国", "example_china", "🇨🇳"},
	{"北京", "example_beijing", "🏛️"},
	{"北京话题", "example_beijing_topic", "🗨️"},
	{"上海", "example_shanghai", "🏙️"},
	{"广州", "example_guangzhou", "🌺"},
	{"深圳", "example_shenzhen", "🚀"},
	{"武汉", "example_wuhan", "🌉"},
	{"杭州", "example_hangzhou", "🍵"},
	{"重庆", "example_chongqing", "🌶️"},
	{"郑州", "example_zhengzhou", "🚂"},
	{"天津", "example_tianjin", "🎡"},
	{"成都", "example_chengdu", "🐼"},
}

// RenderCityGroupLinks 生成表格形式城市群链接
// 等宽代码块 + 按显示宽度对齐（中文/全角算 2 宽度），链接可点击跳转
func RenderCityGroupLinks() string {
	if len(CityGroups) == 0 {
		return ""
	}

	// 计算城市列最大显示宽度
	maxW := 0
	for _, g := range CityGroups {
		w := displayWidth(g.City)
		if w > maxW {
			maxW = w
		}
	}

	var sb strings.Builder
	sb.WriteString("📍 其他城市群（点击加入）：\n```\n")
	for i, g := range CityGroups {
		pad := maxW - displayWidth(g.City)
		sb.WriteString(g.City + strings.Repeat(" ", pad+1) + "t.me/" + g.Username)
		if i < len(CityGroups)-1 {
			sb.WriteString("\n")
		}
	}
	sb.WriteString("\n```")
	return sb.String()
}

// displayWidth 计算字符串显示宽度（CJK/全角算 2，其余算 1）
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if r >= 0x1100 && (r <= 0x115F || r >= 0x2E80 && r <= 0xA4CF ||
			r >= 0xAC00 && r <= 0xD7A3 || r >= 0xF900 && r <= 0xFAFF ||
			r >= 0xFE30 && r <= 0xFE4F || r >= 0xFF00 && r <= 0xFF60 ||
			r >= 0xFFE0 && r <= 0xFFE6) {
			w += 2
		} else {
			w++
		}
	}
	return w
}
