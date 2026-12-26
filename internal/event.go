package nb

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wdvxdr1123/ZeroBot/message"
)

// handlePayload routes one gateway payload.
func (b *Bot) handlePayload(p *Payload) {
	b.noteEvent(p.Type)
	b.noteRawEvent(p.Type)
	// 网关重放同一个事件时直接跳过，避免插件被重复执行。
	// 注意：id 为空时不能去重——否则键退化成 "类型:"，10 分钟内同类事件
	// 只会处理第一条，其余全被当成重放丢掉。
	if p.ID != "" && b.eventSeen(p.Type+":"+p.ID) {
		b.log.Debugf("跳过重复事件 %s id=%s", p.Type, p.ID)
		return
	}
	switch p.Type {
	case "GROUP_AT_MESSAGE_CREATE", "GROUP_MESSAGE_CREATE":
		b.onGroupMessage(p, p.Type == "GROUP_AT_MESSAGE_CREATE")
	case "C2C_MESSAGE_CREATE":
		b.onC2CMessage(p)
	case "AT_MESSAGE_CREATE", "MESSAGE_CREATE":
		b.onGuildMessage(p)
	case "MESSAGE_DELETE", "PUBLIC_MESSAGE_DELETE":
		b.onGuildMessageDelete(p)
	case "GROUP_ADD_ROBOT":
		b.onGroupLifecycle(p, "group_increase")
	case "GROUP_DEL_ROBOT":
		b.onGroupLifecycle(p, "group_decrease")
	case "GROUP_MEMBER_ADD":
		b.onGroupMember(p, "group_increase")
	case "GROUP_MEMBER_REMOVE":
		b.onGroupMember(p, "group_decrease")
	case "GROUP_BOT_PROACTIVE_MSG_CHANGE":
		b.onProactiveChange(p)
	case "GROUP_BOT_RECV_SCOPE_CHANGE":
		b.onRecvScopeChange(p)
	case "GROUP_MEMBER_ROLE_CHANGE":
		b.onMemberRoleChange(p)
	case "GROUP_BOT_PERMISSION_CHANGE":
		b.onBotPermissionChange(p)
	case "GROUP_JOIN_REQUEST":
		b.onJoinRequest(p)
	case "GROUP_MSG_REJECT", "GROUP_MSG_RECEIVE":

		b.onRecvMsgToggle(p)
	case "FRIEND_ADD":
		b.onFriend(p, "friend_add")
	case "FRIEND_DEL":
		b.onFriend(p, "friend_recall")
	case "INTERACTION_CREATE":
		b.onInteraction(p)
	case "MESSAGE_AUDIT_PASS", "MESSAGE_AUDIT_REJECT":
		// No plugin-visible analogue; logged by the caller.
	default:
		// 没处理的类型按 WARNING 打出来：既可能是平台新增了事件（要适配），
		// 也可能是我们漏了某个分支——都值得被看见，不该静默丢弃。
		b.log.Warnf("未处理的事件类型 %s（payload 前 200 字节：%s）", p.Type, truncate(p.D, 200))
	}
}

func (b *Bot) decode(p *Payload, out interface{}) bool {
	if err := json.Unmarshal(p.D, out); err != nil {
		// The payload is included so a field-type drift (the platform changing
		// string→number, as it did for lifecycle timestamps) is diagnosable
		// without reproduction.
		b.log.Warnf("decode %s: %v (payload=%s)", p.Type, err, truncate(p.D, 300))
		return false
	}
	return true
}

