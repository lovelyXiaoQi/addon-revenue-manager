package qqchan

import "arris/internal/qqbot"

// 指令面板的内容：群里 ＠机器人 时弹出的那一排可点的指令（同步见 panel.go）。
//
// 一项一行：Name 点了填进输入框，也是面板上显示的文字；Desc 是说明。官方上限 name 14 个字符（约 7 个汉字）、desc 30 个（约 15 个
// 汉字），这里按最保守的算——非 ASCII 一律算 2；每个面板最多 20 项。Name 不带开头的 /：字典本来就认开头的 /（含全角）和首尾空白，
// 点了之后输入框里会不会带上 /、＠机器人，文档没写，不依赖。只放字典认得的说法：能直接发的写完整（如"流水 昨天"），必须带参数的
// 只写指令词（单独发出去是"缺参数"，回复里写着该怎么发），说明里写接什么。面板全群可见：不写可能不存在的组件名。
//
// 加、改、删一项都把 panelVersion 加 1：长连接上线时运行时发现库里同步成功的不是这一版，就重新同步。panel_items_test.go 逐项核对
// 字典认得、字数、项数、重名。

// panelVersion 是面板内容的版本。
const panelVersion = 3

// panelRemark 是我们建的面板的备注（腾讯：开发者自用，用户看不到）。同步时按它认出自己的面板；备注不是它的面板一概不碰。
const panelRemark = "arris-panel"

// PanelItem 是面板上的一项。
type PanelItem struct {
	Name string // 显示的文字，点了填进输入框
	Desc string // 说明
}

// panelItems 是这一版的面板项，顺序即面板上的顺序。说明照文案的规矩：短、不加客套、术语同页面。只读。
var panelItems = []PanelItem{
	{"今日流水", "今日合计和各账号流水"},
	{"本期流水", "本期至今合计和各账号流水"},
	{"流水 昨天", "可换成 上周、11月、最近7天"},
	{"账号流水", "接网易账号名，可再接时间"},
	{"组件流水", "接组件名，可再接时间"},
	{"排行 本期", "本期流水前五，可接 按单数"},
	{"作品状态", "各状态的作品数，可接组件名"},
	{"待处理事项", "平台上待处理的事"},
	{"拉取状态", "流水拉取的进度和失败"},
	{"帮助", "能用的指令和写法"},
	{"绑定", "接平台生成的 8 位绑定码"},
}

// PanelItems 返回这一版的面板项（副本）。
func PanelItems() []PanelItem { return append([]PanelItem(nil), panelItems...) }

// panelContent 是发给腾讯的面板：全是指令、不限管理员，备注是 panelRemark。
func panelContent() qqbot.Panel {
	p := qqbot.Panel{Remark: panelRemark}
	for _, it := range panelItems {
		p.Items = append(p.Items, qqbot.PanelItem{Type: qqbot.PanelItemCommand, Name: it.Name, Desc: it.Desc})
	}
	return p
}
