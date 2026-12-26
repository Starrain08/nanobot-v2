package nb

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wdvxdr1123/ZeroBot/message"
)

// Scene identifies where a message lives.
type Scene string

// Supported scenes.
const (
	SceneGroup   Scene = "group"
	SceneC2C     Scene = "c2c"
	SceneGuild   Scene = "guild"
	SceneChannel Scene = "channel"
)

// Passive reply windows from the documentation.
const (
	// 群被动回复窗口官方为 60 分钟（20261117 变更），不是 5 分钟。
	groupPassiveTTL   = 60 * time.Minute
	c2cPassiveTTL     = 60 * time.Minute
	channelPassiveTTL = 5 * time.Minute
)

// ErrNoReplyWindow means every passive reply slot was used and active push is
// not authorised for this target.
var ErrNoReplyWindow = errors.New("nb: no passive reply window left and active push unavailable")

// ErrUnsupported marks message segments the official platform cannot express.
var ErrUnsupported = errors.New("nb: unsupported on qq-official")

// ErrContentRejected means the platform's safety filter refused the content.
// Retrying the same text is pointless.
var ErrContentRejected = errors.New("nb: content rejected by platform")

// ErrNotFriend means the target user has not added the bot as a friend
// (official error 40054004/40054006).
var ErrNotFriend = errors.New("nb: target user is not a friend of the bot")

// ErrInvalidC2CTarget means msg_id/user_openid mismatch (official 40034024).
var ErrInvalidC2CTarget = errors.New("nb: invalid user_openid for this message")

// ErrNotGroupMessage means SendC2CByGroupMsg was given a non-group message id
// or a message without a usable group ticket.
var ErrNotGroupMessage = errors.New("nb: not a usable group message")

// Ticket is one usable passive-reply credential (msg_id + used msg_seq).
type Ticket struct {
	SelfID int64
	MsgID  string
	Seq    int
	Limit  int
	Expire time.Time
	// OriginScene/OriginTarget 记录票据对应的会话；SenderOID 是群消息发送者的
	// openid（官方 20261117：群 msg_id 可用于私聊回复发送者）。
	OriginScene  Scene
	OriginTarget string
	SenderOID    string
	// RecvAt 是这条入站消息到达的时刻，用来算"首条回复耗时"。
	RecvAt time.Time
	// Idle 是这条消息来之前，本会话沉默了多久（首次/长待机后的指令才关心）。
	Idle time.Duration
	// reported 表示首条回复耗时已经打过日志，避免每次回复都打。
	reported bool
}

func wkey(selfID int64, scene Scene, target string) string {
	return itoa64(selfID) + "\x00" + string(scene) + "\x00" + target
}

// Window keeps the latest passive-reply ticket per conversation.
//
// A plugin may send several messages for one incoming event; each send burns one
// msg_seq, and the platform rejects a repeated msg_id+msg_seq pair.
type Window struct {
	mu    sync.Mutex
	m     map[string]*Ticket
	byMsg map[string]*Ticket   // 入站消息 id -> 票据，用于把回复精确对回到触发它的那条消息
	last  map[string]time.Time // 会话 -> 上一条入站消息的时间，用来算空闲时长
}

// maxByMsg 是"按消息精确关联票据"表的硬上限。超出后淘汰最早过期的条目；
// 单条回复因此可能退回本会话最新票据（与没有 reply 段时的行为一致）。
const maxByMsg = 4096

// NewWindow builds an empty window.
func NewWindow() *Window {
	return &Window{
		m:     make(map[string]*Ticket, 128),
		byMsg: make(map[string]*Ticket, 128),
		last:  make(map[string]time.Time, 128),
	}
}

// Touch records a fresh inbound message as the current reply target.
func (w *Window) Touch(selfID int64, scene Scene, target, msgID string, limit int, ttl time.Duration, senderOID ...string) *Ticket {
	if target == "" || msgID == "" {
		return nil
	}
	now := time.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	t := &Ticket{
		SelfID:       selfID,
		MsgID:        msgID,
		Limit:        limit,
		Expire:       now.Add(ttl),
		RecvAt:       now,
		OriginScene:  scene,
		OriginTarget: target,
	}
	if len(senderOID) > 0 {
		t.SenderOID = senderOID[0]
	}
	key := wkey(selfID, scene, target)
	if prev, ok := w.last[key]; ok && !prev.IsZero() {
		t.Idle = now.Sub(prev)
	}
	w.last[key] = now
	w.m[key] = t
	// 旧实现每来一条消息就把 byMsg 全表扫一遍删过期项（超过 256 条后每条都扫），
	// 4096 条时单条消息要扫几千项——100k 消息压测里这就是主要开销。现在只在
	// 超上限时一次性按 Expire 淘汰到一半，过期项本来就是最旧的，会被顺带清掉。
	w.byMsg[msgID] = t
	if len(w.byMsg) > maxByMsg {
		w.trimByMsgLocked()
	}
	return t
}

