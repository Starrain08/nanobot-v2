// Package score 签到
package score

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FloatTech/AnimeAPI/wallet"
	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/textutil"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	"github.com/FloatTech/floatbox/file"
	"github.com/FloatTech/floatbox/web"
	"github.com/FloatTech/gg/factory"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
	"github.com/FloatTech/zbputils/img/text"
	"github.com/golang/freetype"
	log "github.com/sirupsen/logrus"
	"github.com/wcharczuk/go-chart/v2"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

const (
	backgroundURL = "https://pic.re/image"
	referer       = "https://weibo.com/"
	signinMax     = 1
	// SCOREMAX 分数上限定为1200
	SCOREMAX = 1200
)

var (
	rankArray = [...]int{0, 10, 20, 50, 100, 200, 350, 550, 750, 1000, 1200}
	engine    = control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault:  false,
		Brief:             "签到",
		Help:              "- 签到\n- 获得签到背景[@xxx] | 获得签到背景\n- 设置签到预设(0~3)\n- 查看等级排名\n注:为跨群排名\n- 查看我的钱包\n- 查看钱包排名\n注:为本群排行，若群人数太多不建议使用该功能!!!",
		PrivateDataFolder: "score",
	})
	styles = []scoredrawer{
		drawScore15,
		drawScore16,
		drawScore17,
		drawScore17b2,
	}
)

// signInLocks 按 uid 分片串行化"读-判-写"：ctxext 的 Limit 只是限速，
// 两条几乎同时的签到可能都通过 count 检查 → 双倍加分加钱。
var signInLocks [64]sync.Mutex

func signInLockOf(uid int64) *sync.Mutex {
	return &signInLocks[uint64(uid)%uint64(len(signInLocks))]
}

// isSignBackgroundCommand 只匹配「获得签到背景」完整指令（可带 @xxx，Plain 会忽略 at 段）。
// 普通聊天“获得签到背景了吗”等不再命中。
func isSignBackgroundCommand(ctx *zero.Ctx) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	return strings.TrimSpace(textutil.Plain(ctx)) == "获得签到背景"
}

