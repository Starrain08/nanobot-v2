// Package aifalse 机器人自检，移植自 ZeroBot-Plugin/plugin/aifalse。
//
// 与上游的差异只在数据来源：
//   - 系统信息（CPU / 内存 / 磁盘 / 开机时长 / 平台）直接用 gopsutil 读本机，
//     不经过任何 QQ 接口——上游用的 OneBot get_status / get_friend_list 在
//     官方 API 下不存在，但"服务器状态"这件事本来就不该问平台；
//   - 收发计数换成基座自己的 Telemetry（同样是本地数据）；
//   - 背景图沿用上游：https://pic.re/image 解析真实地址后下载，按天缓存，
//     下载失败就退回渐变底，绝不因为图床抽风导致自检不可用。
package aifalse

import (
	"fmt"
	"image/color"
	"strings"

	"golang.org/x/image/font"
	"image"
	"runtime"
	"strconv"
	"time"

	"github.com/FloatTech/floatbox/file"
	"github.com/FloatTech/gg"
	"github.com/FloatTech/gg/factory"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
	"github.com/FloatTech/zbputils/img/text"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
)

var bootAt = time.Now()

func init() {
	engine := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "自检, 全局限速",
		Help: "- 查询计算机当前活跃度: [检查身体 | 自检 | 启动自检 | 系统状态]\n" +
			"- 设置默认限速为每 m [分钟 | 秒] n 次触发\n",
	})

	// 恢复上次设置的默认限速
	if c, ok := control.Lookup("aifalse"); ok {
		m := c.GetData(0)
		n := (m >> 16) & 0xffff
		m &= 0xffff
		if m != 0 && n != 0 {
			ctxext.SetDefaultLimiterManagerParam(time.Duration(m)*time.Second, int(n))
		}
	}

	engine.OnFullMatchGroup([]string{"检查身体", "自检", "启动自检", "系统状态"}, zero.AdminPermission).
		SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			img, err := draw(ctx)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			data, err := factory.ToBytes(img)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			if id := ctx.SendChain(message.ImageBytes(data)); id.ID() == 0 {
				ctx.SendChain(message.Text("ERROR: 可能被风控了"))
			}
		})

	engine.OnRegex(`^设置默认限速为每\s*(\d+)\s*(分钟|秒)\s*(\d+)\s*次触发$`, zero.SuperUserPermission).
		SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			c, ok := ctx.State["manager"].(*ctrl.Control[*zero.Ctx])
			if !ok {
				ctx.SendChain(message.Text("ERROR: no such plugin"))
				return
			}
			matched := ctx.State["regex_matched"].([]string)
			m, err := strconv.ParseInt(matched[1], 10, 64)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			if matched[2] == "分钟" {
				m *= 60
			}
			if m >= 65536 || m <= 0 {
				ctx.SendChain(message.Text("ERROR: interval too big"))
				return
			}
			n, err := strconv.ParseInt(matched[3], 10, 64)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			if n >= 65536 || n <= 0 {
				ctx.SendChain(message.Text("ERROR: burst too big"))
				return
			}
			ctxext.SetDefaultLimiterManagerParam(time.Duration(m)*time.Second, int(n))
			if err := c.SetData(0, (m&0xffff)|((n<<16)&0xffff0000)); err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			ctx.SendChain(message.Text("设置默认限速为每", m, "秒触发", n, "次"))
		})
}

// draw 从当前群上下文取数据，交给 drawCard 出图。
func draw(ctx *zero.Ctx) (image.Image, error) {
	name := "bot"
	if len(zero.BotConfig.NickName) > 0 && zero.BotConfig.NickName[0] != "" {
		name = zero.BotConfig.NickName[0]
	}
	var tel *nb.Telemetry
	if bot, ok := nb.BotOf(ctx.Event.SelfID); ok {
		t := bot.Telemetry()
		tel = &t
	}
	return drawCard(name, tel, groupMsgs(ctx))
}

