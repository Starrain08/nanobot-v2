// Package nb implements a QQ official-bot (API v2) backend for the ZeroBot
// kernel: it turns official gateway payloads into OneBot v11 events and maps
// OneBot actions back onto api.bot.qq.com.
package nb

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// gateway payload
// ---------------------------------------------------------------------------

// OpCode values defined by the QQ bot gateway.
const (
	OpDispatch        = 0
	OpHeartbeat       = 1
	OpIdentify        = 2
	OpResume          = 6
	OpReconnect       = 7
	OpInvalidSession  = 9
	OpHello           = 10
	OpHeartbeatACK    = 11
	OpHTTPCallbackACK = 12
	OpCallbackVerify  = 13
)

// Intents bits.
const (
	IntentGuilds         = 1 << 0
	IntentGuildMembers   = 1 << 1
	IntentGuildMessages  = 1 << 9
	IntentGuildReactions = 1 << 10
	IntentDirectMessage  = 1 << 12
	// IntentGroupMember 是群成员事件（群成员加入/退出、入群申请）。
	// 之前默认 intents 漏了这一位，所以入群/退群/申请事件一条都收不到。
	IntentGroupMember    = 1 << 24
	IntentGroupAndC2C    = 1 << 25
	IntentInteraction    = 1 << 26
	IntentMessageAudit   = 1 << 27
	IntentForums         = 1 << 28
	IntentAudioAction    = 1 << 29
	IntentPublicGuildMsg = 1 << 30
)

// Payload is the envelope shared by websocket and webhook.
type Payload struct {
	ID   string `json:"id,omitempty"`
	Op   int    `json:"op"`
	Seq  int    `json:"s,omitempty"`
	Type string `json:"t,omitempty"`
	// D holds the raw event body so each event type can be decoded lazily and
	// unknown event types stay cheap.
	D json.RawMessage `json:"d,omitempty"`
}

// ---------------------------------------------------------------------------
// user / message
// ---------------------------------------------------------------------------

// User is the author/mention structure of message events.
type User struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	// Avatar 是官方事件里带的头像 URL（thirdqq.qlogo.cn）。
	// botpy 的 _User 与 Satori 的 User 都有这个字段，官方 wiki 的事件字段表漏了它。
	Avatar           string `json:"avatar"`
	Bot              bool   `json:"bot"`
	UnionOpenID      string `json:"union_openid"`
	UnionUserAccount string `json:"union_user_account"`
	UserOpenID       string `json:"user_openid"`
	MemberOpenID     string `json:"member_openid"`
	MemberRole       string `json:"member_role"`
	// MemberNickname 是群内昵称（群名片），2026-11-16 起事件里才有。
	// 群里显示"群名片"比 QQ 昵称更贴合语境。
	MemberNickname string `json:"member_nickname"`
}

// Attachment is a rich-media item carried by a message.
type Attachment struct {
	URL          string `json:"url"`
	Filename     string `json:"filename"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Size         int    `json:"size"`
	ContentType  string `json:"content_type"`
	VoiceWavURL  string `json:"voice_wav_url"`
	ASRReferText string `json:"asr_refer_text"`
}

// MsgElement is a nested message element (quote / chat record / card).
type MsgElement struct {
	MsgIdx      string       `json:"msg_idx"`
	Author      *User        `json:"author"`
	MessageType int          `json:"message_type"`
	Content     string       `json:"content"`
	Attachments []Attachment `json:"attachments"`
	MsgElements []MsgElement `json:"msg_elements"`
}

// ParallelMsgNode is one node in parallel_message.msg_nodes.
type ParallelMsgNode struct {
	Content     string `json:"content"`
	MessageType int    `json:"message_type"`
}

// ParallelMessage mirrors message.parallel_message on quote events.
type ParallelMessage struct {
	MsgNodes []ParallelMsgNode `json:"msg_nodes"`
}

// MessageScene carries reference information.
type MessageScene struct {
	Source string   `json:"source"`
	Ext    []string `json:"ext"`
}

// EventTime is a unix-seconds timestamp that tolerates every encoding the
// platform uses for the same field name:
//
//	message events ... "timestamp": "2026-07-21T10:00:00+08:00"  (RFC3339)
//	lifecycle events . "timestamp": 1784570534                    (Unix 秒)
//
// Declaring these as `string` (the original mistake) makes json.Unmarshal fail
// with "cannot unmarshal number into Go struct field .timestamp of type string"
// and the whole event gets dropped.
type EventTime int64

// UnmarshalJSON accepts a JSON number, a numeric string, an RFC3339 string,
// or null.
func (t *EventTime) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" || s == `""` {
		*t = 0
		return nil
	}
	s = strings.Trim(s, `"`)
	if s == "" {
		*t = 0
		return nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		*t = EventTime(normalizeUnix(n))
		return nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		*t = EventTime(normalizeUnix(int64(f)))
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if tm, err := time.Parse(layout, s); err == nil {
			*t = EventTime(tm.Unix())
			return nil
		}
	}
	return fmt.Errorf("nb: unsupported timestamp %q", s)
}