func (b *Bot) onGroupMessage(p *Payload, atBot bool) {
	var ev MessageEvent
	if !b.decode(p, &ev) {
		return
	}
	// 官方群聊戳一戳以普通群消息事件下发：message_type=104 / nudge。
	// 只把"其他群友戳机器人"转成 notice/notify/poke；非机器人目标的戳一戳
	// 直接消费掉，不能落成空正文消息触发 chat 的 @ 回复。
	if ev.MessageType == 104 || ev.Nudge.Valid() {
		b.onGroupPoke(p, &ev, atBot)
		return
	}
	if ev.Author == nil {
		return
	}
	groupOID := ev.GroupOpenID
	userOID := ev.Author.MemberOpenID
	if userOID == "" {
		userOID = ev.Author.ID
	}
	gid := b.ids.IID("group", groupOID)
	b.rememberGroup(gid, groupOID)
	uid := b.ids.IID("member", userOID)
	mid := b.ids.PutMsg(ev.ID)
	b.rememberRoute(mid, SceneGroup, groupOID)

	// 收到全量模式事件就说明群主给这个机器人开了「接收所有消息」——
	// 这是普通机器人（无 bot_state 白名单）唯一可靠的确认方式。
	if !atBot {
		b.caps.SetRecvAll(SceneGroup, groupOID, true)
	}

	// 官方 20261117：每消息群内/私聊共用的上限是 5，特定开发者身份下可达 50；
	// 该身份没有接口可查（真机实测 bot_state 为 admin 时仍被服务端拒在第 6 条），
	// 所以本地只按官方上界 50 预留序号，真正的 5/50 判定以服务端 40034128 为准。
	// 群消息发送者的 openid：用于「群 msg_id → 私聊回复」的 user_openid 目标。
	// 群事件通常没有 user_openid 字段，真机实测 author.id 可直接作为 C2C user_openid。
	senderOID := ev.Author.UserOpenID
	if senderOID == "" {
		senderOID = ev.Author.ID
	}
	if senderOID == "" {
		senderOID = ev.Author.MemberOpenID
	}
	// 测试模式注入的事件没有真实 msg_id，不建票据；回复会退化为
	// 「最近一次事件」的 event_id 被动回复（INTERACTION_CREATE 支持）。
	if !strings.HasPrefix(ev.ID, "INJ_") {
		b.win.Touch(b.selfID, SceneGroup, groupOID, ev.ID, groupTicketLimit, groupPassiveTTL, senderOID)
	}

	segs := parseContent(ev.Content, func(oid string) int64 {
		if oid == "all" {
			return 0
		}
		return b.ids.IID("member", oid)
	})
	// GROUP_AT_MESSAGE_CREATE means "the bot was mentioned"; the kernel derives
	// IsToMe from an at-segment, so synthesize the one the platform stripped.
	if atBot {
		segs = append([]message.Segment{{Type: "at", Data: map[string]string{"qq": itoa64(b.selfID)}}}, segs...)
	}
	segs = append(segs, b.attachmentSegments(ev.Attachments)...)
	quoteExt := parseSceneExt(ev.MessageScene)
	refIdx := quoteExt["ref_msg_idx"]
	quoteText, quoteAuthor := "", ""
	quotedAtts := quotedAttachments(&ev)
	var quotedForwardNodes []ForwardNode
	if len(ev.MsgElements) > 0 {
		el, ok := findMsgElement(ev.MsgElements, refIdx)
		if !ok {
			el, ok = ev.MsgElements[0], true
		}
		if ok {
			if el.Author != nil {
				quoteAuthor = el.Author.MemberOpenID
				if quoteAuthor == "" {
					quoteAuthor = el.Author.ID
				}
			}
			// 只取匹配 ref 的这一个元素的正文；真实事件里 msg_elements 目前
			// 只有一个元素，但不要把所有元素都拼进来（并行/未来多元素扩展）。
			// 引用内容先去掉 <@openid>/<emoji:id> 标记，避免 openid 泄漏给插件。
			quoteText = rawText(el.Content)
			quotedForwardNodes = quotedForwardTranscript(quoteText)
		}
	}
	origType, hasOrigType := quotedOriginalType(&ev)
	// 结构化引用段：把引用索引/附件指纹/转发签名解析回可撤回的真实消息。
	// 追加在末尾，不影响 Message[0] 的指令匹配；紧接着再追加原有的
	// "[引用] 正文" 文本段，保证"引用摘要在最后"的既有可见约定不变。
	quoteSummary := ""
	quoteTextTruncated := false
	quoteTextLen := 0
	if ev.MessageType == 103 && quoteText != "" {
		quoteTextLen = len([]rune(quoteText))
		display, truncated := truncateQuoteText(quoteText, quoteSummaryTextLimit)
		quoteTextTruncated = truncated
		quoteSummary = "[引用] " + display + "\n"
	}
	if ev.MessageType == 103 || refIdx != "" || len(ev.MsgElements) > 0 {
		data := map[string]string{"resolved": "0"}
		addQuoteMeta := func(d map[string]string) {
			if hasOrigType {
				d["orig_type"] = strconv.Itoa(origType)
			}
			if quoteTextTruncated {
				d["text_truncated"] = "1"
				d["text_length"] = strconv.Itoa(quoteTextLen)
			}
			if len(quotedForwardNodes) > 0 {
				d["is_forward"] = "1"
				if raw, err := json.Marshal(quotedForwardNodes); err == nil {
					d["forward_nodes"] = string(raw)
				}
			}
		}
		addQuoteMeta(data)
		q := quoteQuery{RefIdx: refIdx, AuthorOID: quoteAuthor, Text: quoteText, Attachments: quotedAtts}
		if len(quotedForwardNodes) > 0 {
			q.ForwardSig = forwardNodesSignature(quotedForwardNodes)
		}
		if target, ok := b.resolveQuotedMessage(gid, q); ok {
			data = map[string]string{
				"resolved": "1",
				"id":       itoa64(target.MID),
				"msg_id":   target.OID,
				"author":   target.AuthorOID,
				"time":     strconv.FormatInt(target.At.Unix(), 10),
			}
			addQuoteMeta(data)
		}
		// 被引用消息的附件（文件/图片/视频/语音）单独放进 quoted 段与事件字段。
		// 平台在引用事件里会重新下发原附件 URL，即使机器人从未收到原消息事件；
		// 插件不用解析 raw_message 里的 CQ 码就能拿到可下载链接。
		if raw, err := json.Marshal(quotedAtts); err == nil && len(quotedAtts) > 0 {
			data["attachments"] = string(raw)
		}
		segs = append(segs, message.Segment{Type: "quoted", Data: data})
	}
	if quoteSummary != "" {
		segs = append(segs, message.Segment{Type: "text", Data: map[string]string{
			"text": quoteSummary, "quote_summary": "1",
		}})
	}
	// 记进最近消息索引，供之后被引用时反查真实消息 ID。
	b.rememberRecentMessage(gid, recentMsg{
		MID: mid, OID: ev.ID, RefIdx: quoteExt["msg_idx"],
		AuthorOID: userOID, Author: senderNickname(ev.Author.Username, ev.Author.MemberNickname),
		Text: rawText(ev.Content), At: time.Now(),
		OrigType:    ev.MessageType,
		Attachments: append([]Attachment(nil), ev.Attachments...),
		ForwardSig:  forwardSignatureFromMessage(ev.MessageType, ev.Content),
	})

	b.rememberPerson(gid, uid, ev.Author.Username, ev.Author.MemberNickname,
		roleOf(ev.Author.MemberRole), ev.Author.Avatar)
	// 被 @ 的人同样带 avatar，顺手记下来——插件拿 @ 段里的 uid 就能查到头像。
	for _, m := range ev.Mentions {
		oid := m.MemberOpenID
		if oid == "" {
			oid = m.ID
		}
		if oid == "" || oid == "all" {
			continue
		}
		b.rememberPerson(gid, b.ids.IID("member", oid), m.Username, m.MemberNickname,
			roleOf(m.MemberRole), m.Avatar)
	}

	m := map[string]interface{}{
		"post_type":          "message",
		"message_type":       "group",
		"sub_type":           "normal",
		"time":               ev.Timestamp.Unix(),
		"self_id":            b.selfID,
		"user_id":            uid,
		"group_id":           gid,
		"message_id":         mid,
		"attachments":        ev.Attachments,
		"quoted_attachments": quotedAtts,
		"raw_message":        buildRawMessage(&ev),
		"message":            segs,
		"orig_message_type":  ev.MessageType,
		"is_forward":         ev.MessageType == 102,
		"sender": map[string]interface{}{
			"user_id":  uid,
			"nickname": senderNickname(ev.Author.Username, ev.Author.MemberNickname),
			"role":     roleOf(ev.Author.MemberRole),
			// card 之前恒为空，导致 ctx.CardOrNickName() 只能拿到 QQ 昵称，
			// 而群里看到的其实是群名片 —— 两者不一致时用户会以为"读错人了"。
			"card":   ev.Author.MemberNickname,
			"avatar": b.AvatarOf(uid),
		},
	}
	if !atBot {
		m["sub_type"] = "normal"
	}
	if ev.ParallelMessage != nil {
		m["parallel_message"] = ev.ParallelMessage
	}
	if ev.MessageType == 102 {
		if nodes := parseForwardTranscript(ev.Content); len(nodes) > 0 {
			m["forward_nodes"] = nodes
		}
	}
	b.emit(m, p)
}

// groupTicketLimit 是按平台上界预留的每消息被动回复序号上限（真正 5/50 以平台判定为准）。
const groupTicketLimit = 50

