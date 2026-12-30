// Package manage is the plugin-management surface for nanobot-v2.
//
// 命令：管理菜单 / 插件菜单 / 插件列表 / 插件状态 / 我的ID / 服务列表 /
// 用法 / 启用 / 禁用 / 还原 / 事件诊断 / 素材用量 / 框架自检。
//
// 启用/禁用/还原、响应/沉默在上游由 zbputils/control 提供；本包补齐上游缺失的
// 启停命令（此前只在帮助文本里出现，实际没有处理器），并把"服务列表"接管为
// 三级降级：rendercard 卡片 → 内置渲染卡片 → 文本清单。上游实现只画 PNG 卡片，
// 素材/字体缺失时会 panic 或画空白，在官方 API 上还会强制上传图片。
// 用 FirstPriority + SetBlock 拦住上游同名处理器。
//
// 管理面与数据面分离：本包用裸 zero 引擎注册（不进 /插件列表），
// 避免"把自己禁用后无法恢复"。
package manage

import (
	"bytes"
	"fmt"
	"image/png"
	"sort"
	"strings"

	"github.com/sirupsen/logrus"

	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/render"
	"github.com/FloatTech/NanoBot/v2/internal/testmenu"
)

var engine = zero.New()

// slash 要求指令带 "/" 前缀。
//
// 基座在事件层把 "/" 剥掉（为了兼容上游 OnPrefix/OnRegex 插件），所以这里用
// 原始消息判断用户到底敲没敲斜杠。
func slash(ctx *zero.Ctx) bool {
	// 优先看事件层打的标记：它来自 content 里真实存在的 "/"，
	// 与 raw_message 的排版无关（raw_message 现在按 at 的真实位置排，
	// 以 at 开头的消息不再以 "/" 开头）。
	for _, seg := range ctx.Event.Message {
		if seg.Type == "text" {
			if seg.Data["slash"] == "1" {
				return true
			}
			break
		}
	}
	// 兜底：没有标记时看原始文本（兼容旧事件/测试构造的消息）
	return strings.HasPrefix(strings.TrimSpace(ctx.Event.RawMessage), "/")
}

// addressed 判断这条消息是不是"冲着机器人来的"。
//
// 群聊里开「接收全量消息」后，管理员不 @ 机器人也能看到并触发指令；此时还要求
// @ 就等于把管理功能锁死了（现象：其他插件正常、manage 完全没反应且无报错）。
// 所以：@ 了算、私聊算、本群确认开了全量消息也算。
func addressed(ctx *zero.Ctx) bool {
	if ctx.Event.IsToMe || ctx.Event.GroupID == 0 {
		return true
	}
	if bot, ok := nb.BotOf(ctx.Event.SelfID); ok {
		if all, known := bot.RecvAllState(ctx.Event.GroupID); known && all {
			return true
		}
	}
	return false
}

func cmd(perm ...zero.Rule) []zero.Rule {
	rules := make([]zero.Rule, 0, len(perm)+1)
	rules = append(rules, slash)
	rules = append(rules, perm...)
	return rules
}

// manageCommands 用于"忘了加 /"的提示。
var manageCommands = []string{
	"管理菜单", "manage", "插件菜单", "功能菜单", "plugin_menu",
	"插件列表", "plugin_list", "插件状态", "plugin_state",
	"我的ID", "myid", "服务列表", "service_list",
	"响应", "response", "沉默", "silence", "全局响应", "allresponse", "全局沉默", "allsilence",
	"用法", "usage",
}

// adminOnlyCommands 是 manage 里仅管理员可用的命令，用于缺少 / 的提示时
// 不让普通群员也能触发响应。
var adminOnlyCommands = map[string]bool{
	"管理菜单": true, "manage": true,
	"插件状态": true, "plugin_state": true,
	"响应": true, "response": true, "沉默": true, "silence": true,
	"全局响应": true, "allresponse": true, "全局沉默": true, "allsilence": true,
}