func init() {
	cachePath := engine.DataFolder() + "cache/"
	// 后台把字体解析好、背景图也先下载几张：第一个签到的用户不必等网络
	go warmFonts()
	// 多个协程一起补货：单张图 0.4–11 秒，早高峰前把池子填满
	bgPool = make(chan []byte, bgPoolSize())
	for i := 0; i < 3; i++ {
		go prefetchBackgrounds()
	}
	// 数据库**同步**初始化：失败只禁用签到功能，绝不 panic。
	// 原来放在裸 goroutine 里 panic 会直接终止整个进程（ZeroBot 的 recover 覆盖不到）。
	func() {
		defer func() {
			if r := recover(); r != nil {
				log.Errorf("[score] 签到数据库初始化失败，签到功能已禁用: %v", r)
				sdb = nil
			}
		}()
		sdb = initialize(engine.DataFolder() + "score.db")
	}()
	go func() {
		ok := file.IsExist(cachePath)
		if !ok {
			err := os.MkdirAll(cachePath, 0777)
			if err != nil {
				// 裸 goroutine panic 会带崩整个进程；缓存目录只影响出图速度。
				log.Errorf("[score] 创建缓存目录失败，签到仍可用（绘图可能变慢）: %v", err)
			}
			return
		}
		files, err := os.ReadDir(cachePath)
		if err == nil {
			for _, f := range files {
				if !strings.Contains(f.Name(), time.Now().Format("20060102")) {
					_ = os.Remove(cachePath + f.Name())
				}
			}
		}
	}()
	engine.OnRegex(`^签到\s?(\d*)$`).Limit(ctxext.LimitByUser).SetBlock(true).Handle(func(ctx *zero.Ctx) {
		if sdb == nil {
			ctx.SendChain(message.Text("签到功能暂时不可用（数据库未就绪），请稍后再试"))
			return
		}
		// 选择key
		key := ctx.State["regex_matched"].([]string)[1]
		gid := ctx.Event.GroupID
		if gid < 0 {
			// 个人用户设为负数
			gid = -ctx.Event.UserID
		}
		k := uint8(0)
		if key == "" {
			k = uint8(ctx.State["manager"].(*ctrl.Control[*zero.Ctx]).GetData(gid))
		} else {
			kn, err := strconv.Atoi(key)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			k = uint8(kn)
		}
		if int(k) >= len(styles) {
			ctx.SendChain(message.Text("ERROR: 未找到签到设定: ", key))
			return
		}
		uid := ctx.Event.UserID
		today := time.Now().Format("20060102")
		// 签到图片
		drawedFile := cachePath + strconv.FormatInt(uid, 10) + today + "signin.png"
		picFile := cachePath + strconv.FormatInt(uid, 10) + today + ".png"
		// 读-判-写必须在同一把 uid 锁内完成
		lk := signInLockOf(uid)
		lk.Lock()
		si := sdb.GetSignInByUID(uid)
		siUpdateTimeStr := si.day()
		if si.Count >= signinMax && siUpdateTimeStr == today {
			lk.Unlock()
			ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("今天你已经签到过了！"))
			if file.IsExist(drawedFile) {
				trySendImage(drawedFile, ctx)
			}
			return
		}
		// 跨天则从 1 重新计数（旧代码写成"重置前的 count+1"，导致每天 +1）
		newCount := si.Count + 1
		if siUpdateTimeStr != today {
			newCount = 1
		}
		if err := sdb.InsertOrUpdateSignInCountByUID(uid, newCount); err != nil {
			lk.Unlock()
			ctx.SendChain(message.Text("ERROR: ", err))
			return
		}
		// 更新经验
		level := sdb.GetScoreByUID(uid).Score + 1
		if level > SCOREMAX {
			level = SCOREMAX
			ctx.SendChain(message.At(uid), message.Text("你的等级已经达到上限"))
		}
		err := sdb.InsertOrUpdateScoreByUID(uid, level)
		lk.Unlock()
		if err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return
		}
		// 更新钱包
		rank := getrank(level)
		add := 1 + rand.Intn(10) + rank*5 // 等级越高获得的钱越高
		err = wallet.InsertWalletOf(uid, add)
		if err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return
		}
		alldata := &scdata{
			drawedfile: drawedFile,
			picfile:    picFile,
			uid:        uid,
			nickname:   ctx.CardOrNickName(uid),
			inc:        add,
			score:      wallet.GetWalletOf(uid),
			level:      level,
			rank:       rank,
		}
		// 官方 API 没有 QQ 号，头像要用 openid 拼的 thirdqq 地址
		if bot, ok := nb.BotOf(ctx.Event.SelfID); ok {
			avatarResolver.Store(func(u int64) string { return bot.AvatarOf(u) })
		}
		drawimage, err := styles[k](alldata)
		if err != nil {
			ctx.SendChain(message.Text("签到成功，但签到图生成失败，请勿重复签到:\n", err))
			return
		}
		// done.
		f, err := os.Create(drawedFile)
		if err != nil {
			data, err := factory.ToBytes(drawimage)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			ctx.SendChain(message.ImageBytes(data))
			return
		}
		_, err = factory.WriteTo(drawimage, f)
		defer f.Close()
		if err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return
		}
		trySendImage(drawedFile, ctx)
	})

	engine.On("message", zero.OnlyGroup, isSignBackgroundCommand).Limit(ctxext.LimitByGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			// 指令没有文字参数，只支持可选 @xxx；忽略合成的前置 @机器人，找第一个非自己 at。
			var uidStr string
			for _, seg := range ctx.Event.Message {
				if seg.Type != "at" {
					continue
				}
				id, err := strconv.ParseInt(seg.Data["qq"], 10, 64)
				if err == nil && id != 0 && id != ctx.Event.SelfID {
					uidStr = seg.Data["qq"]
					break
				}
			}
			if uidStr == "" {
				uidStr = strconv.FormatInt(ctx.Event.UserID, 10)
			}
			picFile := cachePath + uidStr + time.Now().Format("20060102") + ".png"
			if file.IsNotExist(picFile) {
				ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("签到背景加载失败"))
				return
			}
			trySendImage(picFile, ctx)
		})
	engine.OnFullMatch("查看等级排名", zero.OnlyGroup).Limit(ctxext.LimitByGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if sdb == nil {
				ctx.SendChain(message.Text("签到功能暂时不可用（数据库未就绪），请稍后再试"))
				return
			}
			today := time.Now().Format("20060102")
			drawedFile := cachePath + today + "scoreRank.png"
			if file.IsExist(drawedFile) {
				trySendImage(drawedFile, ctx)
				return
			}
			st, err := sdb.GetScoreRankByTopN(10)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			if len(st) == 0 {
				ctx.SendChain(message.Text("ERROR: 目前还没有人签到过"))
				return
			}
			_, err = file.GetLazyData(text.FontFile, control.Md5File, true)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			b, err := os.ReadFile(text.FontFile)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			font, err := freetype.ParseFont(b)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			f, err := os.Create(drawedFile)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			var bars []chart.Value
			for _, v := range st {
				if v.Score != 0 {
					bars = append(bars, chart.Value{
						Label: ctx.CardOrNickName(v.UID),
						Value: float64(v.Score),
					})
				}
			}
			if len(bars) == 0 {
				_ = f.Close()
				_ = os.Remove(drawedFile)
				ctx.SendChain(message.Text("ERROR: 目前还没有人签到过"))
				return
			}
			err = chart.BarChart{
				Font:  font,
				Title: "等级排名(1天只刷新1次)",
				Background: chart.Style{
					Padding: chart.Box{
						Top: 40,
					},
				},
				YAxis: chart.YAxis{
					Range: &chart.ContinuousRange{
						Min: 0,
						Max: math.Ceil(bars[0].Value/10) * 10,
					},
				},
				Height:   500,
				BarWidth: 50,
				Bars:     bars,
			}.Render(chart.PNG, f)
			_ = f.Close()
			if err != nil {
				_ = os.Remove(drawedFile)
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			trySendImage(drawedFile, ctx)
		})
	engine.OnRegex(`^设置签到预设\s*(\d+)$`, zero.SuperUserPermission).Limit(ctxext.LimitByUser).SetBlock(true).Handle(func(ctx *zero.Ctx) {
		key := ctx.State["regex_matched"].([]string)[1]
		kn, err := strconv.Atoi(key)
		if err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return
		}
		k := uint8(kn)
		if int(k) >= len(styles) {
			ctx.SendChain(message.Text("ERROR: 未找到签到设定: ", key))
			return
		}
		gid := ctx.Event.GroupID
		if gid == 0 {
			gid = -ctx.Event.UserID
		}
		err = ctx.State["manager"].(*ctrl.Control[*zero.Ctx]).SetData(gid, int64(k))
		if err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return
		}
		ctx.SendChain(message.Text("设置成功"))
	})
}