// Unix returns the value as int64 seconds.
func (t EventTime) Unix() int64 { return int64(t) }

// normalizeUnix folds micro/millisecond values down to seconds.
func normalizeUnix(n int64) int64 {
	switch {
	case n > 1e15:
		return n / 1e6
	case n > 1e12:
		return n / 1e3
	}
	return n
}

// MessageEvent is the shared body of GROUP_AT_MESSAGE_CREATE,
// GROUP_MESSAGE_CREATE, C2C_MESSAGE_CREATE and the guild message events.
type MessageEvent struct {
	ID               string        `json:"id"`
	Author           *User         `json:"author"`
	Content          string        `json:"content"`
	GroupOpenID      string        `json:"group_openid"`
	UnionGroupOpenID string        `json:"union_group_openid"`
	GuildID          string        `json:"guild_id"`
	ChannelID        string        `json:"channel_id"`
	Timestamp        EventTime     `json:"timestamp"`
	MessageType      int           `json:"message_type"`
	MessageScene     *MessageScene `json:"message_scene"`
	Attachments      []Attachment  `json:"attachments"`
	Mentions         []User        `json:"mentions"`
	ArkData          interface{}   `json:"ark_data"`
	MsgElements      []MsgElement  `json:"msg_elements"`
	// ParallelMessage is the platform's parallel preview of the quoted target:
	// msg_nodes[].content/message_type preserve the original text/media type
	// (msg_elements[].message_type stays the wrapper type 103 on real events).
	ParallelMessage *ParallelMessage `json:"parallel_message,omitempty"`
	Member          *struct {
		User *User `json:"user"`
	} `json:"member"`
	// Nudge 是官方群聊戳一戳信息（message_type=104 / nudge）。官方仅向机器人
	// 下发其他群友戳机器人的事件；不保证普通消息不会带空 nudge 对象，解析时按
	// message_type==104 或有效字段判断。
	Nudge *NudgeInfo `json:"nudge"`
}

// NudgeUser 是戳一戳事件的 from/to 用户信息（官方字段可能是 id 或
// member_openid/user_openid；群成员场景以 member_openid/id 为准）。
type NudgeUser struct {
	ID             string `json:"id"`
	MemberOpenID   string `json:"member_openid"`
	UserOpenID     string `json:"user_openid"`
	Username       string `json:"username"`
	MemberNickname string `json:"member_nickname"`
	IsYou          *bool  `json:"is_you"`
	Bot            bool   `json:"bot"`
}