// trimByMsgLocked 把 byMsg 裁到 maxByMsg/2（调用方须持有 w.mu）。
//
// 被淘汰消息的回复会退回"本会话最新票据"，与没有 reply 段时的兜底一致。
func (w *Window) trimByMsgLocked() {
	type entry struct {
		k string
		t time.Time
	}
	all := make([]entry, 0, len(w.byMsg))
	for k, v := range w.byMsg {
		all = append(all, entry{k, v.Expire})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
	keep := maxByMsg / 2
	for _, e := range all[:len(all)-keep] {
		delete(w.byMsg, e.k)
	}
}

// ReportFirstReply 返回这条入站消息"第一次被回复"时的接收时刻，并标记已上报。
//
// 用它算"从收到消息到发出第一条回复"的耗时：插件首次懒初始化（开库、解析字体、
// 下载素材）的代价都算在里面，正好对应"待机久了第一条指令很慢"。
func (w *Window) ReportFirstReply(msgID string) (recvAt time.Time, idle time.Duration, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.byMsg[msgID]
	if t == nil || t.RecvAt.IsZero() || t.reported {
		return time.Time{}, 0, false
	}
	t.reported = true
	return t.RecvAt, t.Idle, true
}

// NextFor 优先用"被回复的那条消息"的票据。
//
// 群里的被动回复凭据是"每条入站消息一个 msg_id"，而一个会话同时只保留最新的
// 票据。两条消息挨得很近时，先处理的那条可能拿到后一条的 msg_id —— 客户端
// 看起来就是"回复串到了别人那条消息下面"（内容对、位置错）。
//
// 插件普遍用 message.Reply(ctx.Event.MessageID) 标明在回哪条，这里据此把票据
// 对回去；对不上再退回最新票据。
func (w *Window) NextFor(selfID int64, scene Scene, target, replyTo string) (*Ticket, bool) {
	if replyTo != "" {
		w.mu.Lock()
		t := w.byMsg[replyTo]
		if t != nil && time.Now().Before(t.Expire) && t.Seq < t.Limit {
			t.Seq++
			cp := *t
			w.mu.Unlock()
			return &cp, true
		}
		w.mu.Unlock()
	}
	return w.Next(selfID, scene, target)
}

// TicketFor looks up a ticket by its platform msg_id without consuming a slot.
func (w *Window) TicketFor(msgID string) (*Ticket, bool) {
	if msgID == "" {
		return nil, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.byMsg[msgID]
	if t == nil || time.Now().After(t.Expire) || t.Seq >= t.Limit {
		return nil, false
	}
	cp := *t
	return &cp, true
}

// NextTicket increments and returns the ticket identified by msg_id.
func (w *Window) NextTicket(msgID string) (*Ticket, bool) {
	if msgID == "" {
		return nil, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.byMsg[msgID]
	if t == nil || time.Now().After(t.Expire) || t.Seq >= t.Limit {
		return nil, false
	}
	t.Seq++
	cp := *t
	return &cp, true
}

// BumpTicket forces the next sequence on the ticket identified by msg_id.
func (w *Window) BumpTicket(msgID string, seq int) {
	if msgID == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if t := w.byMsg[msgID]; t != nil {
		t.Seq = seq
	}
}

// InvalidateTicket removes a ticket by msg_id (used when the platform reports
// msg_id expired or its passive budget exhausted), including the latest-ticket
// entry if it points to the same ticket.
func (w *Window) InvalidateTicket(msgID string) {
	if msgID == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.byMsg[msgID]
	if t == nil {
		return
	}
	delete(w.byMsg, msgID)
	key := wkey(t.SelfID, t.OriginScene, t.OriginTarget)
	if w.m[key] == t {
		delete(w.m, key)
	}
}

// Next returns the next unused ticket, incrementing its sequence.
func (w *Window) Next(selfID int64, scene Scene, target string) (*Ticket, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.m[wkey(selfID, scene, target)]
	if t == nil || time.Now().After(t.Expire) || t.Seq >= t.Limit {
		return nil, false
	}
	t.Seq++
	cp := *t
	return &cp, true
}

// Refund returns a consumed reply slot. It is used when the request never
// reached the platform (transport error), so a flaky network does not silently
// burn the 5-reply budget.
func (w *Window) Refund(selfID int64, scene Scene, target string, seq int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t := w.m[wkey(selfID, scene, target)]; t != nil && seq > 0 && t.Seq == seq {
		t.Seq--
	}
}

// RefundTicket returns a consumed slot to the ticket identified by msgID.
//
// 与 Refund 的区别：插件用 message.Reply(旧消息) 回复时，NextFor 取的是那条
// 旧消息自己的票据，退号也必须退到同一张票据上；Refund 只看"本会话最新票据"，
// 在这种情况下会退错/退不掉，导致被动额度被白白记满。
func (w *Window) RefundTicket(msgID string, seq int) {
	if msgID == "" || seq <= 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if t := w.byMsg[msgID]; t != nil && t.Seq == seq {
		t.Seq--
	}
}

// Bump forces the ticket's next sequence number (used after a dedup rejection).
func (w *Window) Bump(selfID int64, scene Scene, target string, seq int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t := w.m[wkey(selfID, scene, target)]; t != nil {
		t.Seq = seq
	}
}

// Invalidate drops the ticket entirely (msg_id expired or budget exhausted).
func (w *Window) Invalidate(selfID int64, scene Scene, target string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.m, wkey(selfID, scene, target))
}

// Peek reports whether a usable ticket exists without consuming it.
func (w *Window) Peek(selfID int64, scene Scene, target string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.m[wkey(selfID, scene, target)]
	return t != nil && time.Now().Before(t.Expire) && t.Seq < t.Limit
}

// Caps tracks per-group runtime grants (the owner-side switches).
type Caps struct {
	mu        sync.RWMutex
	proactive map[string]bool
	whitelist map[Scene]bool
	// recvAll 三态：0 未知、1 开、2 关
	recvAll map[string]int8
	// botAdmin 记录机器人自己在该群是不是管理员/群主（决定被动回复 5 次还是 50 次）
	botAdmin map[string]bool
	// recvScope 记录 recv_msg_setting 原文：all / only_mention / mention_and_context
	recvScope map[string]string
	// adminPerms 记录机器人管理员权限：permission -> 是否可用
	adminPerms map[string]map[string]bool
}

// NewCaps builds the capability table.
func NewCaps() *Caps {
	return &Caps{
		proactive:  make(map[string]bool),
		botAdmin:   make(map[string]bool),
		whitelist:  make(map[Scene]bool),
		recvAll:    make(map[string]int8),
		recvScope:  make(map[string]string),
		adminPerms: make(map[string]map[string]bool),
	}
}

// SetRecvAll records whether the group lets the bot receive every message.
//
// 官方只有白名单机器人能查 bot_state.recv_msg_setting，普通机器人只能靠
// "收到了 GROUP_MESSAGE_CREATE"（全量模式事件）来正向确认。
func (c *Caps) SetRecvAll(scene Scene, target string, all bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := int8(2)
	if all {
		v = 1
	}
	if c.recvAll == nil { // 零值 Caps 也要能用（防御性，正常由 New 初始化）
		c.recvAll = make(map[string]int8, 8)
	}
	c.recvAll[string(scene)+"\x00"+target] = v
}

// RecvAllState reports whether the group is known to push every message.
//
// known=false 表示"没观测到过"：既没收到全量消息事件，也没收到开关事件，
// 白名单下也没查过 bot_state。调用方不能把 unknown 当成"关闭"。
func (c *Caps) RecvAllState(scene Scene, target string) (all, known bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.recvAllLocked(scene, target)
}

// recvAllLocked 必须在已持有 c.mu（读或写）时调用。
//
// 注意：RecvAll 原来在持读锁的情况下又调 RecvAllState 再取一次 RLock——
// Go 的 RWMutex 在有写者排队时会阻塞新的 RLock，这种嵌套读锁**可能永久死锁**，
// 并让后续所有写者（每条非 @ 群消息都会 SetRecvAll）一起卡死。
func (c *Caps) recvAllLocked(scene Scene, target string) (all, known bool) {
	switch c.recvAll[string(scene)+"\x00"+target] {
	case 1:
		return true, true
	case 2:
		return false, true
	}
	return false, false
}

// SetRecvScope records recv_msg_setting as reported by bot_state or events.
func (c *Caps) SetRecvScope(scene Scene, target, setting string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := string(scene) + "\x00" + target
	if c.recvScope == nil {
		c.recvScope = make(map[string]string)
	}
	if c.recvAll == nil {
		c.recvAll = make(map[string]int8)
	}
	setting = strings.TrimSpace(setting)
	c.recvScope[key] = setting
	if setting == "all" {
		c.recvAll[key] = 1
	} else if setting != "" {
		c.recvAll[key] = 2
	}
}

// RecvScope returns recv_msg_setting and whether it is known.
func (c *Caps) RecvScope(scene Scene, target string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	all, known := c.recvAllLocked(scene, target)
	if !known {
		return "", false
	}
	if s := c.recvScope[string(scene)+"\x00"+target]; s != "" {
		return s, true
	}
	if all {
		return "all", true
	}
	return "", true
}

// SetAdminPermissions replaces the bot's admin-permission snapshot.
func (c *Caps) SetAdminPermissions(scene Scene, target string, items []BotPermissionItem) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := make(map[string]bool, len(items))
	for _, it := range items {
		if it.Permission != "" {
			m[it.Permission] = it.GroupAuthorized
		}
	}
	if c.adminPerms == nil {
		c.adminPerms = make(map[string]map[string]bool)
	}
	c.adminPerms[string(scene)+"\x00"+target] = m
}

// SetAdminPermission updates a single permission (from GROUP_BOT_PERMISSION_CHANGE).
func (c *Caps) SetAdminPermission(scene Scene, target, perm string, enabled bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := string(scene) + "\x00" + target
	if c.adminPerms == nil {
		c.adminPerms = make(map[string]map[string]bool)
	}
	m := c.adminPerms[key]
	if m == nil {
		m = make(map[string]bool)
		c.adminPerms[key] = m
	}
	m[perm] = enabled
}

// ClearAdminPermissions drops the cached permission snapshot.
func (c *Caps) ClearAdminPermissions(scene Scene, target string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.adminPerms, string(scene)+"\x00"+target)
}

