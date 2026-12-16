// Package fortune 每日运势 / 抽签。
//
// 移植自 ZeroBot-Plugin：
//   - 数据（text.json、底图 zip、字体）走基座 zbpdata 的多镜像竞速缓存；
//   - 底图 zip 首次约 28MB，生成放到 goroutine 里做，先回一句"少女祈祷中..."，
//     避免卡住 ZeroBot 的处理器超时；
//   - 生成的运势图用 message.ImageBytes 发送（官方接口需要上传，不能走本地路径）。
package fortune

import (
	"archive/zip"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"image"
	"io"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FloatTech/gg" // 注册 jpg png gif
	"github.com/FloatTech/gg/factory"
	"github.com/sirupsen/logrus"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
	"github.com/wdvxdr1123/ZeroBot/utils/helper"

	nbdata "github.com/FloatTech/NanoBot/v2/internal/zbpdata"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	fcext "github.com/FloatTech/floatbox/ctxext"
	"github.com/FloatTech/floatbox/math"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
)

const (
	images    = "data/Fortune/"
	omikujson = "data/Fortune/text.json"
	cache     = images + "cache/"
)

var (
	table = [...]string{"车万", "DC4", "爱因斯坦", "星空列车", "樱云之恋", "富婆妹", "李清歌", "公主连结", "原神", "明日方舟", "碧蓝航线", "碧蓝幻想", "战双", "阴阳师", "赛马娘", "东方归言录", "奇异恩典", "夏日口袋", "ASoul", "Hololive"}
	index = make(map[string]uint8)

	dataMu   sync.Mutex
	omikujis []map[string]string
	fontdata []byte
)

func init() {
	en := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "每日运势",
		Help: "- 运势 | 抽签\n" +
			"- 设置底图为[车万 | DC4 | 爱因斯坦 | 星空列车 | 樱云之恋 | 富婆妹 | 李清歌 | 公主连结 | 原神 | 明日方舟 | 碧蓝航线 | 碧蓝幻想 | 战双 | 阴阳师 | 赛马娘 | 东方归言录 | 奇异恩典 | 夏日口袋 | ASoul | Hololive]",
		PublicDataFolder: "Fortune",
	})
	_ = os.RemoveAll(cache)
	if err := os.MkdirAll(cache, 0o755); err != nil {
		panic(err)
	}
	for i, s := range table {
		index[s] = uint8(i)
	}

	// 启动 10 秒后把全部底图 zip 缓存到 data/Fortune（默认开启，NB_NO_PREFETCH=1 关闭）。
	go func() {
		time.Sleep(10 * time.Second)
		prefetchBackgrounds()
	}()

	en.OnRegex(`^设置底图\s?(.*)`).SetBlock(true).Handle(func(ctx *zero.Ctx) {
		gid := ctx.Event.GroupID
		if gid <= 0 {
			gid = -ctx.Event.UserID
		}
		i, ok := index[ctx.State["regex_matched"].([]string)[1]]
		if ok {
			c, ok := ctx.State["manager"].(*ctrl.Control[*zero.Ctx])
			if ok {
				if err := c.SetData(gid, int64(i)&0xff); err != nil {
					ctx.SendChain(message.Text("设置失败:", err))
					return
				}
				ctx.SendChain(message.Text("设置成功~"))
				return
			}
			ctx.SendChain(message.Text("设置失败: 找不到插件"))
			return
		}
		ctx.SendChain(message.Text("没有这个底图哦～"))
	})

	en.OnFullMatchGroup([]string{"运势", "抽签"}).Limit(ctxext.LimitByGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			ctx.SendChain(message.Text("少女祈祷中..."))
			go func() {
				defer func() {
					if r := recover(); r != nil {
						logrus.Errorf("[fortune] panic: %v", r)
					}
				}()
				if err := ensureData(); err != nil {
					ctx.SendChain(message.Text("ERROR: ", err))
					return
				}
				kind := "车万"
				gid := ctx.Event.GroupID
				if gid <= 0 {
					gid = -ctx.Event.UserID
				}
				c, ok := ctx.State["manager"].(*ctrl.Control[*zero.Ctx])
				if ok {
					v := uint8(c.GetData(gid) & 0xff)
					if int(v) < len(table) {
						kind = table[v]
					}
				}
				zipfile := images + kind + ".zip"
				if _, err := nbdata.GetRace("data", nbdata.RepoData, "Fortune/"+kind+".zip", "Fortune/"+kind+".zip", 300*time.Second); err != nil {
					ctx.SendChain(message.Text("ERROR: ", err))
					return
				}
				background, idx, err := randimage(zipfile, ctx)
				if err != nil {
					ctx.SendChain(message.Text("ERROR: ", err))
					return
				}
				ti := fcext.RandSenderPerDayN(ctx.Event.UserID, len(omikujis))
				title, txt := omikujis[ti]["title"], omikujis[ti]["content"]
				digest := md5.Sum(helper.StringToBytes(zipfile + strconv.Itoa(idx) + title + txt))
				cachefile := cache + hex.EncodeToString(digest[:])
				if _, err := os.Stat(cachefile); err != nil {
					f, err := os.Create(cachefile)
					if err != nil {
						ctx.SendChain(message.Text("ERROR: ", err))
						return
					}
					_, err = draw(background, fontdata, title, txt, f)
					_ = f.Close()
					if err != nil {
						ctx.SendChain(message.Text("ERROR: ", err))
						return
					}
				}
				data, err := os.ReadFile(cachefile)
				if err != nil {
					ctx.SendChain(message.Text("ERROR: ", err))
					return
				}
				ctx.SendChain(message.ImageBytes(data))
			}()
		})
}

