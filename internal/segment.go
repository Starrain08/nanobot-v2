package nb

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/webp"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

// Markdown builds a msg_type=2 segment. Group chats can receive markdown, C2C
// can only send it.
// CardSegment builds a msg_type=8 图文卡片 message (passive reply only).
//
// title 1~50 字、description 1~200 字、url/pic_url 必须 https 且 ≤1024 字符。
func CardSegment(title, description, link, picURL string) message.Segment {
	raw, _ := json.Marshal(Card{Type: "tuwen", Content: &CardContent{
		Title: title, Description: description, URL: link, PicURL: picURL,
	}})
	return message.Segment{Type: "card", Data: map[string]string{"data": string(raw)}}
}

func MarkdownSegment(content string) message.Segment {
	return message.Segment{Type: "markdown", Data: map[string]string{"content": content}}
}

// MarkdownTemplate builds a template-based markdown message.
//
// A template id and native content are mutually exclusive (platform error
// 50057), so do not mix this with MarkdownSegment in the same message.
func MarkdownTemplate(templateID string, params ...MarkdownParam) message.Segment {
	raw, _ := json.Marshal(params)
	return message.Segment{Type: "markdown", Data: map[string]string{
		"template_id": templateID, "params": string(raw),
	}}
}

// MarkdownParamKV builds one template variable.
func MarkdownParamKV(key string, values ...string) MarkdownParam {
	return MarkdownParam{Key: key, Values: values}
}

// MarkdownImage renders an image snippet for markdown content. url may be a
// public http(s) URL or a qqbot-media:// reference returned by
// Bot.UploadMediaImage. QQ's Markdown image syntax expects the `#Wpx #Hpx` size
// hint in alt text; without it some clients render only the alt/plain text.
// Prefer MarkdownImageFromBytes for local images so missing dimensions are
// filled from the real image bytes automatically. Zero width/height still omits
// the hint for backwards compatibility.
func MarkdownImage(alt, url string, width, height int) string {
	size := ""
	if width > 0 && height > 0 {
		size = " #" + itoa(width) + "px #" + itoa(height) + "px"
	}
	return "![" + alt + size + "](" + url + ")"
}

// MarkdownImageFromBytes uploads data as a platform material and returns a
// ready-to-embed markdown image snippet.
//
// markdown 的图片只认两种引用：公网 http(s)（平台下载转存）和 qqbot-media://
// （素材管理上传后的引用）。**data:image/...;base64 不行**——官方 markdown 文档
// 只列了这两种，腾讯自己的 openclaw-qqbot 插件也是"HTTP URL 内嵌 markdown、
// Base64/本地文件走富媒体上传"。所以本地图片请用这个函数转一次，别拼 base64。
func (b *Bot) MarkdownImageFromBytes(ctx context.Context, data []byte, fileName, alt string, width, height int) (string, error) {
	ref, err := b.ResolveMediaImage(ctx, fileName, data)
	if err != nil {
		return "", err
	}
	// QQ 官方 Markdown 图片语法要求 alt 内带 #宽px #高px 尺寸提示；缺尺寸时
	// 客户端可能只把 ![alt](url) 渲染成普通文本/alt。调用方传 0,0 时按真实
	// 图片尺寸自动补齐（默认宽上限 640），与 wife/xiaotu 等成功插件保持一致。
	if width <= 0 || height <= 0 {
		if w, h, ok := MarkdownImageSize(data, 0); ok {
			width, height = w, h
		}
	}
	return MarkdownImage(alt, ref, width, height), nil
}

// MarkdownImageSize 从图片字节解析 Markdown 嵌入所需的显示尺寸。
//
// 宽超过 maxWidth（<=0 时默认 640）时按比例缩小高度；无法识别或非正尺寸返回
// ok=false，由调用方决定固定占位尺寸或放弃图片。支持 PNG/JPEG/GIF/WebP。
func MarkdownImageSize(data []byte, maxWidth int) (width, height int, ok bool) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	if maxWidth <= 0 {
		maxWidth = 640
	}
	w, h := cfg.Width, cfg.Height
	if w > maxWidth {
		h = h * maxWidth / w
		w = maxWidth
	}
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	return w, h, true
}