// AdminPermission reports whether perm is granted to the bot, and whether known.
func (c *Caps) AdminPermission(scene Scene, target, perm string) (bool, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	m := c.adminPerms[string(scene)+"\x00"+target]
	if m == nil {
		return false, false
	}
	v, ok := m[perm]
	return v, ok
}

// RecvAll reports whether the group is known to push every message.
func (c *Caps) RecvAll(scene Scene, target string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, _ := c.recvAllLocked(scene, target)
	return v
}

// SetProactive records the owner's "allow proactive push" setting.
func (c *Caps) SetProactive(scene Scene, target string, allow bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.proactive[string(scene)+"\x00"+target] = allow
}

// Proactive reports the cached grant (defaults to false: never assume).
func (c *Caps) Proactive(scene Scene, target string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.proactive[string(scene)+"\x00"+target]
}

// SetBotAdmin 记录"机器人自己在该群是管理员/群主"（bot_state.member_role）。
//
// 官方：机器人开发者（机器人账号的管理员）为该群群主或管理员时，
// 每条群消息的被动回复上限由 5 次提升到 50 次。
func (c *Caps) SetBotAdmin(scene Scene, target string, admin bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.botAdmin[string(scene)+"\x00"+target] = admin
}

// BotAdmin 返回缓存的"机器人是该群管理员"标记。
func (c *Caps) BotAdmin(scene Scene, target string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.botAdmin[string(scene)+"\x00"+target]
}

// SetWhitelist marks a scene family as covered by the platform whitelist.
func (c *Caps) SetWhitelist(scene Scene, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.whitelist[scene] = ok
}

// Whitelisted reports whether whitelist-only endpoints may be attempted.
func (c *Caps) Whitelisted(scene Scene) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.whitelist[scene]
}

// Uploader converts local media into a file_info accepted by msg_type=7.
//
// The default implementation only handles public URLs (the platform downloads
// them). Local bytes need the chunked-upload flow, which depends on deployment
// specifics, so it is pluggable.
type Uploader interface {
	Resolve(ctx context.Context, scene Scene, target, ref string, fileType int) (fileInfo string, err error)
}

// URLUploader uploads media by public URL.
type URLUploader struct {
	Bot *Bot
}