// OpenID 返回戳一戳用户最可靠的 openid（id 优先，其次 member/user）。
func (u *NudgeUser) OpenID() string {
	if u == nil {
		return ""
	}
	for _, s := range []string{u.ID, u.MemberOpenID, u.UserOpenID} {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return ""
}

// NudgeInfo 是官方消息事件里的 nudge 字段（戳一戳）。
type NudgeInfo struct {
	From   *NudgeUser `json:"from"`
	To     *NudgeUser `json:"to"`
	Action string     `json:"action"`
}

// Valid 判断 nudge 是否带了有效字段（避免普通消息里的空 nudge:{} 被当成戳一戳）。
func (n *NudgeInfo) Valid() bool {
	if n == nil {
		return false
	}
	return n.From != nil || n.To != nil || strings.TrimSpace(n.Action) != ""
}

// ---------------------------------------------------------------------------
// outbound
// ---------------------------------------------------------------------------

// MessagePost is the body of POST /v2/groups|users/{openid}/messages.
type MessagePost struct {
	MsgType          int               `json:"msg_type"`
	Content          string            `json:"content,omitempty"`
	Markdown         *Markdown         `json:"markdown,omitempty"`
	Keyboard         *Keyboard         `json:"keyboard,omitempty"`
	Media            *MediaInfo        `json:"media,omitempty"`
	Ark              *MessageArk       `json:"ark,omitempty"`
	Embed            *MessageEmbed     `json:"embed,omitempty"`
	Card             *Card             `json:"card,omitempty"`
	MsgID            string            `json:"msg_id,omitempty"`
	EventID          string            `json:"event_id,omitempty"`
	MsgSeq           int               `json:"msg_seq,omitempty"`
	MessageReference *MessageReference `json:"message_reference,omitempty"`
	IsWakeup         bool              `json:"is_wakeup,omitempty"`
}

// Markdown payload for msg_type=2.
//
// Content (native syntax) and CustomTemplateID (template message) are mutually
// exclusive: the platform rejects both together with error 50057.
type Markdown struct {
	Content                  string          `json:"content,omitempty"`
	CustomTemplateID         string          `json:"custom_template_id,omitempty"`
	Params                   []MarkdownParam `json:"params,omitempty"`
	ForceVerifyImageResource bool            `json:"force_verify_image_resource,omitempty"`
}

// MarkdownParam is one template variable: {key, values[]}.
type MarkdownParam struct {
	Key    string   `json:"key"`
	Values []string `json:"values"`
}

// Keyboard is the inline button group.
type Keyboard struct {
	ID      string           `json:"id,omitempty"`
	Content *KeyboardContent `json:"content,omitempty"`
}

// KeyboardContent holds the button rows.
type KeyboardContent struct {
	Rows []Row `json:"rows,omitempty"`
}

// Row is one line of buttons.
type Row struct {
	Buttons []Button `json:"buttons,omitempty"`
}

// Button is a single inline button.
type Button struct {
	ID         string      `json:"id,omitempty"`
	RenderData *RenderData `json:"render_data,omitempty"`
	Action     *Action     `json:"action,omitempty"`
}

// RenderData is the visual identity of a button.
type RenderData struct {
	Label        string `json:"label,omitempty"`
	VisitedLabel string `json:"visited_label,omitempty"`
	Style        int    `json:"style,omitempty"`
}

// Action is the behaviour of a button.
//
// Type: 0 跳转（http/小程序 scheme）, 1 回调（把 Data 发给后台，触发
// INTERACTION_CREATE）, 2 指令（在输入框里自动插入 "@bot Data"）。
type Action struct {
	Type int    `json:"type"`
	Data string `json:"data,omitempty"`
	// Enter/Reply/Anchor 只对指令按钮（Type=2）有效。
	Enter  bool `json:"enter,omitempty"`
	Reply  bool `json:"reply,omitempty"`
	Anchor int  `json:"anchor,omitempty"`
	// UnsupportTips 是客户端不支持该 action 时的 toast 文案（官方标记必填）。
	UnsupportTips string      `json:"unsupport_tips,omitempty"`
	Permission    *Permission `json:"permission,omitempty"`
}

// Permission restricts who may press a button.
//
// Type: 0 指定用户, 1 仅管理者, 2 所有人, 3 指定身份组（仅频道）。
type Permission struct {
	Type           int      `json:"type"`
	SpecifyUserIDs []string `json:"specify_user_ids,omitempty"`
	SpecifyRoleIDs []string `json:"specify_role_ids,omitempty"`
}

// MediaInfo carries a previously uploaded file reference.
type MediaInfo struct {
	FileInfo string `json:"file_info,omitempty"`
}

// Card is the msg_type=8 图文卡片 (2026-10-28).
type Card struct {
	Type    string       `json:"type,omitempty"`
	Content *CardContent `json:"content,omitempty"`
}

// CardContent is the card body: all four fields are required by the platform.
type CardContent struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	URL         string `json:"url"`
	PicURL      string `json:"pic_url"`
}

// MessageReference quotes another message.
type MessageReference struct {
	MessageID string `json:"message_id,omitempty"`
}

// SentMessage is the response of a successful send.
type SentMessage struct {
	ID        string          `json:"id"`
	Timestamp string          `json:"timestamp"`
	ExtInfo   *MessageExtInfo `json:"ext_info,omitempty"`
}

// MessageExtInfo is the send-response extension: ref_idx is the REFIDX of the
// sent message, used later to match quotes of bot-sent messages.
type MessageExtInfo struct {
	RefIdx string `json:"ref_idx"`
}

// ---------------------------------------------------------------------------
// group management
// ---------------------------------------------------------------------------

// GroupInfo is GET /v2/groups/{g}/info (whitelist).
type GroupInfo struct {
	GroupOpenID      string   `json:"group_openid"`
	GroupName        string   `json:"group_name"`
	GroupFingerMemo  string   `json:"group_finger_memo"`
	GroupClassText   string   `json:"group_class_text"`
	GroupTags        []string `json:"group_tags"`
	GroupMemberNum   int      `json:"group_member_num"`
	UnionGroupOpenID string   `json:"union_group_openid"`
	OwnerOpenID      string   `json:"owner_openid"`
	OwnerUnionOpenID string   `json:"owner_union_openid"`
}