// onGroupPoke 处理官方群聊戳一戳（message_type=104 / nudge）。
//
// 只接受"其他群友戳机器人"：
//   - 目标必须是机器人：to.is_you == true；GROUP_AT_MESSAGE_CREATE 下若平台未带
//     is_you，则按该事件类型只会因机器人被选中而下发，视为目标为机器人；
//   - 自己戳自己（from.id == to.id / from.is_you == true）忽略；
//   - 其他群友戳别人（to.is_you == false）忽略，也不能走普通消息事件。
//
// 符合条件的转成 OneBot 风格 notice/notify/poke 事件，target_id=selfID 使
// ZeroBot 的 zero.OnlyToMe 成立，供 chat 插件恢复"戳一戳BOT"反应。
//
// 注意：戳一戳事件自带的 id 可作为 msg_id 被动回复，但实测（2026-12-26）平台会
// 自动在被动回复前面加上戳人者 @；因此这里为票据打上 PreferProactive 标记，普通
// 发送通道（ctx.SendChain / SendGroupMessage）会优先发主动消息避免多余 @，群未允许
// 主动消息 / 主动发送失败时再生效为被动兜底，保证该功能不依赖主动消息也能回复。
func (b *Bot) onGroupPoke(p *Payload, ev *MessageEvent, atBot bool) {
	if ev.GroupOpenID == "" {
		return
	}
	n := ev.Nudge
	if n == nil {
		n = &NudgeInfo{}
	}
	from := n.From
	fromID := from.OpenID()
	// 兼容事件只有 author 没有 nudge.from 的情况（部分字段缺失时的兜底）。
	if fromID == "" && ev.Author != nil {
		fromID = ev.Author.MemberOpenID
		if fromID == "" {
			fromID = ev.Author.ID
		}
	}
	to := n.To
	toID := to.OpenID()
	// 目标判定：显式 is_you 优先；GROUP_AT_MESSAGE_CREATE 缺省 is_you 时按事件语义视为目标为机器人。
	targetsBot := false
	if to != nil && to.IsYou != nil {
		targetsBot = *to.IsYou
	} else if atBot {
		targetsBot = true
	}
	fromIsYou := from != nil && from.IsYou != nil && *from.IsYou
	fromIsBot := from != nil && from.Bot
	selfPoke := fromID != "" && toID != "" && fromID == toID
	if !targetsBot || fromID == "" || fromIsYou || fromIsBot || selfPoke {
		b.log.Debugf("[poke] 忽略非群友戳机器人：group=%s from=%s to=%s targetsBot=%v selfPoke=%v",
			ev.GroupOpenID, fromID, toID, targetsBot, selfPoke)
		return
	}

	gid := b.ids.IID("group", ev.GroupOpenID)
	b.rememberGroup(gid, ev.GroupOpenID)
	uid := b.ids.IID("member", fromID)

	// 记录昵称/头像（优先 nudge 字段，其次事件 author）。
	username, card, role, avatar := "", "", "member", ""
	if ev.Author != nil {
		username, card, role, avatar = ev.Author.Username, ev.Author.MemberNickname, roleOf(ev.Author.MemberRole), ev.Author.Avatar
	}
	if from != nil {
		if from.Username != "" {
			username = from.Username
		}
		if from.MemberNickname != "" {
			card = from.MemberNickname
		}
	}
	b.rememberPerson(gid, uid, username, card, role, avatar)
	// 建立被动票据作为兜底：这张票据带 PreferProactive 标记，普通发送通道
	// （ctx.SendChain / SendGroupMessage）会优先走主动文本（避免平台自动 @），
	// 群未允许主动消息或主动发送失败时再自动回退用这张票据被动回复。
	// 事件里带内部 message_id，插件用标准的 message.Reply(ctx.Event.MessageID)
	// 即可把回复精确绑定到这张票据（避免并发普通消息抢占最新票据）。
	var mid int64
	if !strings.HasPrefix(ev.ID, "INJ_") && ev.ID != "" {
		mid = b.ids.PutMsg(ev.ID)
		if t := b.win.Touch(b.selfID, SceneGroup, ev.GroupOpenID, ev.ID, groupTicketLimit, groupPassiveTTL, fromID); t != nil {
			t.PreferProactive = true
		}
	}
	b.log.Infof("收到群戳一戳：group=%s from=%s target=self", ev.GroupOpenID, fromID)
	payload := map[string]interface{}{
		"post_type":   "notice",
		"notice_type": "notify",
		"sub_type":    "poke",
		"time":        ev.Timestamp.Unix(),
		"self_id":     b.selfID,
		"user_id":     uid,
		"group_id":    gid,
		"target_id":   b.selfID,
		"operator_id": uid,
	}
	if mid != 0 {
		payload["message_id"] = mid
	}
	b.emit(payload, p)
}

func (b *Bot) onC2CMessage(p *Payload) {
	var ev MessageEvent
	if !b.decode(p, &ev) {
		return
	}
	// 戳一戳只适配群聊（官方只向机器人下发其他群友戳机器人的事件）；
	// 单聊若出现 message_type=104/nudge 也不当作普通空正文消息处理。
	if ev.MessageType == 104 || ev.Nudge.Valid() {
		b.log.Debugf("[poke] 忽略单聊戳一戳事件")
		return
	}
	if ev.Author == nil {
		return
	}
	userOID := ev.Author.UserOpenID
	if userOID == "" {
		userOID = ev.Author.ID
	}
	uid := b.ids.IID("user", userOID)
	b.rememberUserOpenID(uid, userOID)
	mid := b.ids.PutMsg(ev.ID)
	b.rememberRoute(mid, SceneC2C, userOID)
	// C2C: 4 replies within 60 minutes.
	b.win.Touch(b.selfID, SceneC2C, userOID, ev.ID, 4, c2cPassiveTTL, userOID)

	segs := parseContent(ev.Content, func(oid string) int64 {
		if oid == "all" {
			return 0
		}
		return b.ids.IID("user", oid)
	})
	segs = append(segs, b.attachmentSegments(ev.Attachments)...)
	// C2C 引用与群聊同构（真实抓包 2026-12-26）：message_type=103、msg_elements
	// 携带被引用正文/附件、message_scene.ref_msg_idx 指向原消息。
	quoteExt := parseSceneExt(ev.MessageScene)
	refIdx := quoteExt["ref_msg_idx"]
	quotedAtts := quotedAttachments(&ev)
	quoteText, quoteAuthor := "", ""
	var quotedForwardNodes []ForwardNode
	if len(ev.MsgElements) > 0 {
		el, ok := findMsgElement(ev.MsgElements, refIdx)
		if !ok {
			el, ok = ev.MsgElements[0], true
		}
		if ok {
			if el.Author != nil {
				quoteAuthor = el.Author.MemberOpenID
				if quoteAuthor == "" {
					quoteAuthor = el.Author.ID
				}
				if quoteAuthor == "" {
					quoteAuthor = el.Author.UserOpenID
				}
			}
			quoteText = rawText(el.Content)
			quotedForwardNodes = quotedForwardTranscript(quoteText)
		}
	}
	origType, hasOrigType := quotedOriginalType(&ev)
	quoteTextTruncated := false
	quoteTextLen := 0
	quoteSummary := ""
	if ev.MessageType == 103 && quoteText != "" {
		quoteTextLen = len([]rune(quoteText))
		display, truncated := truncateQuoteText(quoteText, quoteSummaryTextLimit)
		quoteTextTruncated = truncated
		quoteSummary = "[引用] " + display + "\n"
	}
	if ev.MessageType == 103 || refIdx != "" || len(ev.MsgElements) > 0 {
		data := map[string]string{"resolved": "0"}
		addQuoteMeta := func(d map[string]string) {
			if hasOrigType {
				d["orig_type"] = strconv.Itoa(origType)
			}
			if quoteTextTruncated {
				d["text_truncated"] = "1"
				d["text_length"] = strconv.Itoa(quoteTextLen)
			}
			if len(quotedForwardNodes) > 0 {
				d["is_forward"] = "1"
				if raw, err := json.Marshal(quotedForwardNodes); err == nil {
					d["forward_nodes"] = string(raw)
				}
			}
		}
		addQuoteMeta(data)
		q := quoteQuery{RefIdx: refIdx, AuthorOID: quoteAuthor, Text: quoteText, Attachments: quotedAtts}
		if len(quotedForwardNodes) > 0 {
			q.ForwardSig = forwardNodesSignature(quotedForwardNodes)
		}
		if target, ok := b.resolveQuotedMessage(c2cRecentKey(uid), q); ok {
			data = map[string]string{
				"resolved": "1",
				"id":       itoa64(target.MID),
				"msg_id":   target.OID,
				"author":   target.AuthorOID,
				"time":     strconv.FormatInt(target.At.Unix(), 10),
			}
			addQuoteMeta(data)
		}
		if raw, err := json.Marshal(quotedAtts); err == nil && len(quotedAtts) > 0 {
			data["attachments"] = string(raw)
		}
		segs = append(segs, message.Segment{Type: "quoted", Data: data})
	}
	if quoteSummary != "" {
		segs = append(segs, message.Segment{Type: "text", Data: map[string]string{
			"text": quoteSummary, "quote_summary": "1",
		}})
	}
	b.rememberRecentMessage(c2cRecentKey(uid), recentMsg{
		MID: mid, OID: ev.ID, RefIdx: quoteExt["msg_idx"],
		AuthorOID: userOID, Author: senderNickname(ev.Author.Username, ev.Author.MemberNickname),
		Text: rawText(ev.Content), At: time.Now(),
		OrigType: ev.MessageType, Attachments: append([]Attachment(nil), ev.Attachments...),
		ForwardSig: forwardSignatureFromMessage(ev.MessageType, ev.Content),
	})
	b.rememberPerson(0, uid, ev.Author.Username, "", "", ev.Author.Avatar)
	for _, m := range ev.Mentions {
		oid := m.UserOpenID
		if oid == "" {
			oid = m.ID
		}
		if oid == "" || oid == "all" {
			continue
		}
		b.rememberPerson(0, b.ids.IID("user", oid), m.Username, "", "", m.Avatar)
	}

	var c2cForwardNodes []ForwardNode
	if ev.MessageType == 102 {
		c2cForwardNodes = parseForwardTranscript(ev.Content)
	}
	b.emit(map[string]interface{}{
		"post_type":          "message",
		"message_type":       "private",
		"sub_type":           "friend",
		"time":               ev.Timestamp.Unix(),
		"self_id":            b.selfID,
		"user_id":            uid,
		"group_id":           int64(0),
		"message_id":         mid,
		"attachments":        ev.Attachments,
		"quoted_attachments": quotedAtts,
		"raw_message":        buildRawMessage(&ev),
		"message":            segs,
		"orig_message_type":  ev.MessageType,
		"is_forward":         ev.MessageType == 102,
		"parallel_message":   ev.ParallelMessage,
		"forward_nodes":      c2cForwardNodes,
		"sender": map[string]interface{}{
			"user_id":  uid,
			"nickname": senderNickname(ev.Author.Username, ev.Author.MemberNickname),
			"card":     ev.Author.MemberNickname,
			"avatar":   b.AvatarOf(uid),
		},
	}, p)
}