// Resolve implements Uploader for http(s) refs.
func (u *URLUploader) Resolve(ctx context.Context, scene Scene, target, ref string, fileType int) (string, error) {
	if !strings.HasPrefix(ref, "http://") && !strings.HasPrefix(ref, "https://") {
		return "", fmt.Errorf("%w: media ref %q is not a public URL (plug a chunked Uploader)", ErrUnsupported, ref)
	}
	return u.Bot.UploadByURL(ctx, scene, target, ref, fileType)
}

// namedUploader 是 Uploader 的可选增强接口：允许传入展示文件名。
// 自定义 Uploader 不实现时退回原 Resolve，保持接口兼容。
type namedUploader interface {
	ResolveNamed(ctx context.Context, scene Scene, target, ref, displayName string, fileType int) (string, error)
}

func (b *Bot) resolveMedia(ctx context.Context, scene Scene, target, ref, displayName string, fileType int) (string, error) {
	if b.uploader == nil {
		return "", fmt.Errorf("%w: no uploader configured", ErrUnsupported)
	}
	if nu, ok := b.uploader.(namedUploader); ok {
		return nu.ResolveNamed(ctx, scene, target, ref, displayName, fileType)
	}
	return b.uploader.Resolve(ctx, scene, target, ref, fileType)
}

// buildPost converts OneBot segments into a MessagePost.
//
// extra holds additional media segments that must be sent as separate messages
// because msg_type=7 carries exactly one media item.
func (b *Bot) buildPost(ctx context.Context, scene Scene, target string, msg message.Message) (*MessagePost, []message.Segment, error) {
	post := &MessagePost{}
	var content strings.Builder
	var extra []message.Segment

	for _, seg := range msg {
		switch seg.Type {
		case "text":
			content.WriteString(escapeText(seg.Data["text"]))
		case "at":
			qq := seg.Data["qq"]
			if qq == "all" {
				content.WriteString("<qqbot-at-everyone />")
				continue
			}
			id, err := strconv.ParseInt(qq, 10, 64)
			if err != nil {
				continue
			}
			if oid, ok := b.ids.OID(id); ok {
				// 文本消息只能用旧写法：官方虽然标注 <@userid> "即将弃用"，
				// 但 <qqbot-at-user> 在群聊里只支持 markdown 消息，写进文本
				// 消息会被平台拒绝。要真 @ 请用 nb.MarkdownReply(To)。
				content.WriteString("<@" + oid + ">")
			}
		case "face":
			content.WriteString("<emoji:" + seg.Data["id"] + ">")
		case "markdown":
			md := &Markdown{
				Content:                  seg.Data["content"],
				ForceVerifyImageResource: seg.Data["force_verify"] == "true",
			}
			if tid := seg.Data["template_id"]; tid != "" {
				md.CustomTemplateID = tid
				var params []MarkdownParam
				if err := jsonUnmarshalString(seg.Data["params"], &params); err != nil {
					return nil, nil, fmt.Errorf("%w: bad markdown params: %v", ErrUnsupported, err)
				}
				md.Params = params
			}
			if err := validateMarkdown(md.Content, md.CustomTemplateID); err != nil {
				return nil, nil, err
			}
			post.Markdown = md
		case "ark":
			var ark MessageArk
			if err := jsonUnmarshalString(seg.Data["data"], &ark); err == nil {
				post.Ark = &ark
			}
		case "embed":
			var emb MessageEmbed
			if err := jsonUnmarshalString(seg.Data["data"], &emb); err == nil {
				post.Embed = &emb
			}
		case "card":
			var card Card
			if err := jsonUnmarshalString(seg.Data["data"], &card); err != nil {
				return nil, nil, fmt.Errorf("%w: bad card: %v", ErrUnsupported, err)
			}
			post.Card = &card
		case "stream":
			return nil, nil, fmt.Errorf("%w: use Bot.StreamSend for streaming", ErrUnsupported)
		case "keyboard":
			var kb Keyboard
			if err := jsonUnmarshalString(seg.Data["data"], &kb); err == nil {
				post.Keyboard = &kb
			}
		case "event_reply":
			post.EventID = seg.Data["id"]
		case "reply":
			id, err := strconv.ParseInt(seg.Data["id"], 10, 64)
			if err == nil {
				if oid, ok := b.ids.OID(id); ok {
					post.MessageReference = &MessageReference{MessageID: oid}
				}
			}
		case "image", "record", "video", "file":
			if post.Media != nil {
				extra = append(extra, seg)
				continue
			}
			ft := fileTypeOf(seg.Type)
			ref := seg.Data["file"]
			if ref == "" {
				ref = seg.Data["url"]
			}
			// message.File(file, name) 的展示名在 Data["name"]；兼容 file_name。
			// 旧实现只让上传器取本地路径 basename，指定文件名会被丢弃。
			displayName := seg.Data["name"]
			if displayName == "" {
				displayName = seg.Data["file_name"]
			}
			info, err := b.resolveMedia(ctx, scene, target, ref, displayName, ft)
			if err != nil {
				return nil, nil, err
			}
			post.Media = &MediaInfo{FileInfo: info}
		case "node", "forward":
			return nil, nil, fmt.Errorf("%w: merged forward", ErrUnsupported)
		case "poke", "mface", "share", "music", "xml", "json":
			return nil, nil, fmt.Errorf("%w: segment %q", ErrUnsupported, seg.Type)
		default:
			if t, ok := seg.Data["text"]; ok {
				content.WriteString(escapeText(t))
			}
		}
	}

	post.Content = content.String()
	switch {
	case post.Ark != nil:
		post.MsgType = 3
	case post.Embed != nil:
		post.MsgType = 4
	case post.Markdown != nil:
		post.MsgType = 2
	case post.Card != nil:
		if err := validateCard(post.Card); err != nil {
			return nil, nil, err
		}
		post.MsgType = 8
	case post.Media != nil:
		post.MsgType = 7
		// Content is kept here on purpose: send() splits "text + media" into two
		// messages (msg_type=7 cannot carry text). Clearing it here lost the text.
	default:
		post.MsgType = 0
	}
	if post.MsgType == 0 && post.Content == "" && post.Keyboard == nil {
		return nil, nil, fmt.Errorf("%w: empty message", ErrUnsupported)
	}
	return post, extra, nil
}