// BotPermissionItem is one admin permission grant (bot_state / role event).
type BotPermissionItem struct {
	Permission      string `json:"permission"`
	GroupAuthorized bool   `json:"group_authorized"`
}

// BotPermissionChange is one item of GROUP_BOT_PERMISSION_CHANGE.
type BotPermissionChange struct {
	Permission string `json:"permission"`
	Enabled    bool   `json:"enabled"`
}

// GroupAnnouncement is one item of GET /v2/groups/{g}/announces.
type GroupAnnouncement struct {
	Content         string   `json:"content"`
	PublishTime     string   `json:"publish_time"`
	Pinned          bool     `json:"pinned"`
	PublisherOpenID string   `json:"publisher_openid"`
	PublisherName   string   `json:"publisher_name"`
	ReadCount       int      `json:"read_count"`
	Images          []string `json:"images"`
	Type            string   `json:"type"`
}

// GroupAnnounceList is the paged announces response.
type GroupAnnounceList struct {
	Announces  []GroupAnnouncement `json:"announces"`
	NextCursor string              `json:"next_cursor"`
}

// GroupBotState is GET /v2/groups/{g}/bot_state (whitelist).
type GroupBotState struct {
	MemberOpenID      string              `json:"member_openid"`
	JoinedAt          string              `json:"joined_at"`
	AllowProactiveMsg bool                `json:"allow_proactive_msg"`
	RecvMsgSetting    string              `json:"recv_msg_setting"`
	MemberRole        string              `json:"member_role"`
	AdminPermissions  []BotPermissionItem `json:"admin_permissions"`
}

// GroupMember is one entry of the member list.
type GroupMember struct {
	MemberOpenID string `json:"member_openid"`
	Username     string `json:"username"`
	MemberRole   string `json:"member_role"`
	Bot          bool   `json:"bot"`
	JoinedAt     string `json:"joined_at"`
	UnionOpenID  string `json:"union_openid"`
	// Avatar 由基座按 AppID+openid 拼出来（官方成员接口不返回头像）。
	Avatar string `json:"avatar,omitempty"`
}

// GroupMemberList is the paged member list response.
type GroupMemberList struct {
	Members    []GroupMember `json:"members"`
	NextCursor string        `json:"next_cursor"`
}

// MemberMuteState is one member's mute state.
type MemberMuteState struct {
	MemberOpenID string `json:"member_openid"`
	MuteExpireAt string `json:"mute_expire_at"`
	Username     string `json:"username"`
	UnionOpenID  string `json:"union_openid"`
}

// MuteGlobalRule is the group-wide mute policy.
type MuteGlobalRule struct {
	Mode string `json:"mode"`
}

// MuteSetting is GET /v2/groups/{g}/restrict_chat_setting.
type MuteSetting struct {
	GlobalRule MuteGlobalRule    `json:"global_rule"`
	Members    []MemberMuteState `json:"members"`
}

// MuteOp is one entry of the "set mute" request.
type MuteOp struct {
	Op           string `json:"op"`
	MemberOpenID string `json:"member_openid"`
	MuteExpireAt string `json:"mute_expire_at,omitempty"`
}

// MuteRequest is the body of POST restrict_chat_setting.
type MuteRequest struct {
	Members []MuteOp `json:"members"`
}

// JoinRequest is one pending join application.
type JoinRequest struct {
	JoinRequestID string `json:"join_request_id"`
	MemberOpenID  string `json:"member_openid"`
	Username      string `json:"username"`
	ApplyAt       string `json:"apply_at"`
	ApplySource   string `json:"apply_source"`
	InvitedBy     string `json:"invited_by"`
	Bot           bool   `json:"bot"`
	RiskTips      string `json:"risk_tips"`
}

// JoinRequestList is the paged join-request response.
type JoinRequestList struct {
	JoinRequests []JoinRequest `json:"join_requests"`
	NextCursor   string        `json:"next_cursor"`
}

// JoinApproval is the body of POST approval_join_request/{member_openid}.
type JoinApproval struct {
	Op                   string `json:"op"`
	JoinRequestID        string `json:"join_request_id,omitempty"`
	RejectReason         string `json:"reject_reason,omitempty"`
	AddToMemberBlacklist bool   `json:"add_to_member_blacklist,omitempty"`
}

// BatchRemove is the body of POST batch_remove_members.
type BatchRemove struct {
	MemberOpenIDs        []string `json:"member_openids"`
	AddToMemberBlacklist bool     `json:"add_to_member_blacklist,omitempty"`
}

