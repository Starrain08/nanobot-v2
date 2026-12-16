// Package textutil 提供"忽略 @ 段之后"的文本，给规则匹配用。
//
// 背景：官方 API 的群消息里 @ 是独立的消息段；基座为了兼容 ZeroBot 的内核
// 会在群 @ 消息前面**合成**一个 at 段。于是 `ctx.MessageString()` 变成
// "[CQ:at,qq=...] http 404"，凡是 `^http` 这类锚定正则都匹配不上——
// 表现就是"@机器人 发指令没反应"。
//
// 用这里的方法取纯文本段再匹配，就不会被前置 @ 干扰。
package textutil

import (
	"strings"

	zero "github.com/wdvxdr1123/ZeroBot"
)

// Plain 返回消息里所有 text 段的拼接（忽略 at / image / 其它段），并去掉行首空白。
func Plain(ctx *zero.Ctx) string {
	if ctx == nil || ctx.Event == nil {
		return ""
	}
	var b strings.Builder
	for _, seg := range ctx.Event.Message {
		if seg.Type == "text" {
			b.WriteString(seg.Data["text"])
		}
	}
	return strings.TrimLeft(b.String(), " \t\u3000")
}

// HasAtOrImage 表示消息里是否带了 @某人 或图片（用于判断"目标"）。
func HasAtOrImage(ctx *zero.Ctx, selfID int64) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	for _, seg := range ctx.Event.Message {
		switch seg.Type {
		case "image":
			return true
		case "at":
			if seg.Data["qq"] != "" && seg.Data["qq"] != itoa(selfID) {
				return true
			}
		}
	}
	return false
}

func itoa(i int64) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var buf [20]byte
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}
