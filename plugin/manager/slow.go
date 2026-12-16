package manager

import (
	"time"

	"github.com/RomiChan/syncx"
	"github.com/fumiama/slowdo"
	"github.com/sirupsen/logrus"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

var slowsenders = syncx.Map[int64, *syncx.Lazy[*slowdo.Job[*zero.Ctx, message.Segment]]]{}

func collectsend(ctx *zero.Ctx, msgs ...message.Segment) {
	id := ctx.Event.GroupID
	if id == 0 {
		// only support group
		return
	}
	lazy, _ := slowsenders.LoadOrStore(id, &syncx.Lazy[*slowdo.Job[*zero.Ctx, message.Segment]]{
		Init: func() *slowdo.Job[*zero.Ctx, message.Segment] {
			x, err := slowdo.NewJob(time.Second*5, ctx, func(ctx *zero.Ctx, msg []message.Segment) {
				if len(msg) == 1 {
					ctx.Send(msg)
					return
				}
				m := make(message.Message, len(msg))
				for i, item := range msg {
					m[i] = message.CustomNode(
						botNickName(),
						ctx.Event.SelfID,
						message.Message{item})
				}
				ctx.SendGroupForwardMessage(id, m)
			})
			if err != nil {
				// 批量发送任务建不出来只影响这一批消息（handler panic 也会被
				// ZeroBot recover，但每次调用都重新 panic 没有意义）。
				logrus.Errorf("[manager] 创建慢速发送任务失败: %v", err)
				return nil
			}
			return x
		},
	})
	job := lazy.Get()
	if job == nil {
		return
	}
	for _, msg := range msgs {
		job.Add(msg)
	}
}

// botNickName 安全地取机器人昵称：bots.yaml 没配昵称时不能下标越界 panic。
func botNickName() string {
	if len(zero.BotConfig.NickName) > 0 && zero.BotConfig.NickName[0] != "" {
		return zero.BotConfig.NickName[0]
	}
	return "机器人"
}