func (b *Bot) onGuildMessage(p *Payload) {
	var ev MessageEvent
	if !b.decode(p, &ev) {
		return
	}
	author := ev.Author
	if author == nil && ev.Member != nil {
		author = ev.Member.User
	}
	if author == nil {
		return
	}
	// Channel passive replies are valid for 5 minutes (no per-message count cap).
	b.win.Touch(b.selfID, SceneChannel, ev.ChannelID, ev.ID, 1<<30, channelPassiveTTL)

	// Guild keeps raw strings: ZeroBot derives virtual ids by itself.
	segs := parseContent(ev.Content, func(oid string) int64 { return 0 })
	segs = append(segs, b.attachmentSegments(ev.Attachments)...)

	b.emit(map[string]interface{}{
		"post_type":    "message",
		"message_type": "guild",
		"sub_type":     "channel",
		"time":         ev.Timestamp.Unix(),
		"self_id":      b.selfID,
		"guild_id":     ev.GuildID,
		"channel_id":   ev.ChannelID,
		"user_id":      int64(0),
		"message_id":   ev.ID,
		"attachments":  ev.Attachments,
		"raw_message":  rawText(ev.Content),
		"message":      segs,
		"sender": map[string]interface{}{
			"user_id":  int64(0),
			"nickname": author.Username,
			"tiny_id":  author.ID,
		},
		"tiny_id": author.ID,
	}, p)
}

func (b *Bot) onGuildMessageDelete(p *Payload) {
	var ev struct {
		Message struct {
			ID        string `json:"id"`
			GuildID   string `json:"guild_id"`
			ChannelID string `json:"channel_id"`
		} `json:"message"`
		OpUser *User `json:"op_user"`
	}
	if !b.decode(p, &ev) {
		return
	}
	var op int64
	if ev.OpUser != nil {
		op = b.ids.IID("guild_user", ev.OpUser.ID)
	}
	b.emit(map[string]interface{}{
		"post_type":   "notice",
		"notice_type": "guild_message_delete",
		"time":        nowMillis() / 1000,
		"self_id":     b.selfID,
		"guild_id":    ev.Message.GuildID,
		"channel_id":  ev.Message.ChannelID,
		"message_id":  ev.Message.ID,
		"operator_id": op,
	}, p)
}

func (b *Bot) onGroupLifecycle(p *Payload, notice string) {
	var ev struct {
		GroupOpenID      string    `json:"group_openid"`
		UnionGroupOpenID string    `json:"union_group_openid"`
		OpMemberOpenID   string    `json:"op_member_openid"`
		Timestamp        EventTime `json:"timestamp"` // integer Unix seconds
	}
	if !b.decode(p, &ev) {
		return
	}
	gid := b.ids.IID("group", ev.GroupOpenID)
	b.rememberGroup(gid, ev.GroupOpenID)
	var uid int64
	if ev.OpMemberOpenID != "" {
		uid = b.ids.IID("member", ev.OpMemberOpenID)
	}
	b.emit(map[string]interface{}{
		"post_type":          "notice",
		"notice_type":        notice,
		"time":               ev.Timestamp.Unix(),
		"self_id":            b.selfID,
		"group_id":           gid,
		"union_group_openid": ev.UnionGroupOpenID,
		"user_id":            uid,
		"operator_id":        uid,
	}, p)
}

// onGroupMember handles GROUP_MEMBER_ADD / GROUP_MEMBER_REMOVE (2026-09).
//
// Body: {timestamp:int, group_openid:string, member_openid:string}
func (b *Bot) onGroupMember(p *Payload, notice string) {
	var ev struct {
		GroupOpenID      string    `json:"group_openid"`
		UnionGroupOpenID string    `json:"union_group_openid"`
		MemberOpenID     string    `json:"member_openid"`
		Timestamp        EventTime `json:"timestamp"`
	}
	if !b.decode(p, &ev) {
		return
	}
	gid := b.ids.IID("group", ev.GroupOpenID)
	b.rememberGroup(gid, ev.GroupOpenID)
	b.rememberEvent(gid, p.ID, p.Type)
	uid := b.ids.IID("member", ev.MemberOpenID)
	b.log.Infof("群成员变动事件 %s：group=%s member=%s", notice, ev.GroupOpenID, ev.MemberOpenID)
	b.emit(map[string]interface{}{
		"post_type":          "notice",
		"notice_type":        notice,
		"time":               ev.Timestamp.Unix(),
		"self_id":            b.selfID,
		"group_id":           gid,
		"union_group_openid": ev.UnionGroupOpenID,
		"user_id":            uid,
		"operator_id":        uid,
	}, p)
}

