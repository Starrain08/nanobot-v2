package nb

import (
	"context"
	"fmt"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

// ReplyC2CFromGroup 是 SendC2CByGroupMsg 的便捷入口：把当前群消息的发送者
// 作为私聊目标做被动回复（官方 2026-11-17 能力）。
//
// 用法：在收到群消息的插件里调用
//
//	nb.ReplyC2CFromGroup(ctx, message.Message{message.Text("详情请查看私聊")})
//
// 与群内回复共用该群消息 msg_id 的被动次数；非好友返回 ErrNotFriend。
func ReplyC2CFromGroup(ctx *zero.Ctx, msg message.Message) (int64, error) {
	if ctx == nil || ctx.Event == nil {
		return 0, fmt.Errorf("%w: nil event context", ErrNotGroupMessage)
	}
	mid := asInt64(ctx.Event.MessageID)
	if mid == 0 {
		return 0, fmt.Errorf("%w: missing message id", ErrNotGroupMessage)
	}
	b, ok := BotOf(ctx.Event.SelfID)
	if !ok {
		return 0, fmt.Errorf("%w: bot not found for self_id %d", ErrNotGroupMessage, ctx.Event.SelfID)
	}
	return b.SendC2CByGroupMsg(context.Background(), mid, msg)
}