// MarkdownAt 返回 markdown 正文里可用的 @ 标签。
//
// 官方《文本交互》给的格式是 <qqbot-at-user id="member_openid" />；群聊场景下
// “@用户”只在 markdown 消息（msg_type=2）里生效，文本消息仅支持
// <qqbot-at-everyone />（且需管理员、每天 1 次）。旧写法 <@userid> 官方标注
// “即将弃用”，渲染行为不稳定，所以这里直接产出新格式。
//
// 取不到 openid 时返回空串，调用方应退化成不 @。
func MarkdownAt(ctx *zero.Ctx, uid int64) string {
	if ctx == nil || ctx.Event == nil {
		return ""
	}
	b, ok := BotOf(ctx.Event.SelfID)
	if !ok {
		return ""
	}
	oid, ok := b.ids.OID(uid)
	if !ok {
		return ""
	}
	return `<qqbot-at-user id="` + oid + `" />`
}

// MarkdownReply 组装一条 markdown 消息；用户 @ 了机器人时在开头补 @ 标签。
//
// 这是"回复里要真 @"的正确姿势：群聊场景下 @用户 只在 markdown 里生效，
// 文本消息写 <qqbot-at-user> 不会被解析。
func MarkdownReply(ctx *zero.Ctx, uid int64, body string) message.Segment {
	if ctx != nil && ctx.Event != nil && ctx.Event.IsToMe {
		if at := MarkdownAt(ctx, uid); at != "" {
			body = at + "\n" + body
		}
	}
	return MarkdownSegment(body)
}

// MarkdownWithImage 组装"markdown 正文 + 原生图片"两条消息。
//
// 头像这类小图不写进 markdown：`![](url)` 需要平台把图转存，遇到空 alt、
// 或第三方图源不在转存白名单时就会显示不出来。改成原生富媒体（msg_type=7）
// 走文件上传，落地稳定。markdown 里只留文字和 @。
func MarkdownWithImage(ctx *zero.Ctx, uid int64, body, imageURL string) []message.Segment {
	segs := []message.Segment{MarkdownReply(ctx, uid, body)}
	if imageURL != "" {
		segs = append(segs, message.Image(imageURL))
	}
	return segs
}

// MarkdownText 把一段文字包成 markdown 消息（不 @ 任何人）。
//
// 上游插件大多直接发 message.Text；在官方平台上文本与 markdown 是两种消息类型，
// 想统一样式（加粗、引用、列表）就得整条走 markdown，所以这里提供最朴素的包装。
func MarkdownText(body string) message.Segment {
	return MarkdownSegment(body)
}

// MarkdownReplyTo 组装一条 markdown 消息，并在开头**强制** @ uid。
//
// 用于"这条回复到底在说谁"必须一眼看出的场景：群里多人同时查钱包时，
// 光看余额分不清是在回谁，所以无论用户有没有 @ 机器人，都要把被回复的对象
// 标出来。取不到 openid 时退化成不带 @ 的 markdown。
func MarkdownReplyTo(ctx *zero.Ctx, uid int64, body string) message.Segment {
	if at := MarkdownAt(ctx, uid); at != "" {
		body = at + "\n" + body
	}
	return MarkdownSegment(body)
}

// MarkdownSegmentVerify is MarkdownSegment with force_verify_image_resource:
// when the platform fails to mirror an image the whole send fails instead of
// silently dropping it.
func MarkdownSegmentVerify(content string) message.Segment {
	return message.Segment{Type: "markdown", Data: map[string]string{
		"content": content, "force_verify": "true",
	}}
}