// drawCard 画自检卡。
//
// 上半部分是三个（或更多）环形带：CPU、内存、以及每个磁盘分区；
// 下半部分是文本明细。背景与上游同源（pic.re），取不到时用随包素材兜底。
func drawCard(name string, tel *nb.Telemetry, groupMsgCount int64) (image.Image, error) {
	const (
		w        = 760.0
		pad      = 28.0
		ringW    = 170.0 // 每个环形带占的宽度
		ringBoxH = 176.0 // 环形带那一行的高度
		rowH     = 44.0
		rowGap   = 10.0
		perRow   = 4
	)

	si := readSysInfo()

	// 环形带数据：CPU、内存，然后是每个分区
	type gauge struct {
		label string // 名称
		sub   string // 次要说明（容量）
		pct   float64
	}
	gauges := []gauge{
		{
			label: "CPU",
			sub:   strconv.Itoa(runtime.NumCPU()) + " cores",
			pct:   si.CPUPercent / 100,
		},
		{
			label: "Memory",
			sub:   compactBytes(si.MemUsed) + " / " + compactBytes(si.MemTotal),
			pct:   ratio(si.MemUsed, si.MemTotal),
		},
	}
	// GPU 利用率只有 nvidia-smi 才拿得到；拿不到就只把型号写进信息表。
	if si.GPU.known() && si.GPU.HasUtil {
		sub := "GPU"
		if si.GPU.MemTotal > 0 {
			sub = compactBytes(si.GPU.MemUsed) + " / " + compactBytes(si.GPU.MemTotal)
		}
		gauges = append(gauges, gauge{
			label: "GPU",
			sub:   sub,
			pct:   si.GPU.Util / 100,
		})
	}

	ok := tel != nil
	rows := [][2]string{
		{"开机时长", humanDuration(si.Uptime)},
		{"平台", dash(si.Platform)},
		{"主机名", dash(si.Hostname)},
	}
	if si.CPUTemp > 0 {
		rows = append(rows, [2]string{"CPU 温度", strconv.Itoa(int(si.CPUTemp)) + "°C"})
	}
	if g := si.GPU; g.known() {
		rows = append(rows, [2]string{"显卡", dash(g.Name)})
		extra := ""
		if g.MemTotal > 0 {
			// Windows 的 AdapterRAM 只给总量，且是 32 位字段（>4G 会失真），
			// 拿不到已用量时就别显示 "0B/…" 这种误导信息。
			if g.MemUsed > 0 {
				extra = " · 显存 " + compactBytes(g.MemUsed) + "/" + compactBytes(g.MemTotal)
			} else {
				extra = " · 显存 " + compactBytes(g.MemTotal)
			}
		}
		if g.Temp > 0 {
			extra += " · " + strconv.Itoa(int(g.Temp)) + "°C"
		}
		if g.Driver != "" {
			extra += " · 驱动 " + g.Driver
		}
		if extra != "" {
			rows = append(rows, [2]string{"GPU 状态", strings.TrimPrefix(extra, " · ")})
		}
	}
	if ok {
		rows = append(rows,
			[2]string{"收到事件", intStr(tel.Events)},
			[2]string{"发送成功", intStr(tel.SendsOK)},
			[2]string{"发送失败", intStr(tel.SendsFailed)},
			[2]string{"本群消息", intStr(groupMsgCount)},
			[2]string{"传输方式", tel.Transport + " / intents " + strconv.Itoa(tel.Intents)},
		)
	} else {
		rows = append(rows, [2]string{"本群消息", intStr(groupMsgCount)})
	}
	rows = append(rows,
		[2]string{"Goroutine", strconv.Itoa(runtime.NumGoroutine())},
		[2]string{"进程内存", humanBytes(runtimeMem())},
		[2]string{"Go 版本", runtime.Version()},
	)

	ringRows := (len(gauges) + perRow - 1) / perRow
	// 磁盘条：每条 barH 高；分区多时整体变高，不做滚动。
	const barH = 56.0
	diskH := 0.0
	if len(si.Disks) > 0 {
		diskH = 14 + float64(len(si.Disks))*barH
	}
	h := pad + 52 + float64(ringRows)*ringBoxH + diskH + float64(len(rows))*(rowH+rowGap) + pad

	dc := gg.NewContext(int(w), int(h))
	drawBackground(dc, w, h, background())

	// 标题区上暗下亮，避免浅色背景上标题看不清
	scrim := gg.NewLinearGradient(0, 0, 0, 96)
	scrim.AddColorStop(0, mustColor("#000000b4"))
	scrim.AddColorStop(1, mustColor("#00000000"))
	dc.SetFillStyle(scrim)
	dc.DrawRectangle(0, 0, w, 96)
	dc.Fill()

	titleFace, err := fontFace(34)
	if err != nil {
		return nil, err
	}
	dc.SetFontFace(titleFace)
	dc.SetRGB255(255, 255, 255)
	dc.DrawStringAnchored(name+" · 自检", pad, pad+16, 0, 0.5)

	bigFace, err := fontFace(24)
	if err != nil {
		return nil, err
	}
	smallFace, err := fontFace(16)
	if err != nil {
		return nil, err
	}

	y := pad + 52
	for i, g := range gauges {
		col := i % perRow
		cx := pad + ringW/2 + float64(col)*ringW
		cy := y + 62
		drawRing(dc, cx, cy, 46, 12, g.pct, levelColor(g.pct))

		dc.SetFontFace(bigFace)
		dc.SetRGB255(255, 255, 255)
		dc.DrawStringAnchored(humanPercent(g.pct), cx, cy, 0.5, 0.5)

		dc.SetFontFace(smallFace)
		dc.SetRGBA255(235, 235, 245, 255)
		dc.DrawStringAnchored(g.label, cx, cy+72, 0.5, 0.5)
		dc.SetRGBA255(200, 200, 215, 255)
		dc.DrawStringAnchored(g.sub, cx, cy+94, 0.5, 0.5)
	}
	y += float64(ringRows) * ringBoxH

	// ---- 磁盘分区：横向条状（同第二张图的风格）----
	if len(si.Disks) > 0 {
		barFace, ferr := fontFace(18)
		if ferr == nil {
			dc.SetFontFace(barFace)
		}
		for _, d := range si.Disks {
			pct := ratio(d.Used, d.Total)
			drawDiskBar(dc, pad, y+4, w-pad*2, 40, diskLabel(d.Mount),
				compactBytes(d.Used)+" / "+compactBytes(d.Total), pct)
			y += barH
		}
		y += 14
	}

	face, err := fontFace(22)
	if err != nil {
		return nil, err
	}
	dc.SetFontFace(face)
	for i, r := range rows {
		if i%2 == 0 {
			dc.SetRGBA255(0, 0, 0, 78)
			dc.DrawRoundedRectangle(pad, y, w-pad*2, rowH, 10)
			dc.Fill()
		}
		dc.SetRGBA255(225, 225, 235, 255)
		dc.DrawStringAnchored(r[0], pad+18, y+rowH/2, 0, 0.5)
		dc.SetRGB255(255, 255, 255)
		dc.DrawStringAnchored(r[1], w-pad-18, y+rowH/2, 1, 0.5)
		y += rowH + rowGap
	}
	return dc.Image(), nil
}

