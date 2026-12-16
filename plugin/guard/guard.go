// Package guard 是"需要枚举全群成员"类插件的前置能力检查。
//
// 官方 API 下，插件要枚举群成员只有两条路：
//
//  1. get_group_member_list —— 需要白名单（11253 / 40012010）
//  2. 接收全量消息（群主在机器人资料页勾选「接收所有消息」）——
//     基座把发言者记进成员池，插件用它兜底
//
// 两条都不满足时，此类指令无法工作。本包在它们之前拦截并提示群主开启对应能力；
// 只要有一条路可用，就直接放行给目标插件。
//
// 使用方式（插件侧声明，不用改本包）：
//
//	func init() {
//		guard.RequireFullMemberList(`^娶群友\s*$`)
//	}
package guard

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
)

// engine 是独立引擎：这是基础设施而不是普通插件，不需要进 /插件列表，
// 也必须在所有 control-managed 插件之前跑。
var engine = zero.New()

var (
	regMu        sync.Mutex
	patterns     []string
	matcher      atomic.Pointer[regexp.Regexp]
	recvMu       sync.Mutex
	recvPatterns []string
	recvMatcher  atomic.Pointer[regexp.Regexp]
)

// RequireFullMemberList 声明"这个命令需要枚举全群成员"。
//
// 参数是正则，匹配整条消息（调用方自己加 ^ $）。可以多次调用，也可以由多个
// 插件各自声明。本包不预设任何命令。
func RequireFullMemberList(pattern ...string) {
	regMu.Lock()
	defer regMu.Unlock()
	patterns = append(patterns, pattern...)
	matcher.Store(regexp.MustCompile(strings.Join(patterns, "|")))
}

// RequireRecvAll 声明"这个命令需要机器人先收到群里的全部消息"。
//
// 打劫、组cp 这类指令正文里 @ 的是别人，官方 API 只有 @机器人 或群主开启
// 「接收所有消息」时才会把消息推给机器人。登记后由本包统一拦截并提示，
// 避免插件静默失败（本包在所有 control 插件之前跑）。
func RequireRecvAll(pattern ...string) {
	recvMu.Lock()
	defer recvMu.Unlock()
	recvPatterns = append(recvPatterns, pattern...)
	recvMatcher.Store(regexp.MustCompile(strings.Join(recvPatterns, "|")))
}

// RequiresRecvAll 判断一条消息是否落在"需要全量消息"的命令里。
func RequiresRecvAll(msg string) bool {
	re := recvMatcher.Load()
	return re != nil && re.MatchString(strings.TrimSpace(msg))
}

// RecvAllGuardedPatterns 返回已登记的正则（诊断用）。
func RecvAllGuardedPatterns() []string {
	recvMu.Lock()
	defer recvMu.Unlock()
	return append([]string(nil), recvPatterns...)
}

// RequiresFullMemberList 判断一条消息是否落在受管命令里。
func RequiresFullMemberList(msg string) bool {
	re := matcher.Load()
	return re != nil && re.MatchString(strings.TrimSpace(msg))
}

// GuardedPatterns 返回当前已登记的正则（诊断用）。
func GuardedPatterns() []string {
	regMu.Lock()
	defer regMu.Unlock()
	return append([]string(nil), patterns...)
}

const (
	hintBlocked = "该指令需要枚举群成员，当前群聊尚未满足条件。\n\n" +
		"请群主在机器人资料页 → 设置 中开启「接收所有消息」，\n" +
		"或为机器人申请群成员列表接口权限。\n\n" +
		"配置生效后重新发送指令即可。"

	hintRecvAll = "该指令需要机器人先收到群里的全部消息才能用。\n\n" +
		"请群主在机器人资料页 → 设置 中勾选「接收所有消息」，\n" +
		"开启后重新发送指令即可。"

	statusAvailable   = "可用"
	statusUnavailable = "不可用（需要接口权限）"
	statusOn          = "已开启"
	statusOff         = "已关闭"
	statusUnknown     = "尚未确认"
)

