// Package wife 抽老婆 / 猜老婆，数据来自 ZeroBot-Plugin 公共数据仓的 Wife 目录。
//
// 移植自 ZeroBot-Plugin，改动：
//   - 用 imaging（本基座已有依赖）替代 imgfactory，马赛克/模糊算法一致；
//   - 不再依赖 ctx.SendChain 返回的 message id 判断"是否被风控"——官方接口的
//     失败会以 error 形式出现在日志里，这里只在图片拿不到时降级为纯文本。
package wife

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/imgutil"
	nbdata "github.com/FloatTech/NanoBot/v2/internal/zbpdata"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	fcext "github.com/FloatTech/floatbox/ctxext"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
	"github.com/sirupsen/logrus"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

// mediaRef 是已经上传到素材库的卡面引用，持久化后重启不必重新上传。
type mediaRef struct {
	URL    string `json:"url"`
	W      int    `json:"w"`
	H      int    `json:"h"`
	Expire int64  `json:"expire"` // Unix 秒；0 表示不失效
}

var (
	refsMu     sync.Mutex
	refs       = make(map[string]mediaRef, 64)
	refsLoaded bool
)

const refsPath = "data/Wife/media-refs.json"

func loadRefs() {
	refsMu.Lock()
	defer refsMu.Unlock()
	if refsLoaded {
		return
	}
	refsLoaded = true
	b, err := os.ReadFile(refsPath)
	if err != nil {
		return
	}
	_ = json.Unmarshal(b, &refs)
}

func cachedRef(card string) (mediaRef, bool) {
	loadRefs()
	refsMu.Lock()
	defer refsMu.Unlock()
	r, ok := refs[card]
	if !ok || r.URL == "" {
		return mediaRef{}, false
	}
	if r.Expire > 0 && time.Now().Unix() > r.Expire {
		return mediaRef{}, false
	}
	return r, true
}

func storeRef(card string, r mediaRef) {
	loadRefs()
	refsMu.Lock()
	refs[card] = r
	data, _ := json.Marshal(refs)
	refsMu.Unlock()
	_ = os.MkdirAll(filepath.Dir(refsPath), 0o755)
	tmp := refsPath + ".tmp"
	if os.WriteFile(tmp, data, 0o644) == nil {
		_ = os.Rename(tmp, refsPath)
	}
}

var (
	cards []string
	re    = regexp.MustCompile(`^\[(.*?)\](.*)\..*$`)

	engine = control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "从老婆库抽每日老婆",
		Help:             "- 抽老婆",
		PublicDataFolder: "Wife",
	}).ApplySingle(ctxext.DefaultSingle)

	// getJSON 首次使用时下载并解析 wife.json。
	getJSON = fcext.DoOnceOnSuccess(func(ctx *zero.Ctx) bool {
		data, err := nbdata.GetRace("data", nbdata.RepoWife, "Wife/wife.json", "wife.json", 20*time.Second)
		if err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return false
		}
		if err = json.Unmarshal(data, &cards); err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return false
		}
		logrus.Infof("[wife] 加载 %d 个老婆", len(cards))
		return true
	})
)