// EmbeddedError is returned by api.bot.qq.com on failure (HTTP may still be 200).
type EmbeddedError struct {
	ErrCode int    `json:"err_code"`
	Message string `json:"message"`
	TraceID string `json:"trace_id"`
}

// Error implements the error interface.
func (e *EmbeddedError) Error() string {
	return "qqapi: err_code=" + itoa(e.ErrCode) + " msg=" + e.Message + " trace=" + e.TraceID
}

// ---------------------------------------------------------------------------
// ark / embed / stream
// ---------------------------------------------------------------------------

// MessageArk is the structured card payload (requires platform whitelist;
// templates 23/24/37).
type MessageArk struct {
	TemplateID int     `json:"template_id"`
	KV         []ArkKV `json:"kv"`
}

// ArkKV is one template variable mapping.
type ArkKV struct {
	Key   string   `json:"key"`
	Value string   `json:"value,omitempty"`
	Obj   []ArkObj `json:"obj,omitempty"`
}

// ArkObj is one element of an array-valued template variable.
type ArkObj struct {
	ObjKV []ArkKV `json:"obj_kv"`
}

// MessageEmbed is the channel-only embed card.
type MessageEmbed struct {
	Title     string       `json:"title,omitempty"`
	Prompt    string       `json:"prompt,omitempty"`
	Thumbnail *EmbedThumb  `json:"thumbnail,omitempty"`
	Fields    []EmbedField `json:"fields,omitempty"`
}

// EmbedThumb is the embed thumbnail.
type EmbedThumb struct {
	URL string `json:"url"`
}

// EmbedField is one embed line.
type EmbedField struct {
	Name string `json:"name"`
}

// StreamRequest is the body of POST /v2/users/{openid}/stream_messages.
type StreamRequest struct {
	InputMode   string `json:"input_mode,omitempty"`
	InputState  int    `json:"input_state"`
	Index       int    `json:"index"`
	ContentType string `json:"content_type,omitempty"`
	ContentRaw  string `json:"content_raw,omitempty"`
	MsgID       string `json:"msg_id,omitempty"`
	EventID     string `json:"event_id,omitempty"`
	StreamMsgID string `json:"stream_msg_id,omitempty"`
	MsgSeq      int    `json:"msg_seq,omitempty"`
	IsWakeup    bool   `json:"is_wakeup,omitempty"`
}

// StreamResponse is the stream endpoint reply; the first chunk carries the
// stream_msg_id used by the following chunks.
type StreamResponse struct {
	ID           string `json:"id"`
	Timestamp    string `json:"timestamp"`
	RemainMsgLen int    `json:"remain_msg_len"`
}

// ChannelPost is the body of POST /channels/{channel_id}/messages.
//
// The channel API is a different family from the group/C2C one: it has no
// msg_type field, takes a plain image URL, and allows content together with
// markdown.
type ChannelPost struct {
	Content          string            `json:"content,omitempty"`
	Markdown         *ChannelMarkdown  `json:"markdown,omitempty"`
	Ark              *MessageArk       `json:"ark,omitempty"`
	Embed            *MessageEmbed     `json:"embed,omitempty"`
	Image            string            `json:"image,omitempty"`
	MsgID            string            `json:"msg_id,omitempty"`
	EventID          string            `json:"event_id,omitempty"`
	MessageReference *MessageReference `json:"message_reference,omitempty"`
}

// ChannelMarkdown is the channel flavour of markdown. It supports both native
// content and templates, but no force_verify flag.
type ChannelMarkdown struct {
	Content          string          `json:"content,omitempty"`
	CustomTemplateID string          `json:"custom_template_id,omitempty"`
	Params           []MarkdownParam `json:"params,omitempty"`
}

// IntentNames 把 intents 位图转成可读列表（启动日志用）。
func IntentNames(n int) []string {
	known := []struct {
		bit  int
		name string
	}{
		{IntentGuilds, "guilds"},
		{IntentGuildMembers, "guild_members"},
		{IntentGuildMessages, "guild_messages"},
		{IntentGuildReactions, "guild_reactions"},
		{IntentDirectMessage, "direct_message"},
		{IntentGroupMember, "group_member"},
		{IntentGroupAndC2C, "group_c2c"},
		{IntentInteraction, "interaction"},
		{IntentMessageAudit, "message_audit"},
		{IntentForums, "forums"},
		{IntentAudioAction, "audio_action"},
		{IntentPublicGuildMsg, "public_guild_msg"},
	}
	out := make([]string, 0, len(known))
	for _, k := range known {
		if n&k.bit != 0 {
			out = append(out, k.name)
		}
	}
	return out
}