func init() {
	// 规则里做检查：能力足够时返回 false → 本插件不参与，事件继续传给后面的插件；
	// 不足时发提示并返回 true，配合 SetBlock 把后续插件挡掉。
	engine.On("message", zero.OnlyGroup, func(ctx *zero.Ctx) bool {
		if !RequiresFullMemberList(ctx.MessageString()) {
			return false
		}
		bot, ok := nb.BotOf(ctx.Event.SelfID)
		if !ok {
			return false
		}
		if bot.MemberListAllowed(eventCtx(), ctx.Event.GroupID) {
			return false // 有成员列表权限，放行
		}
		if setting, known := bot.RecvScope(eventCtx(), ctx.Event.GroupID); known && setting == "all" {
			return false // 全量消息已确认开启，成员池够用，放行
		}
		ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(hintBlocked))
		return true
	}).SetBlock(true).FirstPriority().Handle(func(ctx *zero.Ctx) {})

	// 第二道闸：需要「接收所有消息」才能用的指令。
	//
	// 只有"确认关闭"才拦：状态未知时放行，避免误伤已开启但还没发过普通消息的群。
	engine.On("message", zero.OnlyGroup, func(ctx *zero.Ctx) bool {
		if !RequiresRecvAll(ctx.Event.RawMessage) {
			return false
		}
		bot, ok := nb.BotOf(ctx.Event.SelfID)
		if !ok {
			return false
		}
		// 未知时尝试探测一次（白名单走 bot_state；普通机器人只能等事件/全量消息）。
		setting, known := bot.RecvScope(eventCtx(), ctx.Event.GroupID)
		if !known || setting == "all" {
			return false
		}
		ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(hintRecvAll))
		return true
	}).SetBlock(true).FirstPriority().Handle(func(ctx *zero.Ctx) {})

	engine.OnFullMatch("能力检查", zero.OnlyGroup).SetBlock(true).Handle(func(ctx *zero.Ctx) {
		bot, ok := nb.BotOf(ctx.Event.SelfID)
		if !ok {
			return
		}
		gid := ctx.Event.GroupID
		members := bot.MemberListAllowed(eventCtx(), gid)
		setting, known := bot.RecvScope(eventCtx(), gid)
		memberText := statusAvailable
		if !members {
			memberText = statusUnavailable
		}
		recvText := statusUnknown
		if known {
			if setting == "all" {
				recvText = "已开启（all）"
			} else {
				recvText = "未开启（" + setting + "）"
			}
		}
		ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(
			"群成员能力检查\n",
			"· 群成员列表：", memberText, "\n",
			"· 接收消息范围：", recvText, "\n",
			"· 管理员权限：", adminPermText(bot, gid), "\n\n",
			"任意一项可用时，需要枚举群成员的指令均可正常使用。",
		))
	})
}

// adminPermText 展示机器人管理员权限快照（2026-12-11 bot_state 新增字段）。
func adminPermText(bot *nb.Bot, gid int64) string {
	perms := []string{"remove_member", "recall_others_message", "at_all_members"}
	names := map[string]string{
		"remove_member":         "移除成员",
		"recall_others_message": "撤回他人消息",
		"at_all_members":        "@全体成员",
	}
	var parts []string
	knownAny := false
	for _, p := range perms {
		ok, known := bot.AdminPermission(gid, p)
		if !known {
			continue
		}
		knownAny = true
		if ok {
			parts = append(parts, names[p]+"✓")
		} else {
			parts = append(parts, names[p]+"✗")
		}
	}
	if !knownAny {
		return "尚未确认"
	}
	return strings.Join(parts, " / ")
}

// eventCtx 给探测接口一个上下文（探测内部自带 10 秒超时）。
func eventCtx() context.Context {
	return context.Background()
}
