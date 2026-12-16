package manage

// P3：素材库用量观测。
//
// qqbot-media:// 图片有 100 张的硬上限，撞上之后 prepare/complete 会返回
// 40035007。基座在 mediaquota.go 里做了主动清理与兜底重试，这里只把状态
// 暴露出来，出问题时能第一时间看到。

import (
	"context"
	"fmt"
	"time"

	zero "github.com/wdvxdr1123/ZeroBot"

	nb "github.com/FloatTech/NanoBot/v2/internal"
)

func init() {
	engine.On("message", commandExact("素材用量", "media_usage"), zero.UserOrGrpAdmin, addressed, slash).
		SetBlock(true).FirstPriority().Handle(mediaUsage)
}

func mediaUsage(ctx *zero.Ctx) {
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		reply(ctx, "拿不到机器人实例")
		return
	}
	// 主动向平台查一次（10 秒超时）；查不到才退回本地缓存
	reply(ctx, mediaText(bot))
}

// mediaText 生成素材库用量文本（文字指令与按钮共用）。
func mediaText(bot *nb.Bot) string {
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	u, err := bot.RefreshMediaUsage(c)
	cancel()

	used := "尚未校准（平台查询失败）"
	percent := ""
	if u.Known {
		used = fmt.Sprintf("%d / %d", u.Total, u.Quota)
		if u.Quota > 0 {
			remain := u.Quota - u.Total
			if remain < 0 {
				remain = 0
			}
			percent = fmt.Sprintf("（%.0f%%，剩余 %d 张）",
				float64(u.Total)*100/float64(u.Quota), remain)
		}
	}
	refreshed := "—"
	if u.Known && !u.LastRefresh.IsZero() {
		refreshed = u.LastRefresh.Format("01-02 15:04")
	}

	line := fmt.Sprintf(
		"素材库用量\n"+
			"· 已用：%s%s\n"+
			"· 主动清理：达到 %d 张时清理到 %d 张\n"+
			"· 强制清理：撞上限时清理到 %d 张再重试\n"+
			"· 本次运行累计淘汰：%d 张\n"+
			"· 上次校准：%s\n\n"+
			"超过上限会返回 40035007，基座会自动腾位；"+
			"若仍然失败，插件会退回单独发图。",
		used, percent, u.HighWater, u.Target, u.HardTarget, u.Evicted, refreshed,
	)
	if err != nil {
		line += "\n\n⚠ 本次向平台查询失败：" + err.Error() + "（显示的是上次缓存）"
	}
	return line
}