func getHourWord(t time.Time) string {
	h := t.Hour()
	switch {
	case 6 <= h && h < 12:
		return "早上好"
	case 12 <= h && h < 14:
		return "中午好"
	case 14 <= h && h < 19:
		return "下午好"
	case 19 <= h && h < 24:
		return "晚上好"
	case 0 <= h && h < 6:
		return "凌晨好"
	default:
		return ""
	}
}

func getrank(count int) int {
	for k, v := range rankArray {
		if count == v {
			return k
		} else if count < v {
			return k - 1
		}
	}
	return -1
}

// bgPool 是预取好的背景图池：pic.re 单次 4–11 秒，等用户触发再下载
// 就是"每人每天第一次出图慢"的主因。启动后由后台协程持续补货，
// 用户签到直接取一张，几毫秒落盘。
// bgPoolSize 是预取池容量：用量大的群一天几十上百次签到，池子太小会经常打空。
func bgPoolSize() int {
	const def = 20
	if v := strings.TrimSpace(os.Getenv("NB_SCORE_BG_POOL")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 200 {
			return n
		}
	}
	return def
}

var bgPool = make(chan []byte, 20)

// bgSource 是背景图数据源（单测里可替换）。
var bgSource = func(picFile string, uid int64) ([]byte, error) {
	return downloadBackground(picFile, uid)
}

// prefetchBackgrounds 后台补货，保持池子里有图。
func prefetchBackgrounds() {
	cachePath := engine.DataFolder() + "cache/"
	for {
		select {
		case <-time.After(30 * time.Second): // 池子满了就地等一会儿再检查
			continue
		default:
		}
		if len(bgPool) >= cap(bgPool) {
			time.Sleep(2 * time.Second)
			continue
		}
		data, err := bgSource(cachePath+"prefetch.png", 0)
		if err != nil {
			time.Sleep(5 * time.Second)
			continue
		}
		select {
		case bgPool <- data:
		default: // 又满了，丢掉这张
		}
	}
}

// takeBackground 先试池子（最多等 wait），拿不到就现下载。
func takeBackground(picFile string, uid int64, wait time.Duration) ([]byte, error) {
	select {
	case data := <-bgPool:
		return data, nil
	default:
	}
	if wait <= 0 {
		return bgSource(picFile, uid)
	}
	select {
	case data := <-bgPool:
		return data, nil
	case <-time.After(wait):
		return bgSource(picFile, uid)
	}
}