var fortWarmOnce sync.Once

// prefetchBackgrounds 把 table 里所有底图 zip 都缓存到本地（2 并发、多镜像竞速）。
// 每个包十几到几十 MB，首次启动会占几百 MB 流量/磁盘，可用 NB_NO_PREFETCH=1 关闭。
func prefetchBackgrounds() {
	if os.Getenv("NB_NO_PREFETCH") != "" {
		return
	}
	fortWarmOnce.Do(func() {
		if err := ensureData(); err != nil {
			return
		}
		sem := make(chan struct{}, 2)
		var wg sync.WaitGroup
		var fails int32
		for _, k := range table {
			local := images + k + ".zip"
			if fi, err := os.Stat(local); err == nil && fi.Size() > 0 {
				continue
			}
			if atomic.LoadInt32(&fails) >= 5 {
				break
			}
			wg.Add(1)
			sem <- struct{}{}
			go func(kind string) {
				defer wg.Done()
				defer func() { <-sem }()
				if _, err := nbdata.GetRace("data", nbdata.RepoData, "Fortune/"+kind+".zip", "Fortune/"+kind+".zip", 600*time.Second); err != nil {
					atomic.AddInt32(&fails, 1)
				}
			}(k)
		}
		wg.Wait()
	})
}

// ensureData 只加载一次 text.json 和字体；失败允许下次重试。
func ensureData() error {
	dataMu.Lock()
	defer dataMu.Unlock()
	if len(omikujis) == 0 {
		data, err := nbdata.GetRace("data", nbdata.RepoData, "Fortune/text.json", "Fortune/text.json", 120*time.Second)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &omikujis); err != nil {
			return err
		}
	}
	if fontdata == nil {
		b, err := nbdata.GetRace("data", nbdata.RepoData, "Font/sakura.ttf", "Font/sakura.ttf", 300*time.Second)
		if err != nil {
			return err
		}
		fontdata = b
	}
	return nil
}

func randimage(path string, ctx *zero.Ctx) (im image.Image, idx int, err error) {
	reader, err := zip.OpenReader(path)
	if err != nil {
		return
	}
	defer reader.Close()
	idx = fcext.RandSenderPerDayN(ctx.Event.UserID, len(reader.File))
	f, err := reader.File[idx].Open()
	if err != nil {
		return
	}
	defer f.Close()
	im, _, err = image.Decode(f)
	return
}

func draw(back image.Image, fontdata []byte, title, txt string, f io.Writer) (int64, error) {
	canvas := gg.NewContext(back.Bounds().Size().Y, back.Bounds().Size().X)
	canvas.DrawImage(back, 0, 0)
	canvas.SetRGB(1, 1, 1)
	if err := canvas.ParseFontFace(fontdata, 45); err != nil {
		return -1, err
	}
	sw, _ := canvas.MeasureString(title)
	canvas.DrawString(title, 140-sw/2, 112)
	canvas.SetRGB(0, 0, 0)
	if err := canvas.ParseFontFace(fontdata, 23); err != nil {
		return -1, err
	}
	tw, th := canvas.MeasureString("测")
	tw, th = tw+10, th+10
	r := []rune(txt)
	xsum := rowsnum(len(r), 9)
	switch xsum {
	default:
		for i, o := range r {
			xnow := rowsnum(i+1, 9)
			ysum := math.Min(len(r)-(xnow-1)*9, 9)
			ynow := i%9 + 1
			canvas.DrawString(string(o), -offest(xsum, xnow, tw)+115, offest(ysum, ynow, th)+320.0)
		}
	case 2:
		div := rowsnum(len(r), 2)
		for i, o := range r {
			xnow := rowsnum(i+1, div)
			ysum := math.Min(len(r)-(xnow-1)*div, div)
			ynow := i%div + 1
			switch xnow {
			case 1:
				canvas.DrawString(string(o), -offest(xsum, xnow, tw)+115, offest(9, ynow, th)+320.0)
			case 2:
				canvas.DrawString(string(o), -offest(xsum, xnow, tw)+115, offest(9, ynow+(9-ysum), th)+320.0)
			}
		}
	}
	return factory.WriteTo(canvas.Image(), f)
}

func offest(total, now int, distance float64) float64 {
	if total%2 == 0 {
		return (float64(now-total/2) - 1) * distance
	}
	return (float64(now-total/2) - 1.5) * distance
}

func rowsnum(total, div int) int {
	temp := total / div
	if total%div != 0 {
		temp++
	}
	return temp
}
