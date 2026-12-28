package nb

// 互动事件（INTERACTION_CREATE）的回调。
//
// 官方文档：消息底部挂载按钮 → 用户点「回调按钮（action.type=1）」→
// 机器人收到 INTERACTION_CREATE（intent INTERACTION = 1<<26）→
// **必须**调用 PUT /interactions/{interaction_id} 回应，否则客户端一直 loading
// 直到超时。响应体只有一个 code：
//
//	0 成功 / 1 操作失败 / 2 操作频繁 / 3 重复操作 / 4 没有权限 / 5 仅管理员可操作
//
// 只有 type=11（消息按钮）和 type=12（快捷菜单）需要回应；其它互动类型
// （消息反馈、清空会话、授权等）调用了也不会报错，但没必要。

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	zero "github.com/wdvxdr1123/ZeroBot"
)

// eventReplyTTL 是"用事件 id 做被动回复"的有效期。
// 官方对被动消息（响应事件）没有写明时长，按群消息被动回复的 5 分钟保守处理。
const eventReplyTTL = 5 * time.Minute

// eventRef 是最近一次可用于被动回复的事件 id。
type eventRef struct {
	id   string
	kind string // 事件类型（GROUP_MEMBER_ADD / INTERACTION_CREATE …）
	at   time.Time
}

// eventReplySupported 判断某类事件能否用 event_id 被动回复。
//
// 官方列了三类：INTERACTION_CREATE、GROUP_ADD_ROBOT、GROUP_MSG_RECEIVE；
// 社区实现另有 FRIEND_ADD / C2C_MSG_RECEIVE。群成员加入/退出**不在**其中，
// 用了会返回 40034027。
//
// 这里只认「基座真的会记录、并且平台真的接受」的类型：
// GROUP_ADD_ROBOT / GROUP_MSG_RECEIVE / C2C_MSG_RECEIVE / FRIEND_ADD 目前
// 根本不会写进 lastEvents（白名单里留着是死代码，反而让 LastEventID 误导调用方），
// 所以先从白名单移除；等这些事件真的被记录时再加回来。
func eventReplySupported(kind string) bool {
	switch kind {
	case "INTERACTION_CREATE":
		return true
	}
	return false
}

// 互动事件响应的 code 取值（见官方文档「互动事件响应」）。
const (
	InteractionOK        = 0 // 成功
	InteractionFailed    = 1 // 操作失败
	InteractionFrequent  = 2 // 操作频繁
	InteractionDuplicate = 3 // 重复操作
	InteractionNoPerm    = 4 // 没有权限
	InteractionAdminOnly = 5 // 仅管理员可操作
)

// InteractionAckInfo describes one button interaction passed to synchronous
// ACK decision hooks. Hooks run in the gateway event goroutine before the event
// is emitted and before the default automatic ACK is scheduled.
type InteractionAckInfo struct {
	SelfID      int64
	GroupID     int64
	UserID      int64
	UserOpenID  string
	GroupOpenID string
	ButtonID    string
	Data        string
}

// InteractionAckHook may decide the ACK code for an interaction synchronously.
// Returning handled=true means the base sends code and does NOT schedule the
// default code=0 automatic ACK. Returning handled=false leaves the normal
// auto-ACK / plugin RespondInteraction flow unchanged.
type InteractionAckHook func(info InteractionAckInfo) (code int, handled bool)

var interactionAckHooks struct {
	sync.RWMutex
	fns []InteractionAckHook
}

// RegisterInteractionAckHook registers a synchronous ACK decision hook.
// Hooks are tried in registration order; the first handled result wins.
// It is intended for infrastructure plugins that must return a non-OK code
// (for example "no permission") without racing the default 120ms auto-ACK.
func RegisterInteractionAckHook(fn InteractionAckHook) {
	if fn == nil {
		return
	}
	interactionAckHooks.Lock()
	interactionAckHooks.fns = append(interactionAckHooks.fns, fn)
	interactionAckHooks.Unlock()
}

func interactionAckDecision(info InteractionAckInfo) (code int, handled bool) {
	interactionAckHooks.RLock()
	fns := append([]InteractionAckHook(nil), interactionAckHooks.fns...)
	interactionAckHooks.RUnlock()
	for _, fn := range fns {
		if c, ok := fn(info); ok {
			return c, true
		}
	}
	return 0, false
}

// interactionAcks 记录已经回应过的 interaction_id。
//
// 平台规定同一个 interaction_id 只能回应一次，重复调用会返回错误；
// 这里做一层去重，自动回应与插件手动回应不会互相打架。
type interactionAcks struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// ackTTL 是 interaction_id 去重记忆的保留时间（回调都是短期的）。
const ackTTL = 10 * time.Minute

func newInteractionAcks() *interactionAcks {
	return &interactionAcks{seen: make(map[string]time.Time, 16)}
}

// claim 第一次见到 id 时返回 true（谁先 claim 谁负责发请求）。
//
// 以前是"超 512 条整表清空"，清空后同一个 id 可能被再次回应；
// 现在按时间淘汰，且只有当前这次调用能拿到所有权。
func (a *interactionAcks) claim(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if len(a.seen) > 512 {
		for k, t := range a.seen {
			if now.Sub(t) > ackTTL {
				delete(a.seen, k)
			}
		}
	}
	if _, ok := a.seen[id]; ok {
		return false
	}
	a.seen[id] = now
	return true
}