func initPic(picFile string, uid int64) (avatar []byte, err error) {
	// 头像与背景并行：两者互不依赖，串行会白白多花一次网络往返。
	bgDone := make(chan error, 1)
	if file.IsExist(picFile) {
		bgDone <- nil
	} else {
		go func() {
			data, derr := takeBackground(picFile, uid, 300*time.Millisecond)
			if derr != nil {
				bgDone <- derr
				return
			}
			werr := os.WriteFile(picFile, data, 0644)
			if werr == nil {
				markUsed(data) // 只有真正落盘成功才登记"今天用过"
			}
			bgDone <- werr
		}()
	}

	avatar = fetchAvatar(uid)
	if aerr := <-bgDone; aerr != nil {
		// 网络图拿不到就用本地兜底图，不让签到失败
		log.Error("[score:get online img error]:", aerr)
		_ = copyImage(picFile)
	}
	return avatar, nil
}

// avatarResolver 由 sign_in 的处理器注入：官网 API 没有 QQ 号，
// 正确的头像是 thirdqq 的 openid 地址；拿不到才退回 q4（会返回占位图）。
var avatarResolver atomic.Value // func(uid int64) string

// fetchAvatar 取头像字节，带当天缓存与超时。
func fetchAvatar(uid int64) []byte {
	if b := cachedAvatarBytes(uid); b != nil {
		return b
	}
	urls := make([]string, 0, 2)
	if f, ok := avatarResolver.Load().(func(int64) string); ok && f != nil {
		if u := f(uid); u != "" {
			urls = append(urls, u)
		}
	}
	urls = append(urls, "https://q4.qlogo.cn/g?b=qq&nk="+strconv.FormatInt(uid, 10)+"&s=640")

	for _, u := range urls {
		b, err := httpGetBytes(u, 6*time.Second)
		if err != nil || len(b) < 100 {
			continue
		}
		storeAvatarBytes(uid, b)
		return b
	}
	return nil
}