func fileTypeOf(seg string) int {
	switch seg {
	case "image":
		return 1
	case "video":
		return 2
	case "record":
		return 3
	default:
		return 4
	}
}

// validateCard 按官方图文卡片字段约束校验：title 1~50、description 1~200、
// url/pic_url 必须 https 且 ≤1024 字符。
func validateCard(c *Card) error {
	if c == nil || c.Content == nil {
		return fmt.Errorf("%w: card needs content", ErrUnsupported)
	}
	if c.Type == "" {
		c.Type = "tuwen"
	}
	cc := c.Content
	if n := len([]rune(cc.Title)); n < 1 || n > 50 {
		return fmt.Errorf("%w: card title must be 1~50 chars (got %d)", ErrUnsupported, n)
	}
	if n := len([]rune(cc.Description)); n < 1 || n > 200 {
		return fmt.Errorf("%w: card description must be 1~200 chars (got %d)", ErrUnsupported, n)
	}
	if !strings.HasPrefix(cc.URL, "https://") || len(cc.URL) > 1024 {
		return fmt.Errorf("%w: card url must be https and <=1024 chars", ErrUnsupported)
	}
	if !strings.HasPrefix(cc.PicURL, "https://") || len(cc.PicURL) > 1024 {
		return fmt.Errorf("%w: card pic_url must be https and <=1024 chars", ErrUnsupported)
	}
	return nil
}

// validateMarkdown enforces the platform rule that native content and a
// template are mutually exclusive (error 50057), and that at least one exists.
func validateMarkdown(content, templateID string) error {
	switch {
	case content == "" && templateID == "":
		return fmt.Errorf("%w: markdown needs content or a template id", ErrUnsupported)
	case content != "" && templateID != "":
		return fmt.Errorf("%w: markdown content and template are mutually exclusive (platform 50057)", ErrUnsupported)
	}
	return nil
}

// escapeText 现在**不做任何转义**。
//
// 实测：官方文本消息不会把 `&gt;` / `&amp;` / `&lt;` 还原成字符，原样显示。
// 于是 runcode 回包开头的 "> " 变成了字面上的 "&gt; 测试群员"（用户截图反馈）。
// 平台只把 `<@openid>` / `<emoji:id>` 当内联标记，普通文本直接发原文即可；
// 为了不让用户文本里偶然出现的 `<@...>` 变成 @，只把 "<@" 中间插一个零宽不
// 可见字符是不可接受的（会污染复制），所以这里保持原样，接受这一极小概率。
func escapeText(s string) string { return s }

// SendGroup sends to a QQ group, consuming a passive slot when available.
func (b *Bot) SendGroup(ctx context.Context, groupOID string, msg message.Message) (int64, error) {
	return b.send(ctx, SceneGroup, groupOID, msg)
}

// SendC2C sends a direct message.
func (b *Bot) SendC2C(ctx context.Context, userOID string, msg message.Message) (int64, error) {
	return b.send(ctx, SceneC2C, userOID, msg)
}

// SendGroupPassiveText 用指定的入站消息 msg_id（例如戳一戳事件的 id）被动回复群文本。
// 它不走"会话最新票据"选择，避免处理期间来了新普通消息时回复串到别的消息下。
// 仅作兜底使用：平台可能对特定被动回复（如戳一戳）自动加 @，优先用主动文本。
func (b *Bot) SendGroupPassiveText(ctx context.Context, groupOID, msgID, text string) (int64, error) {
	if groupOID == "" || msgID == "" || text == "" {
		return 0, fmt.Errorf("%w: empty passive text/ticket", ErrUnsupported)
	}
	gid := b.ids.IID("group", groupOID)
	// 先记录 gid（IID 可能新建映射），成功后再按统一格式写一条发送日志。
	if _, ok := b.win.TicketFor(msgID); !ok {
		return 0, fmt.Errorf("%w: poke passive ticket unavailable", ErrNoReplyWindow)
	}
	post := &MessagePost{MsgType: 0, Content: escapeText(text)}
	id, err := b.deliver(ctx, SceneGroup, groupOID, post, msgID)
	if err != nil {
		return 0, err
	}
	b.log.Infof("[api] 发送群消息(%d): %s (id=%d)", gid, text, id)
	return id, nil
}

// SendGroupProactiveText 以纯主动消息发送一条群文本，不携带 msg_id/event_id，
// 不消费任何被动票据。用于"被动回复会被平台自动加 @"的场景（例如戳一戳）。
//
// 与 SendGroup 不同：本方法刻意绕过被动票据选择；调用前应确认当前群允许主动
// 消息（如 guard.ProactiveAllowed / BotState），且群主动权限必须已在 Caps 缓存为
// true，否则返回 ErrNoReplyWindow。平台拒绝 40034100/40034105 时撤销缓存并映射
// 为 ErrNoReplyWindow。
func (b *Bot) SendGroupProactiveText(ctx context.Context, groupOID, text string) (int64, error) {
	if groupOID == "" || text == "" {
		return 0, fmt.Errorf("%w: empty proactive text", ErrUnsupported)
	}
	if !b.caps.Proactive(SceneGroup, groupOID) {
		return 0, ErrNoReplyWindow
	}
	post := &MessagePost{MsgType: 0, Content: escapeText(text)}
	sent, err := b.post(ctx, SceneGroup, groupOID, post)
	if err != nil {
		if ee, ok := err.(*EmbeddedError); ok {
			switch ee.ErrCode {
			case 40034100, 40034105: // proactive throttled / not authorised
				b.caps.SetProactive(SceneGroup, groupOID, false)
				return 0, fmt.Errorf("%w: %v", ErrNoReplyWindow, err)
			case 40034006, 1100100, 1100101:
				return 0, fmt.Errorf("%w: %v", ErrContentRejected, err)
			}
		}
		return 0, err
	}
	id := b.accept(SceneGroup, groupOID, sent, post)
	// 与 ZeroBot SendGroupMessage 的成功日志保持一致：直接经基座直发的群消息
	// 也必须留下 `[api] 发送群消息(gid): 内容 (id=平台消息id)`，否则后台看不到
	// 戳一戳这类不经过 ZeroBot API 的回复动作。
	b.log.Infof("[api] 发送群消息(%d): %s (id=%d)", b.ids.IID("group", groupOID), text, id)
	return id, nil
}

