// Package gif 制图
package gif

import (
	"encoding/base64"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	"github.com/FloatTech/floatbox/file"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

var (
	errMu    sync.Mutex
	errShown = map[int64]time.Time{}

	cmd      = make([]string, 0)
	datapath string
	cmdMap   = map[string]func(cc *context, args ...string) (string, error){
		"搓":      cuo,
		"冲":      xqe,
		"摸":      mo,
		"拍":      pai,
		"丢":      diu,
		"吃":      chi,
		"敲":      qiao,
		"啃":      ken,
		"蹭":      ceng,
		"爬":      pa,
		"撕":      si,
		"灰度":     grayscale,
		"上翻":     flipV,
		"下翻":     flipV,
		"左翻":     flipH,
		"右翻":     flipH,
		"反色":     invert,
		"浮雕":     convolve3x3,
		"打码":     blur,
		"负片":     invertAndGrayscale,
		"旋转":     rotate,
		"变形":     deformation,
		"亲":      kiss,
		"结婚申请":   marriage,
		"结婚登记":   marriage,
		"阿尼亚喜欢":  anyasuki,
		"像只":     alike,
		"我永远喜欢":  alwaysLike,
		"永远喜欢":   alwaysLike,
		"像样的亲亲":  decentKiss,
		"国旗":     chinaFlag,
		"不要靠近":   dontTouch,
		"万能表情":   universal,
		"空白表情":   universal,
		"采访":     interview,
		"需要":     need,
		"你可能需要":  need,
		"这像画吗":   paint,
		"小画家":    painter,
		"完美":     perfect,
		"玩游戏":    playGame,
		"出警":     police,
		"警察":     police1,
		"舔":      prpr,
		"舔屏":     prpr,
		"prpr":   prpr,
		"安全感":    safeSense,
		"精神支柱":   support,
		"想什么":    thinkwhat,
		"墙纸":     wallpaper,
		"为什么at我": whyatme,
		"交个朋友":   makeFriend,
		"打工人":    backToWork,
		"继续干活":   backToWork,
		"兑换券":    coupon,
		"注意力涣散":  distracted,
		"垃圾桶":    garbage,
		"垃圾":     garbage,
		"捶":      thump,
		"啾啾":     jiujiu,
		"2敲":     knock,
		"听音乐":    listenMusic,
		"永远爱你":   loveYou,
		"2拍":     pat,
		"顶":      jackUp,
		"捣":      pound,
		"打拳":     punch,
		"滚":      roll,
		"吸":      suck,
		"嗦":      suck,
		"扔":      throw,
		"锤":      hammer,
		"紧贴":     tightly,
		"紧紧贴着":   tightly,
		"转":      turn,
		"蒙蔽":     mengbi,
		"踩":      cai,
		"好玩":     haowan,
		"2转":     whirl,
		"2滚":     push,
		"踢球":     tiqiu,
		"2舔":     lick,
		"可莉吃":    klee,
		"胡桃啃":    hutaoken,
		"怀":      huai,
		"砰":      peng,
		"你犯法了":   fanfa,
		"炖":      dun,
		"2蹭":     ceng2,
		"诶嘿":     eihei,
		"膜拜":     worship,
		"吞":      ci,
		"揍":      zou,
		"给我变":    bian,
		"玩一下":    van,
		"不要看":    neko,
		"小天使":    xiaotianshi,
		"你的":     youer,
		"我老婆":    nowife,
		"远离":     yuanli,
		"抬棺":     taiguan,
		"一直":     alwaysDoGif,
	}
)

func init() { // 插件主体
	for k := range cmdMap {
		cmd = append(cmd, k)
	}
	en := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "制图",
		Help: "**命令必须以 @某人 / 图片 / 5-11 位QQ号 结尾**，例如：摸 @某人、你的 老婆真棒 @某人\n" +
			"下为制图命令:\n" +
			"- 搓|- 冲|- 摸|-拍|- 丢|- 吃|- 敲|- 啃|- 蹭|- 爬|- 撕\n" +
			"- 吸|- 嗦|- 扔|- 锤|- 紧贴|紧紧贴着|- 转|- 抬棺|- 远离\n" +
			"- 揍|- 吞|- 膜拜|- 诶嘿|- 2蹭|- 你犯法了|- 砰|- 注意力涣散\n" +
			"- 2敲|- 听音乐|- 永远爱你|- 2拍|- 顶|- 捣|- 打拳|- 滚\n" +
			"- 灰度|- 上翻|- 下翻|- 左翻|- 右翻|- 反色|- 浮雕|- 打码\n" +
			"- 负片|- 旋转|- 变形|- 亲|- 结婚申请|结婚登记|- 阿尼亚喜欢XXX\n" +
			"- 像只|- 我永远喜欢XXX|- 像样的亲亲|- 国旗|- 不要靠近\n" +
			"- 蒙蔽|- 踩|- 好玩|- 2转|- 踢球|- 2舔|- 可莉吃|- 胡桃啃|- 怀\n" +
			"- 小画家|- 完美|- 玩游戏|- 出警|- 警察|- 舔|舔屏|prpr\n" +
			"- 安全感|- 精神支柱|- 想什么|- 墙纸|- 为什么at我|- 交个朋友\n" +
			"- 打工人|- 继续干活|- 兑换券|- 炖|- 垃圾桶|- 垃圾|- 捶|- 啾啾\n" +
			"- 我老婆|- 小天使XXX|- 你的XXX|- 不要看|- 玩一下XXX|- 给我变\n" +
			"- 万能表情|- 空白表情|- 采访|- 需要|- 你可能需要|- 这像画吗\n" +
			"- 一直(支持动图)\n" +
			"例: 你的 老婆真棒  /  摸 @某人  /  摸 <图片>\n" +
			"文字可选的命令: 你的 小天使 阿尼亚喜欢 我永远喜欢 永远喜欢 玩一下 像只 采访\n" +
			"   （可写「你的老婆真棒」，也可只 @某人/发图，文字走默认）\n" +
			"Tips: XXX 是限制长度的任何文字；也可以用「编号」当目标\n" +
			"对Bot使用为 @Bot 你的 老婆真棒",
		PrivateDataFolder: "gif",
	}).ApplySingle(ctxext.DefaultSingle)
	datapath = file.BOTPATH + "/" + en.DataFolder()
	// 长命令优先：先匹配"永远喜欢"再匹配"喜欢"，避免被短词截断
	sort.Slice(cmd, func(i, j int) bool { return len(cmd[i]) > len(cmd[j]) })
	// 目标解析：官方 API 的消息里 @ 是 at 段、图片是 image 段，
	// 上游那种 `[CQ:at,qq=123456]` / `[CQ:image,file=<md5>]` 正则在这里匹配不到。
	// 所以规则只认命令词，目标在处理器里从段里取。
	en.On("message", gifRule).SetBlock(true).Handle(func(ctx *zero.Ctx) {
		keyword, rest, ok := matchGifCommand(ctx)
		if !ok {
			return
		}

		bot, ok := nb.BotOf(ctx.Event.SelfID)
		if !ok {
			ctx.SendChain(message.Text("ERROR: 拿不到机器人实例"))
			return
		}

		// 1) 目标只认消息末尾的 @某人 / 图片 / 数字（gifRule 已校验）。
		targetUID, imageRef, _ := gifTarget(ctx)

		// 2) 目标头像 URL：优先用户发来的图，其次 openid 头像，最后用发送者
		selfURL := bot.AvatarOf(ctx.Event.UserID)
		targetURL := selfURL
		if imageRef != "" {
			targetURL = imageRef
		} else if targetUID != 0 {
			if u := bot.AvatarOf(targetUID); u != "" {
				targetURL = u
			}
		}

		c := newContext(ctx.Event.UserID, targetUID)
		if err := c.prepareFromURLs(targetURL, selfURL); err != nil {
			logrus.Warnf("[gif] %s 取头像失败: %v（target=%q self=%q）", keyword, err, targetURL, selfURL)
			replyError(ctx, keyword, err)
			return
		}

		// 3) 参数：命令词之后的文字
		//
		// 至少给占位一个元素：不少绘制函数写的是 args[0]==""（依赖默认文案），
		// 不给元素会直接 index out of range 崩在 handler 里。
		// 目标若是末尾的 QQ 号/编号，不能混进文案参数。
		if imageRef == "" {
			if m := numTailRE.FindStringSubmatch(rest); m != nil {
				rest = strings.TrimSpace(strings.TrimSuffix(rest, m[1]))
			}
		}
		argslist := strings.Fields(rest)
		if len(argslist) == 0 {
			argslist = []string{""}
		}
		picurl, err := cmdMap[keyword](c, argslist...)
		if err != nil {
			logrus.Warnf("[gif] %s 生成失败: %v", keyword, err)
			replyError(ctx, keyword, err)
			return
		}
		// 本地路径（file:///）交给 OneBot 端会被拼成 /C:/... 而 ENOENT，
		// 统一读成 base64 再发（社区修复版同样的处理）。
		if strings.HasPrefix(picurl, "file:///") {
			data, rerr := os.ReadFile(strings.TrimPrefix(picurl, "file:///"))
			if rerr != nil {
				logrus.Warnf("[gif] %s 读取结果失败: %v", keyword, rerr)
				replyError(ctx, keyword, rerr)
				return
			}
			picurl = "base64://" + base64.StdEncoding.EncodeToString(data)
		}
		ctx.SendChain(message.Image(picurl))
	})
}