// httpGetTimed 带超时与 Referer 的 GET（floatbox 的默认客户端没设超时）。
func httpGetTimed(url string, timeout time.Duration, ref string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", web.RandUA())
	// 明确不要 AVIF：标准库解不了，能转的只有 ffmpeg 这条后路
	req.Header.Set("Accept", "image/webp,image/jpeg,image/png,image/gif;q=0.8")
	if ref != "" {
		req.Header.Set("Referer", ref)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}

// httpGetBytes 是一个带超时的简单 GET（floatbox 的默认客户端没设超时）。
func httpGetBytes(url string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", web.RandUA())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

// backgroundSources 是背景图源，按顺序尝试。
//
// 第一个是上游用的 pic.re（海外，4–11 秒且偶尔给 AVIF/webp）；
// 后面两个是国内直出的随机二次元图，webp 也能用，作为兜底显著提升取图成功率。
var backgroundSources = []string{
	"https://pic.re/image",             // 上游原图源（海外，慢，偶尔 AVIF/webp）
	"https://api.elaina.cat/random/pc", // 备用：横屏壁纸，实测 jpeg、0.2–0.9s
	"https://t.alcy.cc/pc",             // 备用：随机二次元（webp，约 0.4s）
	"https://www.loliapi.com/acg/pc/",  // 备用：随机二次元（webp，约 0.4s）
}

// bgSourceSeq 让每次下载从不同图源开始：预取池因此能快速轮转，
// 不会每次都先等 pic.re 那 4–11 秒。
var bgSourceSeq atomic.Uint32

// downloadBackground 拉一张背景图，并尽量避开当天已经用过的那几张。
//
// 上游直接取 backgroundURL，但 pic.re 会随机返回图片——一旦中间有代理/CDN
// 按 URL 缓存，所有人就都拿到同一张。这里做两件事：
//  1. 重试时加一个变化的 query 参数，绕开按 URL 的缓存；
//  2. 拿到图后和当天已有的背景比对，撞图就再拉一次。
func downloadBackground(picFile string, uid int64) ([]byte, error) {
	cachePath := engine.DataFolder() + "cache/"
	var lastErr error
	var fallback []byte
	start := int(bgSourceSeq.Add(1)-1) % len(backgroundSources)
	for i := range backgroundSources {
		src := backgroundSources[(start+i)%len(backgroundSources)]
		for attempt := 0; attempt < 2; attempt++ {
			u := src
			if attempt > 0 {
				u = src + "?_=" + strconv.FormatInt(time.Now().UnixNano(), 10)
			}
			raw, err := httpGetTimed(u, 10*time.Second, referer)
			if err != nil {
				lastErr = err
				continue
			}
			data := ensureDecodable(raw)
			if data == nil {
				// 解不了（AVIF 且没有 ffmpeg）→ 换下一个图源，绝不落盘坏图
				lastErr = fmt.Errorf("%s 返回了无法解码的图片格式", src)
				continue
			}
			if fallback == nil {
				fallback = data
			}
			if !seenToday(cachePath, data) {
				return data, nil
			}
		}
	}
	if fallback != nil {
		return fallback, nil // 全撞图：至少给一张能解码的
	}
	if lastErr == nil {
		lastErr = errors.New("所有背景图源都不可用")
	}
	return nil, lastErr
}

// dayHashes 缓存"今天已经用过的背景哈希"，避免每次拉图都扫一遍目录。
var (
	dayHashMu    sync.Mutex
	dayHashKey   string
	dayHashes    = map[[32]byte]bool{}
	dayHashReady bool
)

// loadDayHashes 首次调用时把当天已有的背景哈希读进内存。
func loadDayHashes(cachePath string) map[[32]byte]bool {
	today := time.Now().Format("20060102")
	dayHashMu.Lock()
	defer dayHashMu.Unlock()
	if dayHashReady && dayHashKey == today {
		return dayHashes
	}
	dayHashes = map[[32]byte]bool{}
	dayHashKey = today
	dayHashReady = true
	entries, err := os.ReadDir(cachePath)
	if err != nil {
		return dayHashes
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, today+".png") {
			continue
		}
		b, err := os.ReadFile(cachePath + name)
		if err != nil {
			continue
		}
		dayHashes[sha256.Sum256(b)] = true
	}
	return dayHashes
}

// seenToday 判断 data 是否和当天已有的签到背景重复（只读判断，不登记）。
//
// 用内存哈希表：以前每次拉图都要把当天所有背景读一遍算 sha256，
// 用户越多越慢（几百人就是几百次文件读）。
func seenToday(cachePath string, data []byte) bool {
	sum := sha256.Sum256(data)
	loadDayHashes(cachePath) // 确保当天哈希表已就绪
	dayHashMu.Lock()
	defer dayHashMu.Unlock()
	return dayHashes[sum]
}

// markUsed 在一张图**成功落盘**之后登记它的哈希。
//
// 以前是在判断重复时就登记：一旦写盘失败，这张图会被永久标记成"已用"，
// 之后再也选不到它（幽灵记录）。
func markUsed(data []byte) {
	sum := sha256.Sum256(data)
	dayHashMu.Lock()
	if dayHashes == nil {
		dayHashes = map[[32]byte]bool{}
	}
	dayHashes[sum] = true
	dayHashMu.Unlock()
}

// 使用"file:"发送图片失败后，改用base64发送
func trySendImage(filePath string, ctx *zero.Ctx) {
	filePath = file.BOTPATH + "/" + filePath
	if id := ctx.SendChain(message.Image("file:///" + filePath)); id.ID() != 0 {
		return
	}
	imgFile, err := os.Open(filePath)
	if err != nil {
		ctx.SendChain(message.Text("ERROR: 无法打开文件", err))
		return
	}
	defer imgFile.Close()
	// 使用 base64.NewEncoder 将文件内容编码为 base64 字符串
	var encodedFileData strings.Builder
	encodedFileData.WriteString("base64://")
	encoder := base64.NewEncoder(base64.StdEncoding, &encodedFileData)
	_, err = io.Copy(encoder, imgFile)
	if err != nil {
		ctx.SendChain(message.Text("ERROR: 无法编码文件内容", err))
		return
	}
	encoder.Close()
	drawedFileBase64 := encodedFileData.String()
	if id := ctx.SendChain(message.Image(drawedFileBase64)); id.ID() == 0 {
		ctx.SendChain(message.Text("ERROR: 无法读取图片文件", err))
		return
	}
}

// 从已有签到背景中，复制出一张图片
func copyImage(picFile string) (err error) {
	// 读取目录中的文件列表,并随机挑选出一张图片
	cachePath := engine.DataFolder() + "cache/"
	files, err := os.ReadDir(cachePath)
	if err != nil {
		return err
	}

	// 随机取10次图片，取到图片就break退出
	imgNum := len(files)
	var validFile string
	for i := 0; i < len(files) && i < 10; i++ {
		imgFile := files[rand.Intn(imgNum)]
		if !imgFile.IsDir() && strings.HasSuffix(imgFile.Name(), ".png") && !strings.HasSuffix(imgFile.Name(), "signin.png") {
			validFile = imgFile.Name()
			break
		}
	}
	if len(validFile) == 0 {
		return errors.New("copyImage: no local image")
	}
	selectedFile := cachePath + validFile

	// 使用 io.Copy 复制签到背景
	srcFile, err := os.Open(selectedFile)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	dstFile, err := os.Create(picFile)
	if err != nil {
		return err
	}
	defer dstFile.Close()
	_, err = io.Copy(dstFile, srcFile)
	if err != nil {
		return err
	}

	return err
}