func init() {
	// /管理菜单 仅群管理员/群主/超管可用。
	engine.On("message", commandExact("管理菜单", "manage"), messageAdmin, addressed, slash).
		SetBlock(true).SecondPriority().Handle(help)
	// /插件菜单、/功能菜单 仍面向所有群员开放：只返回只读按钮（插件列表 /
	// 服务列表 / 我的ID），不会暴露任何管理按钮。
	engine.On("message", commandExact("插件菜单", "功能菜单", "plugin_menu"), addressed, slash).
		SetBlock(true).SecondPriority().Handle(helpPublic)

	// 只读信息：普通群员也能查（服务列表本来就是公开的）
	engine.On("message", commandExact("插件列表", "plugin_list"), addressed, slash).
		SetBlock(true).SecondPriority().Handle(list)

	engine.On("message", commandExact("插件状态", "plugin_state"), zero.UserOrGrpAdmin, addressed, slash).
		SetBlock(true).SecondPriority().Handle(state)

	engine.On("message", commandExact("我的ID", "myid"), addressed, slash).
		SetBlock(true).SecondPriority().Handle(myID)

	// FirstPriority so this runs before zbputils' image-rendering handler and
	// SetBlock stops it from running afterwards.
	engine.On("message", commandExact("服务列表", "service_list"), addressed, slash).
		SetBlock(true).FirstPriority().Handle(serviceList)

	// /用法 <服务>：上游 zbputils 的实现要求 @ 机器人（zero.OnlyToMe），
	// 开了「接收全量消息」之后管理员不 @ 就完全没反应。这里用 addressed
	// 接管，并在同一条消息里给出简介 + 帮助文本。
	engine.On("message", commandExact("用法", "usage"), addressed, slash).
		SetBlock(true).FirstPriority().Handle(usage)

	registerSwitch()
	registerEnable()
	registerEventDiag()
	registerMenuInteraction()
	// 基座自带的诊断指令，登记进「测试模式」菜单（入口统一，权限不变）。
	testmenu.Register("/事件诊断", "最近收到的网关事件类型（判断有没有推送）", true)
	testmenu.Register("/素材用量", "markdown 素材库配额与淘汰情况", true)
	testmenu.Register("/框架自检", "事件收发、发送失败、响应开关状态", true)
	// /管理菜单 的按钮回调

	// 忘了加 "/"：给一次提示（不处理指令本身）。
	engine.On("message", addressed, func(ctx *zero.Ctx) bool {
		// 注意：MessageString() 已经被基座剥掉 "/"，判断有没有敲斜杠要看事件里的标记。
		if slash(ctx) {
			return false
		}
		msg := strings.TrimSpace(ctx.MessageString())
		if msg == "" {
			return false
		}
		for _, c := range manageCommands {
			if msg == c {
				if adminOnlyCommands[c] && !messageAdmin(ctx) {
					return false
				}
				return true
			}
		}
		return false
	}).SetBlock(true).FirstPriority().Handle(func(ctx *zero.Ctx) {
		ctx.SendChain(message.Reply(ctx.Event.MessageID),
			message.Text("请在指令前加 / ，例如 /"+strings.TrimSpace(ctx.MessageString())))
	})
}

// scope returns the control key for the current conversation: the group id, or
// the negated user id in private chats (same convention as zbputils).
func scope(ctx *zero.Ctx) int64 {
	if ctx.Event.GroupID != 0 {
		return ctx.Event.GroupID
	}
	return -ctx.Event.UserID
}

// collect gathers services in priority order.
func collect() []*ctrl.Control[*zero.Ctx] {
	var items []*ctrl.Control[*zero.Ctx]
	control.ForEachByPrio(func(_ int, c *ctrl.Control[*zero.Ctx]) bool {
		items = append(items, c)
		return true
	})
	return items
}

// orderedServices 返回按插件英文名 A–Z 排序的服务副本（大小写不敏感；同名忽略
// 大小写时用原名兜底，保证顺序稳定）。collect() 本身保留 control 的优先级顺序，
// 只有服务列表（图片/文本/按钮回调）需要按名称展示，不改变 /插件列表 的既有顺序。
func orderedServices(items []*ctrl.Control[*zero.Ctx]) []*ctrl.Control[*zero.Ctx] {
	out := append([]*ctrl.Control[*zero.Ctx](nil), items...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Service), strings.ToLower(out[j].Service)
		if a == b {
			return out[i].Service < out[j].Service
		}
		return a < b
	})
	return out
}