// send implements the passive-first pipeline.
func (b *Bot) send(ctx context.Context, scene Scene, target string, msg message.Message) (int64, error) {
	return b.sendWithTicket(ctx, scene, target, msg, "")
}

// SendC2CByGroupMsg 用一条群消息的 msg_id 向该消息的发送者发起私聊被动回复
// （官方 2026-11-17 新增能力）。
//
// groupMsgID 是群消息的内部 message_id（如 ctx.Event.MessageID / message_id
// 字段）。成功时与群内回复共用同一个 msg_id 的次数上限（服务端判定，非好友
// 返回 ErrNotFriend）。
func (b *Bot) SendC2CByGroupMsg(ctx context.Context, groupMsgID int64, msg message.Message) (int64, error) {
	oid, ok := b.ids.OID(groupMsgID)
	if !ok {
		return 0, fmt.Errorf("%w: unknown message id %d", ErrNotGroupMessage, groupMsgID)
	}
	t, ok := b.win.TicketFor(oid)
	if !ok {
		return 0, fmt.Errorf("%w: no usable passive ticket for message %d", ErrNoReplyWindow, groupMsgID)
	}
	if t.OriginScene != SceneGroup || t.SenderOID == "" {
		return 0, fmt.Errorf("%w: message %d is not a group message with sender openid", ErrNotGroupMessage, groupMsgID)
	}
	return b.sendWithTicket(ctx, SceneC2C, t.SenderOID, msg, oid)
}

func (b *Bot) sendWithTicket(ctx context.Context, scene Scene, target string, msg message.Message, explicitTicket string) (int64, error) {
	post, extra, err := b.buildPost(ctx, scene, target, msg)
	if err != nil {
		return 0, err
	}

	// Neither msg_type=2 (markdown) nor msg_type=7 (media) may carry `content`:
	// the platform rejects the first outright and ignores/drops the second. So a
	// "text + markdown/media" message is split — text first, rich payload second.
	if post.Content != "" && (post.Media != nil || post.Markdown != nil) {
		if _, err := b.deliver(ctx, scene, target, &MessagePost{
			MsgType: 0, Content: post.Content,
			MsgID: post.MsgID, MsgSeq: post.MsgSeq, EventID: post.EventID,
		}, explicitTicket); err != nil {
			return 0, err
		}
		post.Content = ""
	}

	// msg_type=2 与 msg_type=7 互斥：同一条请求里既带 markdown 又带 media 时，
	// 平台只渲染 markdown，图片被静默丢弃（qqwife 的头像就是不显示的原因）。
	// 拆成两条：先 markdown（文字 + @），再原生图片。
	if post.Markdown != nil && post.Media != nil {
		media := post.Media
		post.Media = nil
		if _, err := b.deliver(ctx, scene, target, post, explicitTicket); err != nil {
			return 0, err
		}
		return b.deliver(ctx, scene, target, &MessagePost{
			MsgType: 7, Media: media,
			MsgID: post.MsgID, MsgSeq: post.MsgSeq, EventID: post.EventID,
		}, explicitTicket)
	}

	id, err := b.deliver(ctx, scene, target, post, explicitTicket)
	if err != nil {
		return 0, err
	}

	// Follow-up media. A single segment may expand into more segments, so the
	// queue grows while we iterate and nothing is dropped.
	queue := extra
	for i := 0; i < len(queue); i++ {
		sub, more, e := b.buildPost(ctx, scene, target, message.Message{queue[i]})
		queue = append(queue, more...)
		if e != nil {
			continue
		}
		if _, e := b.deliver(ctx, scene, target, sub, explicitTicket); e != nil {
			b.log.Warnf("follow-up media dropped: %v", e)
			break
		}
	}
	return id, nil
}