// onJoinRequest handles GROUP_JOIN_REQUEST, the event that pairs with
// Bot.ApproveJoin. Emitted as a standard OneBot request so plugins can use
// zero.OnRequest.
func (b *Bot) onJoinRequest(p *Payload) {
	var ev struct {
		GroupOpenID      string `json:"group_openid"`
		UnionGroupOpenID string `json:"union_group_openid"`
		JoinRequestID    string `json:"join_request_id"`
		RiskTips         string `json:"risk_tips"`
		MemberOpenID     string `json:"member_openid"`
		UnionOpenID      string `json:"union_openid"`
		Username         string `json:"username"`
		ApplyAt          string `json:"apply_at"` // RFC3339
		ApplySource      string `json:"apply_source"`
		InvitedBy        string `json:"invited_by"`
		Bot              bool   `json:"bot"`
		VerifyInfo       struct {
			Method    string `json:"method"`
			VerifyMsg string `json:"verify_message"`
		} `json:"verify_info"`
	}
	if !b.decode(p, &ev) {
		return
	}
	gid := b.ids.IID("group", ev.GroupOpenID)
	b.rememberGroup(gid, ev.GroupOpenID)
	uid := b.ids.IID("member", ev.MemberOpenID)
	// 入群申请事件自带申请人昵称，而且是"还没说过话"的阶段唯一能拿到的昵称来源，
	// 先存进缓存，之后欢迎语/告别辞里的 {nickname} 就有值了。
	if ev.Username != "" {
		b.rememberPerson(gid, uid, ev.Username, "", "", "")
	}
	comment := ev.VerifyInfo.VerifyMsg
	if comment == "" {
		comment = ev.Username
	}
	b.emit(map[string]interface{}{
		"post_type":          "request",
		"request_type":       "group",
		"time":               parseTS(ev.ApplyAt),
		"self_id":            b.selfID,
		"group_id":           gid,
		"user_id":            uid,
		"flag":               ev.JoinRequestID,
		"comment":            comment,
		"sub_type":           "add",
		"username":           ev.Username,
		"apply_source":       ev.ApplySource,
		"invited_by":         ev.InvitedBy,
		"risk_tips":          ev.RiskTips,
		"union_openid":       ev.UnionOpenID,
		"union_group_openid": ev.UnionGroupOpenID,
		"is_bot":             ev.Bot,
	}, p)
}

// onRecvMsgToggle tracks the group owner's "receive all messages" switch.
//
// 语义经过交叉验证后确认是「消息接收设置」，不是「主动消息授权」：
//   - 官方 wiki 页面标题：群聊消息接收开启 / 关闭
//   - Kokkoro（真实在用的官方框架）实测表：GROUP_MSG_RECEIVE =「群消息接收设置被开启」，
//     并记录「切换私聊主动消息权限时收到的是 INTERACTION_CREATE」——即授权类变更走
//     INTERACTION_CREATE，不走这一对事件
//   - 官方 SDK botpy 里的注释「群聊接受机器人主动消息」在 *_MSG_RECEIVE 更名为
//     recv_msg_setting 之后没有同步，属于过时描述
//
// 所以这里只更新"能不能看到全部消息"，主动消息授权仍以 bot_state.allow_proactive_msg
// 和发送失败（40034100/40034105）为准。
func (b *Bot) onRecvMsgToggle(p *Payload) {
	var ev struct {
		GroupOpenID string    `json:"group_openid"`
		Timestamp   EventTime `json:"timestamp"`
	}
	if !b.decode(p, &ev) {
		return
	}
	all := p.Type == "GROUP_MSG_RECEIVE"
	b.caps.SetRecvAll(SceneGroup, ev.GroupOpenID, all)
	b.log.Infof("group %s receive-all-messages -> %v", ev.GroupOpenID, all)
	t := ev.Timestamp.Unix()
	if t == 0 {
		t = time.Now().Unix()
	}
	b.emit(map[string]interface{}{
		"post_type":   "notice",
		"notice_type": "group_msg_toggle",
		"time":        t,
		"self_id":     b.selfID,
		"group_id":    b.ids.IID("group", ev.GroupOpenID),
		"enable":      all,
		"recv_all":    all,
	}, p)
}

func (b *Bot) onFriend(p *Payload, notice string) {
	var ev struct {
		OpenID    string    `json:"openid"`
		Timestamp EventTime `json:"timestamp"`
	}
	if !b.decode(p, &ev) {
		return
	}
	b.emit(map[string]interface{}{
		"post_type":   "notice",
		"notice_type": notice,
		"time":        ev.Timestamp.Unix(),
		"self_id":     b.selfID,
		"user_id":     b.ids.IID("user", ev.OpenID),
	}, p)
}

// onProactiveChange 处理 GROUP_BOT_PROACTIVE_MSG_CHANGE（2026-12-11 新增）。
func (b *Bot) onProactiveChange(p *Payload) {
	var ev struct {
		GroupOpenID string `json:"group_openid"`
		Allow       bool   `json:"allow_proactive_msg"`
		Previous    bool   `json:"previous_allow_proactive_msg"`
		OpMember    string `json:"op_member_openid"`
	}
	if !b.decode(p, &ev) || ev.GroupOpenID == "" {
		return
	}
	b.caps.SetProactive(SceneGroup, ev.GroupOpenID, ev.Allow)
	gid := b.ids.IID("group", ev.GroupOpenID)
	b.rememberGroup(gid, ev.GroupOpenID)
	b.log.Infof("[caps] 群 %d 主动消息开关：%v → %v（操作者 %s）", gid, ev.Previous, ev.Allow, ev.OpMember)
}

// onRecvScopeChange 处理 GROUP_BOT_RECV_SCOPE_CHANGE（2026-12-11 新增）。
func (b *Bot) onRecvScopeChange(p *Payload) {
	var ev struct {
		GroupOpenID string `json:"group_openid"`
		Setting     string `json:"recv_msg_setting"`
		Previous    string `json:"previous_recv_msg_setting"`
		OpMember    string `json:"op_member_openid"`
	}
	if !b.decode(p, &ev) || ev.GroupOpenID == "" {
		return
	}
	b.caps.SetRecvScope(SceneGroup, ev.GroupOpenID, ev.Setting)
	gid := b.ids.IID("group", ev.GroupOpenID)
	b.rememberGroup(gid, ev.GroupOpenID)
	b.log.Infof("[caps] 群 %d 接收范围：%s → %s（操作者 %s）", gid, ev.Previous, ev.Setting, ev.OpMember)
}

// onMemberRoleChange 处理 GROUP_MEMBER_ROLE_CHANGE（2026-12-11 新增）。
// 官方文档：这是机器人在群内角色变化，被设为管理员时附带管理员权限快照。
func (b *Bot) onMemberRoleChange(p *Payload) {
	var ev struct {
		GroupOpenID      string              `json:"group_openid"`
		MemberOpenID     string              `json:"member_openid"`
		OpMemberOpenID   string              `json:"op_member_openid"`
		MemberRole       string              `json:"member_role"`
		PreviousRole     string              `json:"previous_member_role"`
		AdminPermissions []BotPermissionItem `json:"admin_permissions"`
	}
	if !b.decode(p, &ev) || ev.GroupOpenID == "" {
		return
	}
	gid := b.ids.IID("group", ev.GroupOpenID)
	b.rememberGroup(gid, ev.GroupOpenID)
	role := roleOf(ev.MemberRole)
	admin := role == "admin" || role == "owner"
	b.caps.SetBotAdmin(SceneGroup, ev.GroupOpenID, admin)
	if len(ev.AdminPermissions) > 0 {
		b.caps.SetAdminPermissions(SceneGroup, ev.GroupOpenID, ev.AdminPermissions)
	} else if !admin {
		b.caps.ClearAdminPermissions(SceneGroup, ev.GroupOpenID)
	}
	b.log.Infof("[caps] 群 %d 机器人角色：%s → %s（权限项 %d 条）", gid, ev.PreviousRole, ev.MemberRole, len(ev.AdminPermissions))
}