// helpPublic 是 /功能菜单、/插件菜单：所有群员可用，只给只读按钮。
func helpPublic(ctx *zero.Ctx) {
	if ctx.Event.GroupID == 0 {
		ctx.SendChain(message.Text(strings.Join([]string{
			"插件一览",
			"",
			"  /插件列表    本群插件与启停状态",
			"  /服务列表    全部已注册服务",
			"  /我的ID      查看自己的 openid",
			"",
			"（启用/禁用、响应开关等操作仅管理员可用）",
		}, "\n")))
		return
	}
	ctx.SendChain(nb.MarkdownText(menuMarkdownPublic()), nb.KeyboardSegment(menuKeyboard(false, ctx.Event.UserID, callerOpenID(ctx))))
}

func help(ctx *zero.Ctx) {
	// 群里用 markdown + 内联键盘：按钮点一下就能看各项状态。
	// 私聊没有键盘（平台限制），退回纯文本。
	if ctx.Event.GroupID != 0 {
		ctx.SendChain(nb.MarkdownText(menuMarkdown()), nb.KeyboardSegment(menuKeyboard(true, ctx.Event.UserID, callerOpenID(ctx))))
		return
	}
	ctx.SendChain(message.Text(strings.Join([]string{
		"插件管理",
		"",
		"  /插件列表            本群插件与启停状态",
		"  /服务列表            全部已注册服务",
		"  /插件状态 插件名      单个插件详情",
		"  /我的ID             查看自己的 openid",
		"  /用法 服务名          查看该服务的用法",
		"",
		"  /启用 插件名          本群启用",
		"  /禁用 插件名          本群禁用",
		"  /还原 插件名          恢复本群默认",
		"  /用法 插件名          查看帮助文本",
		"",
		"  /响应               本群开始响应（群管）",
		"  /沉默               本群停止响应（群管）",
		"  /全局响应           所有群和私聊开始响应（超管）",
		"  /全局沉默           所有群和私聊停止响应（超管）",
		"",
		"注：指令需带 / 前缀并 @机器人；启用/禁用只影响 control 插件，",
		"只作用于通过 control.AutoRegister 注册的插件。",
	}, "\n")))
}

func list(ctx *zero.Ctx) {
	ctx.SendChain(nb.MarkdownSegment(pluginListMarkdown(scope(ctx))))
}

// pluginListMarkdown 生成"插件列表" Markdown（文字指令与按钮回调共用）：
// 清单放在 text 代码块内，便于手机端对齐查看。
func pluginListMarkdown(grp int64) string {
	items := collect()
	if len(items) == 0 {
		return "还没有注册任何插件"
	}
	maxw := 0
	for _, c := range items {
		if n := len(c.Service); n > maxw {
			maxw = n
		}
	}
	var b strings.Builder
	b.WriteString("## 插件列表\n\n```text\n")
	fmt.Fprintf(&b, "插件 %d 个：\n\n", len(items))
	for _, c := range items {
		mark := "✅"
		if !c.IsEnabledIn(grp) {
			mark = "⛔"
		}
		fmt.Fprintf(&b, "%s %-*s — %s\n", mark, maxw, c.Service, orDash(c.Options.Brief))
	}
	b.WriteString("\n✅ 已启用  ⛔ 本群已禁用\n```")
	return b.String()
}

func state(ctx *zero.Ctx) {
	arg := strings.TrimSpace(ctx.State["args"].(string))
	if arg == "" {
		ctx.SendChain(message.Text("用法: /插件状态 插件名"))
		return
	}
	c, ok := control.Lookup(arg)
	if !ok {
		ctx.SendChain(message.Text("没有找到插件: " + arg))
		return
	}
	grp := scope(ctx)
	var b strings.Builder
	fmt.Fprintf(&b, "插件: %s\n", c.Service)
	fmt.Fprintf(&b, "简介: %s\n", orDash(c.Options.Brief))
	fmt.Fprintf(&b, "帮助:\n%s\n", orDash(c.Options.Help))
	fmt.Fprintf(&b, "本群启用: %v\n", c.IsEnabledIn(grp))
	fmt.Fprintf(&b, "默认启用: %v\n", !c.Options.DisableOnDefault)
	fmt.Fprintf(&b, "发言者被禁: %v\n", c.IsBannedIn(ctx.Event.UserID, grp))
	ctx.SendChain(message.Text(b.String()))
}