// deliver sends one built post: it takes a passive ticket, retries the
// recoverable platform errors once, and refunds the slot on transport failures.
func (b *Bot) deliver(ctx context.Context, scene Scene, target string, post *MessagePost, ticketMsgID ...string) (int64, error) {
	// 显式票据来源（群 msg_id 跨场景私聊回复）：直接按 msg_id 递增共享序号。
	explicit := ""
	if len(ticketMsgID) > 0 {
		explicit = ticketMsgID[0]
	}
	var t *Ticket
	var hasTicket bool
	if explicit != "" {
		t, hasTicket = b.win.NextTicket(explicit)
	} else {
		// 用 reply 段里的消息 id 精确关联票据，避免并发事件互相抢 msg_id。
		var replyTo string
		if post.MessageReference != nil {
			replyTo = post.MessageReference.MessageID
		}
		t, hasTicket = b.win.NextFor(b.selfID, scene, target, replyTo)
	}
	if !hasTicket && post.EventID == "" && scene == SceneGroup {
		// 没有 msg_id 票据时，退而用"最近一次事件"做被动回复。
		// 注意：官方只允许少数事件用 event_id 回复
		//   INTERACTION_CREATE / GROUP_ADD_ROBOT / GROUP_MSG_RECEIVE
		// （群成员加入/退出不在其中，用了会 40034027）。
		if gid, ok := b.gidOfGroupOID(target); ok {
			if ref, ok := b.lastEventRef(gid, eventReplyTTL); ok && eventReplySupported(ref.kind) {
				post.EventID = ref.id
			}
		}
	}
	if post.EventID != "" {
		// 事件被动回复同样按 (event_id, msg_seq) 去重，必须递增 seq。
		if post.MsgSeq == 0 {
			post.MsgSeq = b.nextEventSeq(post.EventID)
		}
		sent, err := b.post(ctx, scene, target, post)
		if err != nil {
			if ee, ok := err.(*EmbeddedError); ok {
				switch ee.ErrCode {
				case 40054005: // 同一 event_id+seq 去重：换一个新序号重试一次
					// 注意：这里不能用 Bump(..., 1)——那是 msg_id 票据的序号，
					// 事件回复跟它无关，改成 1 反而会让之后的 msg_id 回复撞车。
					post.MsgSeq = b.nextEventSeq(post.EventID)
					if s2, e := b.post(ctx, scene, target, post); e == nil {
						return b.accept(scene, target, s2, post), nil
					}
					return 0, err
				case 40034006, 1100100, 1100101:
					return 0, fmt.Errorf("%w: %v", ErrContentRejected, err)
				case 40034025, 40034026, 40034027:
					// event_id 无效 / 该事件不支持事件被动回复。
					// 别直接把失败甩给用户：清掉 event_id 再发一次普通消息
					// （有 msg_id 票据就走被动回复，没有就走主动消息）。
					b.log.Warnf("event reply rejected (code=%d), 降级为普通消息重试", ee.ErrCode)
					post.EventID = ""
					post.MsgSeq = 0
					if s2, e := b.post(ctx, scene, target, post); e == nil {
						return b.accept(scene, target, s2, post), nil
					}
					return 0, fmt.Errorf("%w: 该事件不支持用 event_id 被动回复: %v", ErrUnsupported, err)
				}
			}
			return 0, err
		}
		return b.accept(scene, target, sent, post), nil
	}
	if hasTicket {
		// A reply quoting the trigger is already expressed by msg_id.
		if post.MessageReference != nil && post.MessageReference.MessageID == t.MsgID {
			post.MessageReference = nil
		}
		post.MsgID = t.MsgID
		post.MsgSeq = t.Seq
	} else if post.EventID == "" && !b.caps.Proactive(scene, target) {
		// 既没有 msg_id 票据、也没有可用的 event_id，才只能走主动消息。
		return 0, ErrNoReplyWindow
	}

	sent, err := b.post(ctx, scene, target, post)
	if err == nil {
		// 只有拿到"这条消息的第一次回复"才记录，且只在 -D 下可见。
		if hasTicket && t.Seq == 1 {
			if recvAt, idle, ok := b.win.ReportFirstReply(t.MsgID); ok {
				b.log.Debugf("plugin: 首条回复耗时 %s（%s idle_before=%s msg=%s）",
					time.Since(recvAt).Round(time.Millisecond), scene,
					idle.Round(time.Second), t.MsgID)
			}
		}
		return b.accept(scene, target, sent, post), nil
	}

	// The request never reached the platform: give the passive slot back.
	if hasTicket && !isAPIError(err) {
		// 退到"实际使用的那张票据"上：引用旧消息时它不一定是最新票据。
		b.win.RefundTicket(t.MsgID, t.Seq)
		return 0, err
	}

	ee, ok := err.(*EmbeddedError)
	if !ok {
		return 0, err
	}
	switch ee.ErrCode {
	case 40054005: // identical msg_id+msg_seq already used: bump and retry once
		if !hasTicket {
			return 0, err
		}
		next := t.Seq + 1
		b.win.BumpTicket(t.MsgID, next) // the old seq is now taken
		post.MsgID = t.MsgID
		post.MsgSeq = next
		if s2, e := b.post(ctx, scene, target, post); e == nil {
			return b.accept(scene, target, s2, post), nil
		}
		return 0, err

	case 40034128: // passive reply count/time limit exhausted: never burn proactive quota silently
		b.win.InvalidateTicket(t.MsgID)
		return 0, fmt.Errorf("%w: %v", ErrNoReplyWindow, err)

	case 40034005, 304103: // msg_id expired: fall back to active push when allowed
		b.win.InvalidateTicket(t.MsgID)
		post.MsgID, post.MsgSeq = "", 0
		if !b.caps.Proactive(scene, target) {
			return 0, fmt.Errorf("%w: %v", ErrNoReplyWindow, err)
		}
		s2, e := b.post(ctx, scene, target, post)
		if e != nil {
			return 0, e
		}
		return b.accept(scene, target, s2, post), nil

	case 40054004, 40054006: // not friend / friend verification failed
		// 私聊回复失败不影响该 msg_id 继续在群内回复，不能作废整张票据。
		return 0, fmt.Errorf("%w: %v", ErrNotFriend, err)

	case 40034024: // msg_id/user_openid mismatch or invalid
		return 0, fmt.Errorf("%w: %v", ErrInvalidC2CTarget, err)

	case 40034006, 1100100, 1100101: // safety filter: do not retry
		return 0, fmt.Errorf("%w: %v", ErrContentRejected, err)

	case 304019: // @全体成员 quota exceeded: strip it and retry once
		if !strings.Contains(post.Content, "<qqbot-at-everyone />") {
			return 0, err
		}
		post.Content = strings.ReplaceAll(post.Content, "<qqbot-at-everyone />", "")
		if hasTicket {
			next := t.Seq + 1
			b.win.BumpTicket(t.MsgID, next)
			post.MsgID, post.MsgSeq = t.MsgID, next
		}
		if s2, e := b.post(ctx, scene, target, post); e == nil {
			return b.accept(scene, target, s2, post), nil
		}
		return 0, err

	case 40034100, 40034105: // proactive throttled / not authorised for this group
		b.caps.SetProactive(scene, target, false)
		return 0, fmt.Errorf("%w: %v", ErrNoReplyWindow, err)
	}
	return 0, err
}