// onBotPermissionChange 处理 GROUP_BOT_PERMISSION_CHANGE（2026-12-11 新增）。
func (b *Bot) onBotPermissionChange(p *Payload) {
	var ev struct {
		GroupOpenID string                `json:"group_openid"`
		Changes     []BotPermissionChange `json:"changes"`
		OpMember    string                `json:"op_member_openid"`
	}
	if !b.decode(p, &ev) || ev.GroupOpenID == "" {
		return
	}
	for _, c := range ev.Changes {
		if c.Permission != "" {
			b.caps.SetAdminPermission(SceneGroup, ev.GroupOpenID, c.Permission, c.Enabled)
		}
	}
	gid := b.ids.IID("group", ev.GroupOpenID)
	b.rememberGroup(gid, ev.GroupOpenID)
	b.log.Infof("[caps] 群 %d 管理员权限变更 %d 项（操作者 %s）", gid, len(ev.Changes), ev.OpMember)
}

func (b *Bot) onInteraction(p *Payload) {
	var ev struct {
		ID          string `json:"id"`
		ChatType    int    `json:"chat_type"`
		GroupOpenID string `json:"group_openid"`
		// 群聊场景只带 group_member_openid，单聊场景才带 user_openid。
		// 之前只读 user_openid，导致群里的回调 user_id 恒为 0。
		GroupMemberOpenID string `json:"group_member_openid"`
		UserOpenID        string `json:"user_openid"`
		Data              struct {
			Resolved struct {
				ButtonData string `json:"button_data"`
				ButtonID   string `json:"button_id"`
			} `json:"resolved"`
		} `json:"data"`
	}
	if !b.decode(p, &ev) {
		return
	}
	gid := b.ids.IID("group", ev.GroupOpenID)
	if ev.GroupOpenID != "" {
		b.rememberGroup(gid, ev.GroupOpenID)
	}
	// 群聊用 member 身份的 openid（与 GROUP_MEMBER_ADD / 入群申请保持同一个 IID），
	// 单聊才用 user 身份。
	var uid int64
	if ev.GroupMemberOpenID != "" {
		uid = b.ids.IID("member", ev.GroupMemberOpenID)
	} else if ev.UserOpenID != "" {
		uid = b.ids.IID("user", ev.UserOpenID)
	}

	// 记下最近一次的 interaction_id，供插件按需再回应明确结果。
	b.rememberEvent(gid, p.ID, p.Type)
	b.imu.Lock()
	b.interactions[gid] = ev.ID
	b.ihits[gid] = InteractionHit{
		ID: ev.ID, EventID: p.ID,
		ButtonID: ev.Data.Resolved.ButtonID, Data: ev.Data.Resolved.ButtonData,
		GID: gid, UID: uid, At: time.Now(),
	}
	b.imu.Unlock()

	// 自动回应 code=0：按钮回调只要收到就必须回应，否则客户端一直 loading
	// 直到超时。插件若想给出"无权限/操作频繁"之类的结果，可以再调
	// Bot.RespondInteraction（那里做了去重，第二次不会真的发请求）。
	//
	// 只有 type=11（消息按钮）/ 12（快捷菜单）需要回应；其它类型（消息反馈、
	// 清空会话、授权）调了也不会报错，但平台不需要，这里跳过。
	if typ, ok := interactionTypeOf(p); ok && (typ == 11 || typ == 12) {
		ackInfo := InteractionAckInfo{
			SelfID: b.selfID, GroupID: gid, UserID: uid,
			GroupOpenID: ev.GroupOpenID,
			ButtonID:    ev.Data.Resolved.ButtonID, Data: ev.Data.Resolved.ButtonData,
		}
		if ev.GroupMemberOpenID != "" {
			ackInfo.UserOpenID = ev.GroupMemberOpenID
		} else {
			ackInfo.UserOpenID = ev.UserOpenID
		}
		if code, handled := interactionAckDecision(ackInfo); handled {
			// 插件在 emit 前已同步给出非默认 ACK code（例如无权限 code=4）：
			// 由基座直接发送该 code，不再安排下面的自动 code=0。
			go func(id string, ackCode int) {
				cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := b.RespondInteraction(cctx, id, ackCode); err != nil {
					b.log.Warnf("interaction %s custom ack(%d): %v", id, ackCode, err)
				}
			}(ev.ID, code)
		} else {
			go func(id string) {
				// 让出一小段时间：插件若想回"无权限/操作频繁"，通常会在事件分发后
				// 立刻调用 RespondInteraction；谁先 claim 谁发请求，避免两边抢。
				time.Sleep(120 * time.Millisecond)
				cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := b.RespondInteraction(cctx, id, InteractionOK); err != nil {
					b.log.Warnf("interaction %s ack: %v", id, err)
				}
			}(ev.ID)
		}
	}

	b.emit(map[string]interface{}{
		"post_type":      "notice",
		"notice_type":    "interaction",
		"time":           nowMillis() / 1000,
		"self_id":        b.selfID,
		"group_id":       gid,
		"user_id":        uid,
		"event_id":       ev.ID,
		"outer_event_id": p.ID,
		"data":           ev.Data.Resolved.ButtonData,
		"button_id":      ev.Data.Resolved.ButtonID,
	}, p)
}

// emit marshals the synthetic OneBot event and hands it to the driver.
func (b *Bot) emit(m map[string]interface{}, p *Payload) {
	raw, err := json.Marshal(m)
	if err != nil {
		b.log.Errorf("marshal event: %v", err)
		return
	}
	b.log.Debugf("-> %s", raw)
	if b.hook != nil {
		b.hook(raw)
	}
	// Never block the gateway loop on a full queue: if the kernel is stuck, a
	// permanent block here would freeze reads and kill the reconnect watchdog.
	select {
	case b.events <- raw:
	case <-b.done:
	case <-time.After(5 * time.Second):
		b.log.Warnf("event queue full, dropping %s", m["post_type"])
	}
}

// buildRawMessage 生成 raw_message：**严格按 content 的原始顺序**。
//
// 之前是把所有 at 拼到末尾——at 在句首的消息会被记成"文本[CQ:at]"，与事实不符。
// 这里直接扫描 content：文本原样、`<@openid>` 就地换成 [CQ:at,...]、
// `<emoji:id>` 就地换成 [CQ:face,...]；附件在 content 里没有位置信息，
// 按平台给出的顺序追加到末尾；引用块单独追加在最后。
func buildRawMessage(ev *MessageEvent) string {
	var b strings.Builder
	content := ev.Content
	for i := 0; i < len(content); {
		if strings.HasPrefix(content[i:], "<@") {
			if end := strings.IndexByte(content[i:], '>'); end > 0 {
				inner := strings.TrimPrefix(content[i+2:i+end], "!")
				if inner == "all" {
					b.WriteString("[CQ:at,qq=all]")
				} else {
					b.WriteString("[CQ:at,qq=" + inner + "]")
				}
				i += end + 1
				continue
			}
		}
		if strings.HasPrefix(content[i:], "<emoji:") {
			if end := strings.IndexByte(content[i:], '>'); end > 0 {
				b.WriteString("[CQ:face,id=" + content[i+7:i+end] + "]")
				i += end + 1
				continue
			}
		}
		b.WriteByte(content[i])
		i++
	}
	for _, a := range ev.Attachments {
		b.WriteString(attachmentCQ(a))
	}
	if q := quoteSummary(ev); q != "" {
		b.WriteString(q)
	}
	return strings.TrimSpace(b.String())
}