// diskLabel 把挂载点缩短成适合环形带下方的标签。
func diskLabel(mount string) string {
	if mount == "" {
		return "disk"
	}
	// Windows 是 "C:" / "D:"，Linux 是 "/"、"/home"，都原样显示即可
	return mount
}

// compactBytes 用最紧凑形式表示容量：10.4G / 320G。
func compactBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return strconv.FormatUint(n, 10) + "B"
	}
	val := float64(n)
	for _, u := range []string{"K", "M", "G", "T", "P"} {
		val /= unit
		if val < unit {
			if val >= 100 {
				return strconv.FormatFloat(val, 'f', 0, 64) + u
			}
			return strconv.FormatFloat(val, 'f', 1, 64) + u
		}
	}
	return strconv.FormatFloat(val, 'f', 1, 64) + "E"
}

// drawRing 画一个环形进度条：底色环 + 从 12 点方向顺时针的进度弧。
func drawRing(dc *gg.Context, cx, cy, r, thick, pct float64, col color.Color) {
	if pct < 0 {
		pct = 0
	}
	if pct > 1 {
		pct = 1
	}
	dc.SetLineCapRound()

	dc.SetRGBA255(255, 255, 255, 45)
	dc.SetLineWidth(thick)
	dc.DrawCircle(cx, cy, r)
	dc.Stroke()

	if pct <= 0 {
		return
	}
	dc.SetColor(col)
	dc.SetLineWidth(thick)
	const start = -1.5707963267948966 // -90°：从 12 点开始
	dc.DrawArc(cx, cy, r, start, start+2*3.141592653589793*pct)
	dc.Stroke()
}