// accept registers a successfully sent message.
func (b *Bot) accept(scene Scene, target string, sent *SentMessage, post ...*MessagePost) int64 {
	id := b.ids.PutMsg(sent.ID)
	b.rememberRoute(id, scene, target)
	b.rememberGroupIfAny(scene, target)
	if scene == SceneGroup {
		gid := b.ids.IID("group", target)
		var text, refIdx string
		if len(post) > 0 && post[0] != nil {
			text = post[0].Content
			if post[0].Markdown != nil && text == "" {
				text = post[0].Markdown.Content
			}
		}
		if sent.ExtInfo != nil {
			refIdx = sent.ExtInfo.RefIdx
		}
		b.rememberRecentMessage(gid, recentMsg{
			MID: id, OID: sent.ID, RefIdx: refIdx, AuthorOID: "bot", Author: b.Nick(),
			Text: rawText(text), At: time.Now(),
		})
	}
	return id
}

func isAPIError(err error) bool {
	_, ok := err.(*EmbeddedError)
	return ok
}

// post performs the HTTP call for one message.
func (b *Bot) post(ctx context.Context, scene Scene, target string, post *MessagePost) (*SentMessage, error) {
	var path string
	switch scene {
	case SceneGroup:
		path = "/v2/groups/" + target + "/messages"
	case SceneC2C:
		path = "/v2/users/" + target + "/messages"
	case SceneChannel:
		path = "/channels/" + target + "/messages"
	default:
		return nil, fmt.Errorf("%w: scene %s", ErrUnsupported, scene)
	}
	var out SentMessage
	if err := b.api.Do(ctx, "POST", path, post, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// buildChannelPost converts segments into the channel payload family.
//
// The channel API differs from group/C2C: no msg_type, a plain image URL, and
// content may coexist with markdown.
func (b *Bot) buildChannelPost(msg message.Message) (*ChannelPost, error) {
	post := &ChannelPost{}
	var content strings.Builder
	for _, seg := range msg {
		switch seg.Type {
		case "text":
			content.WriteString(escapeText(seg.Data["text"]))
		case "at":
			qq := seg.Data["qq"]
			if qq == "all" {
				content.WriteString("@everyone")
				continue
			}
			id, err := strconv.ParseInt(qq, 10, 64)
			if err != nil {
				continue
			}
			if oid, ok := b.ids.OID(id); ok {
				content.WriteString("<@!" + oid + ">") // channel keeps the legacy form
			}
		case "markdown":
			cm := &ChannelMarkdown{Content: seg.Data["content"]}
			if tid := seg.Data["template_id"]; tid != "" {
				cm.CustomTemplateID = tid
				var params []MarkdownParam
				if err := jsonUnmarshalString(seg.Data["params"], &params); err == nil {
					cm.Params = params
				}
			}
			if err := validateMarkdown(cm.Content, cm.CustomTemplateID); err != nil {
				return nil, err
			}
			post.Markdown = cm
		case "ark":
			var ark MessageArk
			if err := jsonUnmarshalString(seg.Data["data"], &ark); err == nil {
				post.Ark = &ark
			}
		case "embed":
			var emb MessageEmbed
			if err := jsonUnmarshalString(seg.Data["data"], &emb); err == nil {
				post.Embed = &emb
			}
		case "image":
			ref := seg.Data["file"]
			if ref == "" {
				ref = seg.Data["url"]
			}
			// The channel API takes a URL and mirrors it; there is no
			// file_info path, so local bytes cannot be used.
			if !strings.HasPrefix(ref, "http://") && !strings.HasPrefix(ref, "https://") {
				return nil, fmt.Errorf("%w: channel images must be a public URL, got %q", ErrUnsupported, ref)
			}
			post.Image = ref
		case "event_reply":
			post.EventID = seg.Data["id"]
		case "reply":
			id, err := strconv.ParseInt(seg.Data["id"], 10, 64)
			if err == nil {
				if oid, ok := b.ids.OID(id); ok {
					post.MessageReference = &MessageReference{MessageID: oid}
				}
			}
		default:
			return nil, fmt.Errorf("%w: channel segment %q", ErrUnsupported, seg.Type)
		}
	}
	post.Content = content.String()
	if post.Content == "" && post.Markdown == nil && post.Ark == nil && post.Embed == nil && post.Image == "" {
		return nil, fmt.Errorf("%w: empty channel message", ErrUnsupported)
	}
	return post, nil
}

// SendChannel sends to a guild channel, using the channel's own payload schema
// and the 5-minute passive window.
func (b *Bot) SendChannel(ctx context.Context, channelID string, msg message.Message) (string, error) {
	post, err := b.buildChannelPost(msg)
	if err != nil {
		return "", err
	}
	if t, ok := b.win.Next(b.selfID, SceneChannel, channelID); ok {
		post.MsgID = t.MsgID
		if post.MessageReference != nil && post.MessageReference.MessageID == t.MsgID {
			post.MessageReference = nil
		}
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := b.api.Do(ctx, "POST", "/channels/"+channelID+"/messages", post, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

// UploadByURL asks the platform to ingest a public URL.
func (b *Bot) UploadByURL(ctx context.Context, scene Scene, target, url string, fileType int) (string, error) {
	var path string
	switch scene {
	case SceneGroup:
		path = "/v2/groups/" + target + "/files"
	case SceneC2C:
		path = "/v2/users/" + target + "/files"
	default:
		return "", fmt.Errorf("%w: upload scene %s", ErrUnsupported, scene)
	}
	body := map[string]interface{}{"file_type": fileType, "url": url}
	var out struct {
		FileInfo string `json:"file_info"`
	}
	if err := b.api.Do(ctx, "POST", path, body, &out); err != nil {
		return "", err
	}
	if out.FileInfo == "" {
		return "", fmt.Errorf("upload returned empty file_info")
	}
	return out.FileInfo, nil
}