func init() {
	_ = os.MkdirAll(engine.DataFolder()+"wives", 0o755)
	// 启动后后台预热 wife.json + 全部卡面（对齐上游 data/Wife 预缓存的做法）。
	go func() {
		time.Sleep(8 * time.Second)
		preloadWife()
	}()
	engine.OnFullMatch("抽老婆", getJSON).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if len(cards) == 0 {
				ctx.SendChain(message.Text("老婆库还没准备好，请稍后再试"))
				return
			}
			card := cards[fcext.RandSenderPerDayN(ctx.Event.UserID, len(cards))]
			// 首次抽卡后后台预热其余卡面（2 并发、失败 5 次即停），让后续
			// 用户命中本地缓存，省掉 200KB 的现场下载。
			warmOnce.Do(func() {
				go func() {
					time.Sleep(3 * time.Second)
					warmWifeImages()
				}()
			})
			work, name := card2name(card)
			var msgText string
			if work != "" && name != "" {
				msgText = fmt.Sprintf("今天的二次元老婆是~来自【%s】的【%s】哒", work, name)
			} else {
				msgText = fmt.Sprintf("今天的二次元老婆是~【%s】哒", card)
			}
			// 已上传过素材库：直接复用 qqbot-media:// 引用，连图片都不用下载。
			if r, ok := cachedRef(card); ok {
				ctx.SendChain(nb.MarkdownReplyTo(ctx, ctx.Event.UserID,
					msgText+"\n\n"+nb.MarkdownImage("老婆", r.URL, r.W, r.H)))
				return
			}
			data, err := wifeImage(card)
			if err != nil {
				logrus.Warnf("[wife] 配图获取失败 %s: %v", card, err)
				ctx.SendChain(nb.MarkdownReplyTo(ctx, ctx.Event.UserID,
					msgText+"\n【配图获取失败，稍后再试】"))
				return
			}
			thumb := wifeThumb(card, data)

			// 图文一体：把缩略图传到素材库，拿 qqbot-media:// 引用嵌进同一条
			// markdown（这是"文字+图片同一条消息"的唯一方式：msg_type=2 与
			// msg_type=7 互斥，基座会拆成两条）。
			//
			// 三个必须注意的点：
			//  1. 文件名用 ASCII（卡面名里的中文/方括号可能被 prepare 拒绝）；
			//  2. alt 不能为空；
			//  3. 要带真实宽高（官方示例/xiaotu 都是 ![x #wpx #hpx](...)）。
			if b, ok := nb.BotOf(ctx.Event.SelfID); ok {
				w, h := thumbSize(thumb)
				// 文件名必须带扩展名：prepare 会校验 file_name 与 content_type 一致。
				fname := "wife" + imageExt(thumb)
				uctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				ref, err := b.ResolveMediaImage(uctx, fname, thumb)
				cancel()
				if err == nil {
					storeRef(card, mediaRef{URL: ref, W: w, H: h,
						Expire: time.Now().Add(90 * 24 * time.Hour).Unix()})
					ctx.SendChain(nb.MarkdownReplyTo(ctx, ctx.Event.UserID,
						msgText+"\n\n"+nb.MarkdownImage("老婆", ref, w, h)))
					return
				}
				logrus.Warnf("[wife] 素材图上传失败（%s），尝试公网图源: %v", fname, err)
			}
			// 素材库不可用时，先试公网图源（仍是单条 markdown）。
			if u := wifeImageURL(card); u != "" {
				ctx.SendChain(nb.MarkdownReplyTo(ctx, ctx.Event.UserID,
					msgText+"\n\n"+nb.MarkdownImage("老婆", u, 0, 0)))
				return
			}
			// 最后兜底：原生图片，保证有图（会分成两条）。
			ctx.SendChain(
				nb.MarkdownReplyTo(ctx, ctx.Event.UserID, msgText),
				message.ImageBytes(thumb),
			)
		})
}

// imageExt 按内容返回扩展名（素材库要求文件名后缀与 content_type 匹配）。
func imageExt(b []byte) string {
	switch http.DetectContentType(b) {
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	default:
		return ".jpg"
	}
}

// wifeImageURL 返回卡面对应的公网图片 URL（素材库不可用时的单条 markdown 备选）。
func wifeImageURL(card string) string {
	const base = "https://gitea.seku.su/fumiama/zbpwife/raw/branch/main/wives/"
	return base + url.PathEscape(card)
}

var warmOnce sync.Once

// warmWifeImages 后台把老婆库的卡面下载并缩放好（只下载，不上传素材库）。
// 卡面约 200KB/张，56 张约 11MB；并发 2，连续失败 5 次就停，避免弱网拖垮。
func warmWifeImages() {
	warmWifeImagesList(cards)
}

