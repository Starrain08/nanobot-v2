// Package xiaotu 抽取今日小土
package xiaotu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	nb "github.com/FloatTech/NanoBot/v2/internal"

	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	fcext "github.com/FloatTech/floatbox/ctxext"
	"github.com/FloatTech/floatbox/file"
	sql "github.com/FloatTech/sqlite"

	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
	log "github.com/sirupsen/logrus"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

// drawrecord 抽取记录表，首个字段为主键
type drawrecord struct {
	UserID int64  // 用户 QQ 号
	Date   string // 上次抽取日期，格式 YYYYMMDD
}

// xiaotuDB 抽取记录数据库
type xiaotuDB struct {
	sync.RWMutex
	db sql.Sqlite
}

// namedataFileName 数据目录下记录每张图片名字的 JSON 文件名
const namedataFileName = "namedata.json"

var (
	en = control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "抽取今日小土",
		Help: "- 抽小土 | 今日小土 | 抽取今日小土\n" +
			"每天限抽一次，零点刷新 CD",
		PrivateDataFolder: "xiaotu",
	}).ApplySingle(ctxext.DefaultSingle)

	// dataFolder 本插件数据目录的绝对路径，即 data/xiaotu/
	dataFolder = file.BOTPATH + "/" + en.DataFolder()

	records = &xiaotuDB{}

	initDB = fcext.DoOnceOnSuccess(func(ctx *zero.Ctx) bool {
		records.db = sql.New(dataFolder + "drawrecord.db")
		if err := records.db.Open(time.Hour); err != nil {
			ctx.SendChain(message.Text("[xiaotu] ERROR: ", err))
			return false
		}
		if err := records.db.Create("drawrecord", &drawrecord{}); err != nil {
			ctx.SendChain(message.Text("[xiaotu] ERROR: ", err))
			return false
		}
		return true
	})
)

func init() {
	en.OnFullMatchGroup([]string{"抽小土", "今日小土", "抽取今日小土", "抽今日小土"}, initDB).SetBlock(true).
		Limit(ctxext.LimitByUser).Handle(func(ctx *zero.Ctx) {
		uid := ctx.Event.UserID
		today := time.Now().Format("20060102")

		// 检查今天是否已经抽过
		drawn, err := records.drawnToday(uid, today)
		if err != nil {
			ctx.SendChain(message.Text("[xiaotu] ERROR: ", err))
			return
		}
		if drawn {
			// 同一天同一用户结果固定，重新生成今天的结果并一并返回
			idx, name, imgFile, data, err := pickImage(uid)
			if err != nil {
				ctx.SendChain(message.Reply(ctx.Event.MessageID),
					message.Text("今天已经抽过小土啦，距零点刷新还有 ", untilMidnight(), " 哦~"))
				return
			}
			footer := "今天已经抽过啦，这是你今天的抽取结果。\n\n> 距零点刷新还有 " + untilMidnight()
			ctx.SendChain(markdownReply(ctx, idx, name, footer, imgFile, data)...)
			return
		}

		// 抽取今日小土（同一天同一用户结果固定）
		idx, name, imgFile, data, err := pickImage(uid)
		if err != nil {
			ctx.SendChain(message.Text("[xiaotu] ERROR: ", err))
			return
		}

		// 记录本次抽取
		if err := records.markDrawn(uid, today); err != nil {
			ctx.SendChain(message.Text("[xiaotu] ERROR: ", err))
			return
		}

		ctx.SendChain(markdownReply(ctx, idx, name, "每日零点刷新，明天再来抽取。", imgFile, data)...)
	})
}

// drawnToday 判断用户今天是否已经抽过
func (d *xiaotuDB) drawnToday(uid int64, today string) (bool, error) {
	d.Lock()
	defer d.Unlock()
	if !d.db.CanFind("drawrecord", "WHERE UserID = ?", uid) {
		return false, nil
	}
	var rec drawrecord
	if err := d.db.Find("drawrecord", &rec, "WHERE UserID = ?", uid); err != nil {
		return false, err
	}
	return rec.Date == today, nil
}

// markDrawn 记录用户今天已抽过（PK 相同会覆盖）
func (d *xiaotuDB) markDrawn(uid int64, today string) error {
	d.Lock()
	defer d.Unlock()
	return d.db.Insert("drawrecord", &drawrecord{UserID: uid, Date: today})
}