// levelColor 按占用率给颜色：绿 → 黄 → 红。
func levelColor(p float64) color.Color {
	switch {
	case p < 0.60:
		return color.NRGBA{R: 110, G: 205, B: 140, A: 255}
	case p < 0.85:
		return color.NRGBA{R: 242, G: 190, B: 92, A: 255}
	default:
		return color.NRGBA{R: 232, G: 96, B: 96, A: 255}
	}
}

// ratio 防除零。
func ratio(used, total uint64) float64 {
	if total == 0 {
		return 0
	}
	return float64(used) / float64(total)
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func uptimeOf(t *nb.Telemetry, ok bool) time.Duration {
	if ok && t.Uptime > 0 {
		return t.Uptime
	}
	return time.Since(bootAt)
}

func eventsOf(t *nb.Telemetry, ok bool) int64 {
	if !ok {
		return 0
	}
	return t.Events
}

func sendsOf(t *nb.Telemetry, ok, success bool) int64 {
	if !ok {
		return 0
	}
	if success {
		return t.SendsOK
	}
	return t.SendsFailed
}

func groupMsgs(ctx *zero.Ctx) int64 {
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		return 0
	}
	tel := bot.Telemetry()
	return tel.EventsByKey["GROUP_AT_MESSAGE_CREATE"] + tel.EventsByKey["GROUP_MESSAGE_CREATE"]
}

func runtimeMem() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.Sys
}

// fontFace 加载控制台同款字体（GlowSans），本地命中就不联网。
func fontFace(size float64) (font.Face, error) {
	data, err := file.GetLazyData(text.GlowSansFontFile, control.Md5File, true)
	if err != nil {
		return nil, err
	}
	return gg.ParseFontFace(data, size)
}

func mustColor(hex string) color.Color {
	r, g, b, a := gg.ParseHexColor(hex)
	return color.NRGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: uint8(a)}
}

func humanDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	if days > 0 {
		return fmt.Sprintf("%d 天 %d 小时 %d 分", days, hours, mins)
	}
	if hours > 0 {
		return fmt.Sprintf("%d 小时 %d 分", hours, mins)
	}
	return fmt.Sprintf("%d 分", mins)
}

func humanBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

func intStr(n int64) string { return strconv.FormatInt(n, 10) }

// drawDiskBar 画一条磁盘用量横条：左边分区名，中间进度条，右侧用量与百分比。
func drawDiskBar(dc *gg.Context, x, y, w, h float64, label, usage string, pct float64) {
	const labelW = 62.0
	const usageW = 250.0

	// 行背景
	dc.SetRGBA255(0, 0, 0, 78)
	dc.DrawRoundedRectangle(x, y, w, h, 10)
	dc.Fill()

	// 分区名
	face, err := fontFace(20)
	if err == nil {
		dc.SetFontFace(face)
	}
	dc.SetRGB255(255, 255, 255)
	dc.DrawStringAnchored(label, x+14, y+h/2, 0, 0.5)

	trackX := x + labelW
	trackW := w - labelW - usageW - 16
	if trackW < 40 {
		trackW = 40
	}
	trackY := y + h/2 - 8
	// 轨道
	dc.SetRGBA255(255, 255, 255, 46)
	dc.DrawRoundedRectangle(trackX, trackY, trackW, 16, 8)
	dc.Fill()
	// 进度
	fill := trackW * clamp01(pct)
	if fill > 3 {
		c := levelColor(pct)
		dc.SetColor(c)
		dc.DrawRoundedRectangle(trackX, trackY, fill, 16, 8)
		dc.Fill()
	}

	// 用量 + 百分比
	if small, e := fontFace(18); e == nil {
		dc.SetFontFace(small)
	}
	dc.SetRGBA255(240, 240, 248, 255)
	dc.DrawStringAnchored(usage+" · "+humanPercent(pct), x+w-14, y+h/2, 1, 0.5)
}

// clamp01 把比例限制在 [0,1]。
func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
