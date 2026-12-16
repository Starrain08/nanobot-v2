// Package plugins holds the runtime guard rails shared by every plugin.
//
// The plugins themselves are imported (and thereby ordered) in
// cmd/nanobot/main.go; this package only grants the response switch per
// conversation, because zbpctrl starts silent on a fresh database.
package plugins

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/FloatTech/zbputils/control"
	"github.com/sirupsen/logrus"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

// zbpctrl's CanResponse() returns false on a fresh database, so every
// control-managed plugin stays silent until an admin sends 响应. A bot that
// installs and then never speaks is a bad default.
//
// The obvious fix — control.Response(0) at startup, i.e. "respond everywhere" —
// has a hidden cost: CanResponse() checks the global (gid=0) grant *before* the
// per-group one, so once gid=0 is "respond" a group can never be silenced, and
// 沉默 silently does nothing.
//
// Instead we grant response per conversation on its first message. Each group
// (and each private chat) then behaves like a fresh bot that already said 响应,
// while 沉默 / 响应 / 全局沉默 keep working exactly as zbpctrl intends.
var (
	enabledMu sync.Mutex
	enabled   = make(map[int64]struct{}, 64)

	// globalOff 对应「全局沉默」：为 true 时不再自动开启新会话，
	// 直到管理员发「全局响应」。
	globalOff atomic.Bool

	privateHint sync.Once
)

func init() {
	engine := zero.New()
	// Priority 0: this runs before every control-managed plugin's pre-handler,
	// so the grant is in place for the very first message of a new group.
	engine.On("message/group", zero.OnlyGroup).SetBlock(false).FirstPriority().
		Handle(func(ctx *zero.Ctx) {
			// 这是基座自己的"首次懒初始化"：本群第一次来消息时写一次 zbpctrl 的
			// 响应开关（打开 sqlite、可能还要迁移）。耗时只有 -D 下可见，
			// 用来区分"框架初始化慢"还是"插件/网关慢"。
			start := time.Now()
			grant(ctx.Event.GroupID)
			if d := time.Since(start); d > 20*time.Millisecond {
				logrus.Debugf("plugins: 本群首次开启响应开关耗时 %s（gid=%d）",
					d.Round(time.Millisecond), ctx.Event.GroupID)
			}
		})
	// Private chats are gated by zbputils' newctrl with Handler(ctx.Event.GroupID,…),
	// and GroupID is 0 there — so control plugins follow the *global* switch, not a
	// per-user one. Granting -uid would be dead code; instead tell the user once.
	engine.On("message/private", zero.OnlyPrivate).SetBlock(false).FirstPriority().
		Handle(func(ctx *zero.Ctx) {
			if control.CanResponse(0) {
				return
			}
			privateHint.Do(func() {
				ctx.SendChain(message.Text("私聊里托管插件默认静默，发送 /全局响应 可开启"))
			})
		})
}

// grant opens the response switch for one conversation, once.
func grant(scope int64) {
	if scope == 0 || globalOff.Load() {
		return
	}
	enabledMu.Lock()
	if _, ok := enabled[scope]; ok {
		enabledMu.Unlock()
		return
	}
	enabled[scope] = struct{}{}
	enabledMu.Unlock()
	// Returns "already in response" when an admin enabled it manually first.
	_ = control.Response(scope)
}

// MarkGranted 记录一个被显式开启的会话，供「全局沉默」一并关闭。
func MarkGranted(scope int64) {
	if scope == 0 {
		return
	}
	enabledMu.Lock()
	enabled[scope] = struct{}{}
	enabledMu.Unlock()
}

// SetGlobalOff 记录「全局沉默」状态：为 true 时新会话不再自动开启。
func SetGlobalOff(off bool) { globalOff.Store(off) }

// GlobalOff 报告当前是否处于「全局沉默」。
func GlobalOff() bool { return globalOff.Load() }

// GrantedScopes 返回已经自动开启过的会话（群 + 0 表示私聊/全局）。
func GrantedScopes() []int64 {
	enabledMu.Lock()
	defer enabledMu.Unlock()
	out := make([]int64, 0, len(enabled))
	for gid := range enabled {
		out = append(out, gid)
	}
	return out
}

// SilenceAll 关闭所有已知会话的响应开关，返回被关闭的会话列表。
//
// 「全局沉默」要能压住已经显式开启过的群：zbpctrl 的 CanResponse 会先看
// 每群自己的记录，只写 gid=0 是不够的。
func SilenceAll() []int64 {
	scopes := GrantedScopes()
	for _, gid := range scopes {
		if control.CanResponse(gid) {
			_ = control.Silence(gid)
		}
	}
	return scopes
}
