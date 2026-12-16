package qqwife

// 官方机器人拿不到 QQ 号，上游用 QQ 号拼 qlogo 头像地址的做法在这里只会得到
// 一张灰色默认头像。基座按 AppID + openid 提供了一个可用的头像地址，优先用它。

import (
	"strconv"
	"strings"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	zero "github.com/wdvxdr1123/ZeroBot"
)

// avatarURL 返回一个可用的头像地址。
//
// 先问基座（get_user_avatar 由 NanoBot 实现）。基座答不出「这个 uid 的 openid」
// 时返回空串 —— 绝不能拿 uid 当 QQ 号去拼 qlogo，官方机器人拿到的 uid 是
// crc64 的 IID，拼出来是张不存在的图。
//
// 只有在非 NanoBot 后端（找不到 Bot 实例，例如 OneBot）时才用上游的 QQ 号拼法。
func avatarURL(ctx *zero.Ctx, uid int64) string {
	if r := ctx.CallAction("get_user_avatar", zero.Params{"user_id": uid}); r.Status != "failed" {
		if u := r.Data.Get("url").String(); u != "" {
			return u
		}
	}
	if _, ok := nb.BotOf(ctx.Event.SelfID); ok {
		return ""
	}
	return "https://q4.qlogo.cn/g?b=qq&nk=" + strconv.FormatInt(uid, 10) + "&s=640"
}

// avatarMarkdown 生成内嵌头像的 markdown 片段；拿不到可用头像时返回空串，
// 调用方据此干脆不出图，而不是塞一个坏链接。
func avatarMarkdown(ctx *zero.Ctx, uid int64, name string) string {
	u := avatarURL(ctx, uid)
	if u == "" {
		return ""
	}
	return nb.MarkdownImage(nameOr(name), u, 200, 200) + "\n\n"
}

// nameOr 昵称兜底：缓存里没有名字时别让回复出现空的 **。
func nameOr(name string) string {
	if strings.TrimSpace(name) == "" {
		return "群友"
	}
	return name
}