// preloadWife 启动后先取 wife.json，再预热全部卡面（可用 NB_NO_PREFETCH=1 关闭）。
func preloadWife() {
	if os.Getenv("NB_NO_PREFETCH") != "" {
		return
	}
	data, err := nbdata.GetRace("data", nbdata.RepoWife, "Wife/wife.json", "wife.json", 20*time.Second)
	if err != nil {
		return
	}
	var list []string
	if json.Unmarshal(data, &list) != nil || len(list) == 0 {
		return
	}
	warmOnce.Do(func() {
		go func() {
			time.Sleep(2 * time.Second)
			warmWifeImagesList(list)
		}()
	})
}

func warmWifeImagesList(list []string) {
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	var fails int32
	for _, c := range list {
		if _, err := os.ReadFile(filepath.Join("data", "Wife", "wives", c)); err == nil {
			continue
		}
		if atomic.LoadInt32(&fails) >= 5 {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(card string) {
			defer wg.Done()
			defer func() { <-sem }()
			b, err := nbdata.GetRace("data", nbdata.RepoWife, "Wife/wives/"+card, "wives/"+card, 20*time.Second)
			if err != nil || !isImage(b) {
				atomic.AddInt32(&fails, 1)
				return
			}
			_ = wifeThumb(card, b)
		}(c)
	}
	wg.Wait()
}

// thumbSize 返回 markdown 里要写的宽高（宽上限 640，等比）。
// 读不出尺寸时返回 0,0，交给客户端按原图渲染。
func thumbSize(b []byte) (int, int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0
	}
	const maxWidth = 640
	if cfg.Width <= maxWidth {
		return cfg.Width, cfg.Height
	}
	return maxWidth, cfg.Height * maxWidth / cfg.Width
}

const wifeImageTimeout = 20 * time.Second

// wifeImage 取老婆图：优先本地缓存，校验确实是图片；缓存坏了就删掉重下。
func wifeImage(card string) ([]byte, error) {
	local := filepath.Join("data", "Wife", "wives", card)
	if b, err := os.ReadFile(local); err == nil && isImage(b) {
		return b, nil
	}
	_ = os.Remove(local)
	b, err := nbdata.GetRace("data", nbdata.RepoWife, "Wife/wives/"+card, "wives/"+card, wifeImageTimeout)
	if err != nil {
		return nil, err
	}
	if !isImage(b) {
		_ = os.Remove(local)
		return nil, fmt.Errorf("下载内容不是图片（%d 字节）", len(b))
	}
	return b, nil
}

func isImage(b []byte) bool {
	_, _, err := image.DecodeConfig(bytes.NewReader(b))
	return err == nil
}

// wifeThumb 返回缩放后的 JPEG，并按卡面文件名缓存。
//
// 同一个人当天抽到的卡固定，群里多人也可能抽到同一张；以前每次回复都重新
// 解码 + 缩放整张原图（1MB 级），重复成本很高。缓存上限 512 张（约几十 MB），
// 超出按加入顺序淘汰最旧的。
var (
	thumbMu sync.Mutex
	thumbs  = make(map[string][]byte, 128)
	thumbQ  []string
)

const maxWifeThumbs = 512

func wifeThumb(card string, raw []byte) []byte {
	thumbMu.Lock()
	if b, ok := thumbs[card]; ok {
		thumbMu.Unlock()
		return b
	}
	thumbMu.Unlock()

	b := imgutil.DownscaleJPEG(raw, 720, 88)

	thumbMu.Lock()
	if _, ok := thumbs[card]; !ok {
		thumbs[card] = b
		thumbQ = append(thumbQ, card)
		for len(thumbQ) > maxWifeThumbs {
			old := thumbQ[0]
			thumbQ = thumbQ[1:]
			delete(thumbs, old)
		}
	}
	thumbMu.Unlock()
	return b
}

// card2name 从 "[作品]角色.jpg" 里拆出作品名和角色名。
func card2name(card string) (string, string) {
	match := re.FindStringSubmatch(card)
	if len(match) >= 3 {
		return match[1], match[2]
	}
	return "", ""
}