// EventReplySegment 让本条消息作为「事件被动回复」发出。
//
// 群里靠 msg_id 的被动回复只有 5 次、60 分钟；而入群欢迎、按钮回调这类
// 场景没有 msg_id，只有事件 id。官方对此类消息要求带 event_id
// （「被动消息（响应事件）」），否则会按主动消息计费/受限。
func EventReplySegment(eventID string) message.Segment {
	return message.Segment{Type: "event_reply", Data: map[string]string{"id": eventID}}
}

// Keyboard builds an inline keyboard segment from raw keyboard JSON.
func KeyboardSegment(kb Keyboard) message.Segment {
	raw, _ := json.Marshal(kb)
	return message.Segment{Type: "keyboard", Data: map[string]string{"data": string(raw)}}
}

// ButtonRow is a convenience builder for one keyboard row.
//
// 默认生成「指令按钮」（action.type=2）：点击后客户端自动在输入框插入
// "@机器人 <label>"，不产生 INTERACTION_CREATE，也就不需要回调。
func ButtonRow(labels ...string) Row {
	row := Row{Buttons: make([]Button, 0, len(labels))}
	for i, l := range labels {
		row.Buttons = append(row.Buttons, Button{
			ID: "btn_" + itoa(i),
			// 官方要求 label 与 visited_label 都必填，缺 visited_label 会被拒。
			RenderData: &RenderData{Label: l, VisitedLabel: l, Style: 1},
			Action: &Action{
				Type: 2, Data: l,
				Permission:    &Permission{Type: 2},
				UnsupportTips: "当前客户端不支持该按钮",
			},
		})
	}
	return row
}

// CallbackButton builds a 回调按钮（action.type=1）。
//
// 点击后平台把 data 放进 INTERACTION_CREATE 的 data.resolved.button_data，
// 机器人必须回应 PUT /interactions/{id}（见 Bot.RespondInteraction），
// 否则客户端会一直 loading。
func CallbackButton(label, data string) Button {
	return Button{
		ID:         "cb_" + data,
		RenderData: &RenderData{Label: label, VisitedLabel: label, Style: 1},
		Action: &Action{
			Type: 1, Data: data,
			Permission:    &Permission{Type: 2},
			UnsupportTips: "当前客户端不支持该按钮",
		},
	}
}

// ArkSegment builds a structured-card segment (msg_type=3).
//
// ARK requires platform onboarding: only accounts approved by the operator may
// use templates 23/24/37.
func ArkSegment(templateID int, kv []ArkKV) message.Segment {
	raw, _ := json.Marshal(MessageArk{TemplateID: templateID, KV: kv})
	return message.Segment{Type: "ark", Data: map[string]string{"data": string(raw)}}
}

// ArkTextKV is a convenience helper for a plain string variable.
func ArkTextKV(key, value string) ArkKV { return ArkKV{Key: key, Value: value} }

// EmbedSegment builds a channel-only embed card (msg_type=4).
func EmbedSegment(title, prompt string, fields ...string) message.Segment {
	emb := MessageEmbed{Title: title, Prompt: prompt}
	for _, f := range fields {
		emb.Fields = append(emb.Fields, EmbedField{Name: f})
	}
	raw, _ := json.Marshal(emb)
	return message.Segment{Type: "embed", Data: map[string]string{"data": string(raw)}}
}

// StreamSegment is a marker that routes the send through the streaming
// endpoint; use Bot.StreamSend / Bot.NewStream for real incremental output.
func StreamSegment(text string) message.Segment {
	return message.Segment{Type: "stream", Data: map[string]string{"text": text}}
}

// SimpleKeyboard builds a keyboard from rows of labels.
func SimpleKeyboard(rows ...[]string) Keyboard {
	kb := Keyboard{Content: &KeyboardContent{}}
	for _, labels := range rows {
		kb.Content.Rows = append(kb.Content.Rows, ButtonRow(labels...))
	}
	return kb
}