// replyError 把失败原因回给用户，但同一群里 30 秒内只提示一次，避免刷屏。
func replyError(ctx *zero.Ctx, keyword string, err error) {
	gid := ctx.Event.GroupID
	errMu.Lock()
	last, ok := errShown[gid]
	show := !ok || time.Since(last) > 30*time.Second
	if show {
		errShown[gid] = time.Now()
	}
	errMu.Unlock()
	if !show {
		return
	}
	msg := "生成失败：" + err.Error()
	if strings.Contains(err.Error(), "status code: 4") {
		msg += "（素材下载失败，请稍后再试）"
	}
	ctx.SendChain(message.Text(msg))
}

// tightTextCmds 允许"命令词 + 文字"紧贴书写（不强制空格），例如「你的老婆真棒」。
//
// 只对这几个多字命令开放：它们本来就设计成 XXX 是文字参数；
// 单字命令（吃/扔/顶/滚…）如果也放开紧贴，日常说话会大面积误触发。
var tightTextCmds = map[string]bool{
	"你的":    true,
	"小天使":   true,
	"阿尼亚喜欢": true,
	"我永远喜欢": true,
	"永远喜欢":  true,
	"玩一下":   true,
	"像只":    true,
	"采访":    true,
}

// gifRule 判断一条消息是不是制图指令。
//
// 上游 ZeroBot-Plugin 的正则要求消息**以 @/图片/数字结尾**，所以"吃饭了"不会
// 触发；本基座的消息里 @ 与图片是独立的消息段，正则看不到它们，于是移植时
// 退化成了"纯前缀匹配"——任何以"吃/扔/顶/你的/需要"开头的句子都会被当成
// 制图指令，还会因为缺参数 panic。
//
// 这里的规则：
//  1. 跳过开头的 @机器人 段；
//  2. 命令词必须出现在文本开头；
//  3. 命令词后面必须紧跟 **结尾或空白**（"你的 老婆真棒"）；
//  4. 例外：@了别人/带了图片的消息允许"你的老婆真棒"这种紧贴写法——
//     此时消息里已经有明确目标，误触发的概率很低。
func gifRule(ctx *zero.Ctx) bool {
	if _, _, ok := matchGifCommand(ctx); !ok {
		return false
	}
	// 与上游一致：消息必须以 @某人 / 图片 / 5-11 位数字结尾才触发，
	// 否则"你的意思是…"这类正常聊天会被误判成制图指令。
	_, _, ok := gifTarget(ctx)
	return ok
}