// RespondInteraction 回应一次互动事件。
//
// code 用本文件里的 InteractionOK 等常量。同一个 interaction_id 第二次调用
// 直接返回 nil（平台只接受一次，重复调用没有意义）。
func (b *Bot) RespondInteraction(ctx context.Context, interactionID string, code int) error {
	if interactionID == "" {
		return fmt.Errorf("nb: empty interaction id")
	}
	if b.iacts != nil && !b.iacts.claim(interactionID) {
		return nil
	}
	return b.api.Do(ctx, "PUT", "/interactions/"+interactionID,
		map[string]int{"code": code}, nil)
}

// interactionTypeOf 解析互动事件的 type（外层 d.type）。
//
// 11=消息按钮, 12=快捷菜单, 13=消息反馈, 14=清空会话, 15=故事集,
// 16=切换模型, 18/19=用户/群授权。
func interactionTypeOf(p *Payload) (int, bool) {
	var probe struct {
		Type int `json:"type"`
	}
	if err := json.Unmarshal(p.D, &probe); err != nil {
		return 0, false
	}
	return probe.Type, probe.Type != 0
}

// InteractionHit 是一次按钮回调的关键信息。
//
// ZeroBot 的事件结构里没有放按钮字段的位置（多余的 key 会被丢弃），
// 所以按钮的 data/button_id 统一从基座这里取。
type InteractionHit struct {
	ID string // interaction_id：回应按钮（PUT /interactions/{id}）用
	// EventID 是**事件最外层**的 id（网关 payload 的 id），
	// 只有它才能用于「事件被动回复」（send_xxx 的 event_id）。
	// InteractionHit.ID 是 payload.d.id（interaction_id），填进 event_id 会被
	// 平台以 40034025（请求参数 event_id 无效）拒绝。
	EventID  string    // 外层事件 id
	ButtonID string    // 按钮的 id
	Data     string    // 按钮的 action.data
	GID      int64     // 群（或私聊时的 0）
	UID      int64     // 点击的用户
	At       time.Time // 到达时间
}

// InteractionOf 返回 ctx 这条 notice 事件自身携带的按钮回调详情。
//
// 与 LastInteraction(gid) 的区别：后者按群只保留"最新一次"回调；同一群内
// 用户快速连点多枚按钮（或两人同时验证）时，先到的 notice 可能晚于后一次
// 回调被插件处理，再读 LastInteraction 就会读到后一枚按钮的 data/user_id。
// 这里直接从合成 notice 事件的 RawEvent（data/button_id/user_id/group_id/
// event_id/outer_event_id）读取，保证处理的是当前这次点击，无竞态。
func InteractionOf(ctx *zero.Ctx) (InteractionHit, bool) {
	if ctx == nil || ctx.Event == nil {
		return InteractionHit{}, false
	}
	raw := ctx.Event.RawEvent
	if raw.Get("notice_type").String() != "interaction" {
		return InteractionHit{}, false
	}
	hit := InteractionHit{
		ID:       raw.Get("event_id").String(),
		EventID:  raw.Get("outer_event_id").String(),
		ButtonID: raw.Get("button_id").String(),
		Data:     raw.Get("data").String(),
		GID:      raw.Get("group_id").Int(),
		UID:      raw.Get("user_id").Int(),
	}
	if hit.ID == "" && hit.ButtonID == "" && hit.Data == "" {
		return InteractionHit{}, false
	}
	if ts := raw.Get("time").Int(); ts > 0 {
		hit.At = time.Unix(ts, 0)
	} else {
		hit.At = time.Now()
	}
	return hit, true
}

// LastInteraction 返回本群最近一次按钮回调的详情。
func (b *Bot) LastInteraction(gid int64) (InteractionHit, bool) {
	b.imu.Lock()
	defer b.imu.Unlock()
	hit, ok := b.ihits[gid]
	return hit, ok
}

// InteractionID 返回本群最近一次按钮回调的 interaction_id。
//
// 插件的 notice 事件里已经带了 event_id（同一个值），这个方法是给"想再回应
// 一次明确结果"的场景用的（例如判定无权限 → code=4）。
func (b *Bot) InteractionID(gid int64) (string, bool) {
	b.imu.Lock()
	defer b.imu.Unlock()
	id, ok := b.interactions[gid]
	return id, ok
}

// RespondInteractionCtx 用 ctx 所属群最近一次按钮回调的 interaction_id 回应。
//
// 插件在收到 notice_type=interaction 的事件后调用；想给出"没有权限"之类的
// 明确结果时传 InteractionNoPerm 等常量。自动回应已经是 code=0，
// 这里第二次调用只会被去重表拦下、不会真的发请求——真正需要自定义 code 时，
// 应关闭自动回应（后续可按需加开关）。
func (b *Bot) RespondInteractionCtx(ctx context.Context, gid int64, code int) error {
	id, ok := b.InteractionID(gid)
	if !ok {
		return fmt.Errorf("nb: no interaction recorded for group")
	}
	return b.RespondInteraction(ctx, id, code)
}
