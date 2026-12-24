package nb

import (
	"encoding/json"

	zero "github.com/wdvxdr1123/ZeroBot"
)

// attachmentsFromEvent 读取 emit 事件里的 []Attachment（键为 attachments 或 quoted_attachments）。
func attachmentsFromEvent(ctx *zero.Ctx, key string) []Attachment {
	if ctx == nil || ctx.Event == nil {
		return nil
	}
	raw := ctx.Event.RawEvent.Get(key).String()
	if raw == "" || raw == "null" || raw == "[]" {
		return nil
	}
	var atts []Attachment
	if err := json.Unmarshal([]byte(raw), &atts); err != nil {
		return nil
	}
	return atts
}

// MessageAttachments 返回当前消息顶层携带的附件列表（图片/视频/语音/文件）。
//
// 字段与官方事件 attachments 一致，包含 url、filename、size、content_type、
// voice_wav_url、asr_refer_text。群文件/文件消息通常为 content_type="file"，
// 直接 HTTP GET url 即可下载（QQ 的下载 URL 带临时 rkey，应尽快下载）。
func MessageAttachments(ctx *zero.Ctx) []Attachment {
	return attachmentsFromEvent(ctx, "attachments")
}

// QuotedAttachments 返回被引用消息携带的附件列表（含嵌套引用）。
//
// 实机验证：即使机器人从未收到原文件/图片事件（例如机器人离线时上传的群文件，
// 或很久以前的历史消息），只要有人引用它，平台就会在引用事件的 msg_elements
// 里重新下发附件 URL。插件可以直接用返回项里的 URL 下载，无需解析 raw_message。
// 同一份数据也可从 quoted 消息段的 data["attachments"]（JSON 字符串）读取。
func QuotedAttachments(ctx *zero.Ctx) []Attachment {
	return attachmentsFromEvent(ctx, "quoted_attachments")
}