// serviceList renders the service list as an image, falling back to text.
//
// Upstream zbputils renders a fixed card and panics when its downloaded assets
// are missing. This implementation uses a locally resolved font and degrades to
// a text list instead of failing.
// serviceText 是服务列表的文本版（按钮回调用；文字指令仍优先出图）。
func serviceText(grp int64) string {
	items := orderedServices(collect())
	if len(items) == 0 {
		return "还没有注册任何服务"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "服务 %d 个：\n", len(items))
	for i, c := range items {
		mark := "✅"
		if !c.IsEnabledIn(grp) {
			mark = "⛔"
		}
		fmt.Fprintf(&b, "%2d. %s %s — %s\n", i+1, mark, c.Service, orDash(c.Options.Brief))
	}
	return b.String()
}

func serviceList(ctx *zero.Ctx) {
	items := orderedServices(collect())
	if len(items) == 0 {
		ctx.SendChain(message.Text("还没有注册任何服务"))
		return
	}
	grp := scope(ctx)

	// 1) same renderer as ZeroBot-Plugin, so the card is identical.
	if img, err := serviceCard(items, grp); err == nil {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err == nil {
			ctx.SendChain(message.ImageBytes(buf.Bytes()))
			return
		}
	} else {
		logrus.Debugln("[manage] rendercard 不可用，尝试内置渲染:", err)
	}

	rows := make([]string, 0, len(items))
	for i, c := range items {
		rows = append(rows, fmt.Sprintf("%2d. %s — %s", i+1, c.Service, orDash(c.Options.Brief)))
	}

	// 2) built-in renderer (system font).
	if pngBytes, err := render.Card("服务列表", rows, render.Options{}, "data/Font"); err == nil {
		ctx.SendChain(message.ImageBytes(pngBytes))
		return
	} else {
		logrus.Debugln("[manage] 内置渲染失败，回退文本:", err)
	}

	ctx.SendChain(message.Text(renderTextList(rows, len(items))))
}

// usage 回复某个服务的简介与帮助文本。
func usage(ctx *zero.Ctx) {
	arg := ""
	if v, ok := ctx.State["args"].(string); ok {
		arg = strings.TrimSpace(v)
	}
	if arg == "" {
		reply(ctx, "用法：/用法 <服务名或简介>，例如 /用法 签到")
		return
	}
	c, ok := control.Lookup(arg)
	if !ok {
		reply(ctx, "没有找到指定服务: "+arg)
		return
	}
	if strings.TrimSpace(c.Options.Help) == "" {
		reply(ctx, c.Service+"（"+orDash(c.Options.Brief)+"）暂无帮助文本")
		return
	}
	gid := ctx.Event.GroupID
	if gid == 0 {
		gid = -ctx.Event.UserID
	}
	// 与 ZeroBot-Plugin 一致：返回渲染好的标题卡
	if img, err := usageCard(c, gid); err == nil {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err == nil {
			ctx.SendChain(message.Reply(ctx.Event.MessageID), message.ImageBytes(buf.Bytes()))
			return
		}
	} else {
		logrus.Debugln("[manage] 用法卡片渲染失败，回退文本:", err)
	}
	// 渲染不可用时退回 markdown 文本，别让指令变成"没反应"
	md := "## " + c.Service
	if c.Options.Brief != "" {
		md += "\n\n> " + c.Options.Brief
	}
	md += "\n\n" + strings.TrimSpace(c.Options.Help)
	ctx.SendChain(message.Reply(ctx.Event.MessageID), nb.MarkdownText(md))
}

// myID lets a user discover the openid to put into super_openids. The official
// platform never exposes a QQ number, so this is the only way to learn it.
func myID(ctx *zero.Ctx) {
	ctx.SendChain(message.Text(myIDText(ctx.Event.UserID)))
}

// myIDText 生成"我的ID"文本（文字指令与按钮共用）。
func myIDText(iid int64) string {
	oid, ok := nb.OpenIDOf(iid)
	if !ok {
		return fmt.Sprintf("数字 ID: %d\n（openid 尚未记录，稍后再试）", iid)
	}
	return fmt.Sprintf("openid: %s\n数字 ID: %d", oid, iid)
}

// renderTextList is the last-resort text form, used when no renderer works.
func renderTextList(rows []string, total int) string {
	const limit = 1800 // keep one message well under the platform length cap
	var b strings.Builder
	fmt.Fprintf(&b, "服务列表（%d）：\n", total)
	for _, line := range rows {
		if b.Len()+len(line)+1 > limit {
			b.WriteString("…（列表过长，用「插件状态 插件名」查看其余）")
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