var numTailRE = regexp.MustCompile(`(?:^|\s)(\d{5,11})$`)

// gifTarget 取消息末尾的目标：at（非机器人自己）/ 图片 / 5-11 位数字。
func gifTarget(ctx *zero.Ctx) (uid int64, img string, ok bool) {
	segs := ctx.Event.Message
	if len(segs) == 0 {
		return 0, "", false
	}
	last := segs[len(segs)-1]
	switch last.Type {
	case "image":
		f := last.Data["file"]
		if f == "" {
			f = last.Data["url"]
		}
		return 0, f, f != ""
	case "at":
		id, _ := strconv.ParseInt(last.Data["qq"], 10, 64)
		if id != 0 && id != ctx.Event.SelfID {
			return id, "", true
		}
	}
	for i := len(segs) - 1; i >= 0; i-- {
		if segs[i].Type != "text" {
			continue
		}
		m := numTailRE.FindStringSubmatch(strings.TrimSpace(segs[i].Data["text"]))
		if m != nil {
			id, _ := strconv.ParseInt(m[1], 10, 64)
			return id, "", id != 0
		}
		break
	}
	return 0, "", false
}

// matchGifCommand 解析出命令词和后面的文字。
func matchGifCommand(ctx *zero.Ctx) (keyword, rest string, ok bool) {
	var text string
	for _, seg := range ctx.Event.Message {
		switch seg.Type {
		case "at", "image":
			// 目标（@某人 / 图片）在分发阶段统一从消息段里取，这里只跳过
			continue
		case "text":
			if text == "" {
				text = seg.Data["text"]
			}
			continue
		}
	}
	text = strings.TrimLeft(text, " ")
	if text == "" {
		return "", "", false
	}
	for _, c := range cmd {
		if !strings.HasPrefix(text, c) {
			continue
		}
		r := text[len(c):]
		switch {
		case r == "":
			// "摸" / "摸 @某人" / "摸 <图片>"
			return c, "", true
		case strings.HasPrefix(r, " ") || strings.HasPrefix(r, "\u3000") || strings.HasPrefix(r, "\t"):
			return c, strings.TrimSpace(r), true
		case tightTextCmds[c]:
			// 「你的老婆真棒」：这几个命令的文字本来就跟在命令词后面写
			return c, strings.TrimSpace(r), true
		}
		return "", "", false
	}
	return "", "", false
}