// attachmentCQ 把一个附件渲染成 CQ 码（与上游 ZeroBot 日志风格一致）。
func attachmentCQ(a Attachment) string {
	name := a.Filename
	switch {
	case strings.HasPrefix(a.ContentType, "image/"):
		if name == "" {
			name = "image"
		}
		return "[CQ:image,file=" + name + ",url=" + a.URL + "]"
	case a.ContentType == "voice":
		u := a.VoiceWavURL
		if u == "" {
			u = a.URL
		}
		return "[CQ:record,file=" + u + "]"
	case strings.HasPrefix(a.ContentType, "video/"):
		return "[CQ:video,file=" + a.URL + "]"
	case a.ContentType == "file":
		if name == "" {
			name = "file"
		}
		return "[CQ:file,name=" + name + ",url=" + a.URL + "]"
	}
	if a.URL != "" {
		return "[CQ:attachment,type=" + a.ContentType + ",url=" + a.URL + "]"
	}
	return ""
}

// quoteSummary 把引用消息渲染成一段可读摘要，尽量把平台给到的信息都记下来：
//
//	[引用 ref=REFIDX_xxx idx=REFIDX_yyy from=昵称(openid) : 正文 附件…]
//
// 依据实测（第三方真实抓包）：引用正文在 msg_elements 里、用 message_scene.ext
// 的 ref_msg_idx 去匹配；可能只有 ref_msg_idx 没有正文，也可能带 author/attachments。
func quoteSummary(ev *MessageEvent) string {
	ext := parseSceneExt(ev.MessageScene)
	ref := ext["ref_msg_idx"]
	if ref == "" && len(ev.MsgElements) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[引用")
	if ref != "" {
		b.WriteString(" ref=" + ref)
	}
	if idx := ext["msg_idx"]; idx != "" {
		b.WriteString(" idx=" + idx)
	}
	el, ok := findMsgElement(ev.MsgElements, ref)
	if !ok && len(ev.MsgElements) > 0 {
		el, ok = ev.MsgElements[0], true // 没匹配到时退回第一个元素，总比丢掉好
	}
	if !ok {
		b.WriteString("（未携带被引用内容）")
		if ext["auth_token"] != "" {
			b.WriteString(" auth_token=有")
		}
		b.WriteString("]")
		return b.String()
	}
	if el.Author != nil {
		name := el.Author.MemberNickname
		if name == "" {
			name = el.Author.Username
		}
		oid := el.Author.MemberOpenID
		if oid == "" {
			oid = el.Author.ID
		}
		if name != "" || oid != "" {
			b.WriteString(" from=" + name)
			if oid != "" {
				b.WriteString("(" + oid + ")")
			}
		}
	}
	if orig, ok := quotedOriginalType(ev); ok {
		// parallel_message preserves the target's original type; msg_elements[]
		// often reports the wrapper type 103 instead.
		fmt.Fprintf(&b, " type=%d", orig)
	} else if el.MessageType != 0 {
		fmt.Fprintf(&b, " type=%d", el.MessageType)
	}
	// mention_and_context pushes a recent merged-forward card in msg_elements
	// without parallel_message; still mark the transcript as forward in logs.
	if len(quotedForwardTranscript(rawText(el.Content))) > 0 {
		b.WriteString(" forward=1")
	}
	if txt := rawText(el.Content); txt != "" {
		txt, _ = truncateQuoteText(txt, quoteRawTextLimit)
		b.WriteString(" : " + txt)
	}
	for _, a := range elementAttachments(el) {
		b.WriteString(" " + attachmentCQ(a))
	}
	// 嵌套元素（引用套引用/合并转发）：只记层数与文本，避免日志爆炸
	if n := countElements(el.MsgElements); n > 0 {
		fmt.Fprintf(&b, " 内嵌%d条", n)
	}
	b.WriteString("]")
	return b.String()
}

const (
	// quoteRawTextLimit 是 raw_message/日志里引用摘要的截断上限（保持原 300）。
	quoteRawTextLimit = 300
	// quoteSummaryTextLimit 是 message 里 quote_summary 文本段的截断上限，
	// 防止引用超长合并转发转录时无限膨胀；截断会在 quoted 段标注。
	quoteSummaryTextLimit = 2000
)

func truncateQuoteText(s string, max int) (string, bool) {
	r := []rune(s)
	if len(r) <= max {
		return s, false
	}
	return string(r[:max]) + "…（引用内容过长，已截断）", true
}

// parseSceneExt 把 message_scene.ext 的 "k=v" 数组解析成 map。
func parseSceneExt(scene *MessageScene) map[string]string {
	out := make(map[string]string, 3)
	if scene == nil {
		return out
	}
	for _, item := range scene.Ext {
		k, v, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = v
	}
	return out
}

// findMsgElement 按 msg_idx 查找（含一层嵌套），找不到返回 false。
func findMsgElement(elements []MsgElement, idx string) (MsgElement, bool) {
	if idx == "" {
		return MsgElement{}, false
	}
	for _, el := range elements {
		if el.MsgIdx == idx {
			return el, true
		}
	}
	for _, el := range elements {
		if got, ok := findMsgElement(el.MsgElements, idx); ok {
			return got, true
		}
	}
	return MsgElement{}, false
}

func countElements(elements []MsgElement) int {
	n := len(elements)
	for _, el := range elements {
		n += countElements(el.MsgElements)
	}
	return n
}

func (b *Bot) attachmentSegments(list []Attachment) []message.Segment {
	out := make([]message.Segment, 0, len(list))
	for _, a := range list {
		switch {
		case strings.HasPrefix(a.ContentType, "image/"):
			seg := message.Image(a.URL)
			// ZeroBot 的 HasPicture/MustProvidePicture 读取的是 image 段的 url 字段，
			// 而 message.Image(url) 只写了 file 字段；补上 url 才能让上游插件正常识别图片。
			seg.Data["url"] = a.URL
			if a.Filename != "" {
				seg.Data["file_name"] = a.Filename
			}
			out = append(out, seg)
		case a.ContentType == "voice":
			u := a.VoiceWavURL
			if u == "" {
				u = a.URL
			}
			seg := message.Record(u)
			seg.Data["url"] = u
			if a.VoiceWavURL != "" {
				seg.Data["voice_wav_url"] = a.VoiceWavURL
			}
			if a.URL != "" && a.URL != u {
				seg.Data["voice_original_url"] = a.URL
			}
			if a.ASRReferText != "" {
				seg.Data["asr_refer_text"] = a.ASRReferText
			}
			out = append(out, seg)
		case strings.HasPrefix(a.ContentType, "video/"):
			seg := message.Video(a.URL)
			seg.Data["url"] = a.URL
			out = append(out, seg)
		case a.ContentType == "file":
			seg := message.File(a.URL, a.Filename)
			seg.Data["url"] = a.URL
			if a.Filename != "" {
				seg.Data["file_name"] = a.Filename
			}
			out = append(out, seg)
		}
	}
	return out
}

// quotedElement 取被引用的消息元素：优先按 ref_msg_idx 匹配，匹配不到退回第一个。
func quotedElement(ev *MessageEvent) (MsgElement, bool) {
	if ev == nil || len(ev.MsgElements) == 0 {
		return MsgElement{}, false
	}
	ref := parseSceneExt(ev.MessageScene)["ref_msg_idx"]
	if el, ok := findMsgElement(ev.MsgElements, ref); ok {
		return el, true
	}
	return ev.MsgElements[0], true
}

// elementAttachments 递归收集一条消息元素（含嵌套引用/合并转发）携带的附件。
func elementAttachments(el MsgElement) []Attachment {
	out := append([]Attachment(nil), el.Attachments...)
	for _, sub := range el.MsgElements {
		out = append(out, elementAttachments(sub)...)
	}
	return out
}

// quotedAttachments 返回被引用消息元素携带的附件（递归嵌套）。
// 平台引用旧消息/群文件时会重新下发原附件 URL，即使原消息事件从未到达机器人。
func quotedAttachments(ev *MessageEvent) []Attachment {
	el, ok := quotedElement(ev)
	if !ok {
		return nil
	}
	return elementAttachments(el)
}

// parseContent turns the platform content markup into OneBot segments.
//
// Group content uses "<@member_openid>" and "<@all>"; emoji are "<emoji:id>".
// Guild content additionally uses the legacy "<@!id>" form.
// rawText 归一化 raw_message。
//
// 群里 @机器人 时平台会把 "@bot" 换成一个前导空格，content 变成 " 打劫 @某人"。
// 插件的规则是 ^打劫 这种锚定写法，带着前导空格就匹配不上——这正是
// "打劫/组cp 只有开了全量消息才能用"的原因。这里统一去掉前导空格，
// 但保留开头的 "/"（管理指令靠它判断"带斜杠"）。
// rawText 把官方 content 里的标记去掉，只留可读文本。
//
// 官方 content 里的 @ 是 `<@openid>`、表情是 `<emoji:id>`；这些标记如果留在
// raw_message 里，manage 的 "/指令" 判定（读 RawMessage 是否以 "/" 开头）就会失效
// —— 这正是"@某人 + /指令"没反应的根因。
func rawText(content string) string {
	var b strings.Builder
	for i := 0; i < len(content); {
		if strings.HasPrefix(content[i:], "<@") || strings.HasPrefix(content[i:], "<emoji:") {
			if end := strings.IndexByte(content[i:], '>'); end > 0 {
				i += end + 1
				continue
			}
		}
		b.WriteByte(content[i])
		i++
	}
	return strings.TrimSpace(b.String())
}

func parseContent(content string, atID func(string) int64) []message.Segment {
	// 触发前缀统一在这里剥掉：上游插件用 OnPrefix/OnRegex/OnFullMatch 匹配裸文本
	// （"签到"），而 ZeroBot 的 CommandPrefix 只作用于 OnCommand。把 "/签到" 和
	// "签到" 归一成后者，两种输入就都能命中。
	//
	// 先去掉行首空白：@ 机器人时平台会把 "@bot" 换成一个空格，content 变成
	// " /签到"，不 trim 的话前缀剥不掉，CommandRule 就会匹配失败。
	content = strings.TrimLeft(content, " ")
	strippedSlash := false
	if strings.HasPrefix(content, "/") && len(content) > 1 {
		content = content[1:]
		strippedSlash = true
	}
	var segs []message.Segment
	var buf strings.Builder
	flush := func() {
		if buf.Len() > 0 {
			segs = append(segs, message.Text(buf.String()))
			buf.Reset()
		}
	}
	for i := 0; i < len(content); {
		if strings.HasPrefix(content[i:], "<@") {
			if end := strings.IndexByte(content[i:], '>'); end > 0 {
				inner := content[i+2 : i+end]
				inner = strings.TrimPrefix(inner, "!")
				flush()
				if inner == "all" {
					segs = append(segs, message.AtAll())
				} else if id := atID(inner); id != 0 {
					segs = append(segs, message.At(id))
				} else {
					buf.WriteString("@" + inner)
				}
				i += end + 1
				continue
			}
		}
		if strings.HasPrefix(content[i:], "<emoji:") {
			if end := strings.IndexByte(content[i:], '>'); end > 0 {
				idStr := content[i+7 : i+end]
				flush()
				if id, err := strconv.Atoi(idStr); err == nil {
					segs = append(segs, message.Face(id))
				} else {
					buf.WriteString(content[i : i+end+1])
				}
				i += end + 1
				continue
			}
		}
		buf.WriteByte(content[i])
		i++
	}
	flush()
	if strippedSlash {
		for i := range segs {
			if segs[i].Type == "text" {
				if segs[i].Data == nil {
					segs[i].Data = map[string]string{}
				}
				segs[i].Data["slash"] = "1"
				break
			}
		}
	}
	return promoteSlashCommand(segs)
}

// promoteSlashCommand 处理「@某人 /指令」这种消息。
//
// 官方 API 里 @ 是独立的段，消息形如 [at, text="/用法 xxx"]。
// ZeroBot 的所有命令规则都要求 Message[0] 是 text，且要求文本不带 "/"，
// 所以这里把紧跟其后的命令文本提到最前，并去掉 "/"：
//
//	[@张三][/用法 shindan]  →  [用法 shindan][@张三]
//
// 这样 @ 别人的同时敲 "/指令" 也能命中，@ 段仍然保留给插件解析。
func promoteSlashCommand(segs []message.Segment) []message.Segment {
	if len(segs) < 2 {
		return segs
	}
	first := segs[0]
	if first.Type != "at" {
		return segs
	}
	idx := -1
	for i, seg := range segs {
		if seg.Type == "at" {
			continue
		}
		idx = i
		break
	}
	if idx < 0 || segs[idx].Type != "text" {
		return segs
	}
	t := strings.TrimLeft(segs[idx].Data["text"], " ")
	if !strings.HasPrefix(t, "/") || len(t) < 2 {
		return segs
	}
	if segs[idx].Data == nil {
		segs[idx].Data = map[string]string{}
	}
	segs[idx].Data["text"] = t[1:]
	segs[idx].Data["slash"] = "1" // 记下"用户确实敲了斜杠"，供 manage 判定
	moved := segs[idx]
	rest := make([]message.Segment, 0, len(segs))
	rest = append(rest, segs[:idx]...)
	rest = append(rest, segs[idx+1:]...)
	return append([]message.Segment{moved}, rest...)
}

// senderNickname 选一个"群里看到的"昵称：群名片优先，没有再用 QQ 昵称。
func senderNickname(username, memberNickname string) string {
	if memberNickname != "" {
		return memberNickname
	}
	return username
}

func roleOf(role string) string {
	switch role {
	case "owner", "admin", "member":
		return role
	default:
		return "member"
	}
}