// pickImage 从数据目录中取出该用户今天的图片及其名字
func pickImage(uid int64) (idx int, name, filename string, data []byte, err error) {
	imgs, err := listImages()
	if err != nil {
		return
	}
	if len(imgs) == 0 {
		return 0, "", "", nil, errors.New("图片包为空，请检查 data/xiaotu 目录")
	}
	// 名字加载失败不影响抽取，仅不展示名字
	names, err := loadNames()
	if err != nil {
		log.Warnln("[xiaotu] 加载 OCR 名字文件失败:", err)
	}
	idx = fcext.RandSenderPerDayN(uid, len(imgs))
	filename = imgs[idx]
	data, err = os.ReadFile(filepath.Join(dataFolder, filename))
	if err != nil {
		return
	}
	name = names[filename]
	return
}

// listImages 返回数据目录下按编号升序排列的图片文件名列表
func listImages() ([]string, error) {
	entries, err := os.ReadDir(dataFolder)
	if err != nil {
		return nil, err
	}
	imgs := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(strings.ToLower(name), ".png") {
			imgs = append(imgs, name)
		}
	}
	sort.Slice(imgs, func(i, j int) bool {
		ni, ei := strconv.Atoi(strings.TrimSuffix(strings.ToLower(imgs[i]), ".png"))
		nj, ej := strconv.Atoi(strings.TrimSuffix(strings.ToLower(imgs[j]), ".png"))
		if ei == nil && ej == nil && ni != nj {
			return ni < nj
		}
		return imgs[i] < imgs[j]
	})
	return imgs, nil
}

// loadNames 解析数据目录下的 namedata.json，返回 图片文件名 -> 名字 的映射
func loadNames() (map[string]string, error) {
	data, err := os.ReadFile(filepath.Join(dataFolder, namedataFileName))
	if err != nil {
		return nil, err
	}
	names := make(map[string]string)
	if err := json.Unmarshal(data, &names); err != nil {
		return nil, err
	}
	return names, nil
}

// markdownReply 组装一条 markdown 回复：能拿到 qqbot-media:// 引用就把图片
// 画进正文（一条消息），拿不到时退回"markdown 文本 + 单独发图片"。
func markdownReply(ctx *zero.Ctx, idx int, name, footer, filename string, data []byte) []message.Segment {
	imgURL := resolveImageURL(ctx, filename, data)
	w, h := markdownSizeHint(data)
	md := drawMarkdown(idx, name, footer, imgURL, w, h)
	out := []message.Segment{
		message.Reply(ctx.Event.MessageID),
		nb.MarkdownSegment(md),
	}
	if imgURL == "" {
		out = append(out, message.ImageBytes(data))
	}
	return out
}

// resolveImageURL 把本地图片上传成平台素材，拿到 qqbot-media:// 引用。
func resolveImageURL(ctx *zero.Ctx, filename string, data []byte) string {
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		return ""
	}
	c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	url, err := bot.ResolveMediaImage(c, filename, data)
	if err != nil {
		log.Warnln("[xiaotu] 图片上传素材库失败，退回单独发送:", err)
		return ""
	}
	return url
}

// drawMarkdown 组装 markdown 版抽取结果。
//
// 用 markdown 回复是有意为之：官方机器人支持 msg_type=2，这里顺便当作
// markdown 能力的实际检验通道（文本与图片会被拆成两条消息，图片紧随其后）。
// markdownSizeHint 按原图比例算出 markdown 里要写的宽高。
//
// 之前写死 800×600，所有图都被拉成 4:3 —— 小土的图比例各不相同，看起来就是
// "变形"。这里读真实尺寸，宽度上限 800、高度等比缩放；读不出来就不写尺寸，
// 交给客户端按原图渲染。
func markdownSizeHint(data []byte) (w, h int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0
	}
	const maxWidth = 800
	if cfg.Width <= maxWidth {
		return cfg.Width, cfg.Height
	}
	return maxWidth, cfg.Height * maxWidth / cfg.Width
}

func drawMarkdown(idx int, name, footer, imgURL string, w, h int) string {
	var b strings.Builder
	b.WriteString("## 今日小土\n\n")
	b.WriteString("**第 ")
	b.WriteString(strconv.Itoa(idx + 1))
	b.WriteString(" 张**")
	if name != "" {
		b.WriteString(" · ")
		b.WriteString(name)
	}
	if imgURL != "" {
		b.WriteString("\n\n")
		b.WriteString(nb.MarkdownImage("小土", imgURL, w, h))
	}
	b.WriteString("\n\n> ")
	b.WriteString(footer)
	return b.String()
}

// drawResultText 组装抽取结果的描述文本（保留给需要纯文本的场合）
func drawResultText(idx int, name string) string {
	text := "今日小土 · 第 " + strconv.Itoa(idx+1) + " 张"
	if name != "" {
		text += " · " + name
	}
	return text
}

// untilMidnight 返回距离下一个零点的时长
func untilMidnight() string {
	now := time.Now()
	next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
	d := next.Sub(now)
	if d <= 0 {
		d = 24 * time.Hour
	}
	return d.Round(time.Minute).String()
}
