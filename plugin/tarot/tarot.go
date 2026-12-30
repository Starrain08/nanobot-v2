// Package tarot 塔罗牌占卜，数据来自 ZeroBot-Plugin 公共数据仓的 Tarot 目录。
//
// 移植自 ZeroBot-Plugin，改动：
//   - 平台不支持合并转发（node 段），多张牌改为**逐条发送**，并把一次抽牌限制在
//     3 张（被动回复额度：普通机器人每条消息只能回 5 次）；
//   - 不再用 zbputils 的 img/text 渲染长文本，改为直接发文本 —— 官方客户端对
//     文本更友好，也避免了字体路径依赖；
//   - 图片下载失败时自动降级为纯文字释义。
package tarot

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/disintegration/imaging"

	"github.com/FloatTech/NanoBot/v2/internal/imgutil"
	"github.com/FloatTech/NanoBot/v2/internal/textutil"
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

type cardInfo struct {
	Description        string `json:"description"`
	ReverseDescription string `json:"reverseDescription"`
	ImgURL             string `json:"imgUrl"`
}

type card struct {
	Name     string   `json:"name"`
	CardInfo cardInfo `json:"info"`
}

type formation struct {
	CardsNum  int        `json:"cards_num"`
	IsCut     bool       `json:"is_cut"`
	Represent [][]string `json:"represent"`
}

type cardSet = map[string]card

// maxDraw 是一次最多抽几张。
//
// 多张牌会**拼成一张图**再发，所以无论几张都只占"图片 + 文字"两条消息，
// 不再受 5 次被动回复额度限制；这里限制的是"别一次抽太多导致等太久"。
const maxDraw = 6

var (
	cardMap         = make(cardSet, 80)
	infoMap         = make(map[string]cardInfo, 80)
	formationMap    = make(map[string]formation, 10)
	majorArcanaName = make([]string, 0, 80)
	formationName   = make([]string, 0, 10)
	reverse         = [...]string{"", "Reverse/"}
)

// tarotMeta 是内置的牌面元数据（tarots.json / formation.json，源自 zbpdata）。
// 内置它的原因：这两个文件很小（<50KB），而首次联网下载在弱网下能把一条指令
// 拖到几十秒甚至超时；图片仍按需下载，失败就降级成文字释义。
//
//go:embed assets/tarots.json assets/formation.json
var tarotMeta embed.FS

// engine 在 init 里赋值；sendWithImage 等函数需要用它取懒加载数据。
var engine *control.Engine

func init() {
	engine = control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "塔罗牌",
		Help: "- 抽[塔罗牌|大阿卡纳|小阿卡纳]\n" +
			"- 抽n张[塔罗牌|大阿卡纳|小阿卡纳]（n ≤ 6）\n" +
			"- 解塔罗牌[牌名]\n" +
			"- [塔罗|大阿卡纳|小阿卡纳|混合]牌阵[圣三角|时间之流|四要素|四元素|吉普赛十字|马蹄|六芒星]",
		PublicDataFolder: "Tarot",
	}).ApplySingle(ctxext.DefaultSingle)

	// 启动 10 秒后后台把全部牌面缓存到 data/Tarot（只保留原图），
	// 与上游"data/Tarot 预缓存"对齐；NB_NO_PREFETCH=1 可关闭。
	go func() {
		time.Sleep(10 * time.Second)
		if err := loadMeta(); err != nil {
			return
		}
		_ = os.RemoveAll(filepath.Join("data", "Tarot-small"))
		prefetchTarotImages()
	}()

	getTarot := fcext.DoOnceOnSuccess(func(ctx *zero.Ctx) bool {
		if err := loadMeta(); err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return false
		}
		return true
	})

	// 抽牌
	engine.OnRegex(`^抽(\d{1,2}张)?((塔罗牌|大阿(尔)?卡纳)|小阿(尔)?卡纳)$`, getTarot).
		SetBlock(true).Limit(ctxext.LimitByGroup).
		Handle(func(ctx *zero.Ctx) {
			triggerTarotPrefetch()
			// 牌面图要联网下载，几秒钟很正常；ZeroBot 的处理器有最大时延
			// （默认 5 秒）到点就退出，所以这里只解析参数，真正干活交给 goroutine。
			m := ctx.State["regex_matched"].([]string)
			count, cardType := 1, m[2]
			if s := m[1]; s != "" {
				n, err := strconv.Atoi(strings.TrimSuffix(s, "张"))
				if err != nil || n <= 0 {
					ctx.SendChain(message.Text("ERROR: 张数不对"))
					return
				}
				if n > maxDraw {
					ctx.SendChain(message.Text("一次最多抽 ", maxDraw, " 张哦"))
					return
				}
				count = n
			}
			start, length := 0, 22
			if strings.Contains(cardType, "小") {
				start, length = 22, 55
			}
			reasons := [...]string{"您抽到的是~\n", "锵锵锵，塔罗牌的预言是~\n", "诶，让我看看您抽到了~\n"}
			head := reasons[rand.Intn(len(reasons))]
			go func() {
				used := make(map[int]struct{}, count)
				var urls []string
				var texts []string
				for i := 0; i < count; i++ {
					idx := start + rand.Intn(length)
					for {
						if _, ok := used[idx]; !ok {
							break
						}
						idx = start + rand.Intn(length)
					}
					used[idx] = struct{}{}
					c := cardMap[strconv.Itoa(idx)]
					p := rand.Intn(2)
					desc := c.CardInfo.Description
					if p == 1 {
						desc = c.CardInfo.ReverseDescription
					}
					line := reverseLabel(p) + "的『" + c.Name + "』\n其释义为: " + desc
					texts = append(texts, line)
					urls = append(urls, reverse[p]+c.CardInfo.ImgURL)
				}
				sendCards(ctx, head, urls, texts)
			}()
		})

	// 解塔罗牌
	engine.On("message", getTarot, tarotExplainRule).SetBlock(true).Limit(ctxext.LimitByGroup).
		Handle(func(ctx *zero.Ctx) {
			triggerTarotPrefetch()
			name := strings.TrimSpace(strings.TrimPrefix(textutil.Plain(ctx), "解塔罗牌"))
			name = strings.TrimSpace(strings.TrimPrefix(name, "："))
			if info, ok := infoMap[name]; ok {
				text := name + "的含义是~\n『正位』: " + info.Description + "\n『逆位』: " + info.ReverseDescription
				go sendCard(ctx, info.ImgURL, text)
				return
			}
			ctx.SendChain(message.Text("没有找到", name, "噢~\n现有塔罗牌:\n", strings.Join(majorArcanaName, " ")))
		})

	// 牌阵
	engine.On("message", getTarot, tarotFormationRule).
		SetBlock(true).Limit(ctxext.LimitByGroup).
		Handle(func(ctx *zero.Ctx) {
			triggerTarotPrefetch()
			cardType, name, ok := parseFormation(textutil.Plain(ctx))
			if !ok {
				return
			}
			info, found := formationMap[name]
			if !found {
				ctx.SendChain(message.Text("没有找到", name, "噢~\n现有牌阵:\n", strings.Join(formationName, "\n")))
				return
			}
			start, length := 0, 22
			if strings.Contains(cardType, "小") {
				start, length = 22, 55
			} else if cardType == "混合" {
				start, length = 0, 77
			}
			// 牌阵张数用数据里的定义（最多 7 张），拼图后同样只占两条消息
			n := info.CardsNum
			if n <= 0 {
				n = 1
			}
			if n > 7 {
				n = 7
			}
			ctx.SendChain(message.Text("少女祈祷中..."))
			go func() {
				defer func() {
					if r := recover(); r != nil {
						logrus.Errorf("[tarot] 牌阵处理 panic: %v", r)
					}
				}()
				var sum strings.Builder
				sum.WriteString(ctx.CardOrNickName(ctx.Event.UserID))
				sum.WriteString(" — ")
				sum.WriteString(name)
				sum.WriteString("\n")
				var urls []string
				var texts []string
				used := make(map[int]struct{}, n)
				for i := 0; i < n; i++ {
					idx := start + rand.Intn(length)
					for {
						if _, ok := used[idx]; !ok {
							break
						}
						idx = start + rand.Intn(length)
					}
					used[idx] = struct{}{}
					c := cardMap[strconv.Itoa(idx)]
					p := rand.Intn(2)
					desc := c.CardInfo.Description
					if p == 1 {
						desc = c.CardInfo.ReverseDescription
					}
					label := ""
					if i < len(info.Represent) && len(info.Represent[0]) > i {
						label = info.Represent[0][i]
					}
					prefix := ""
					if label != "" {
						prefix = label + ": "
					}
					line := prefix + reverseLabel(p) + "的『" + c.Name + "』\n其释义为:\n" + desc
					texts = append(texts, line)
					urls = append(urls, reverse[p]+c.CardInfo.ImgURL)
				}
				sendCards(ctx, sum.String(), urls, texts)
				logrus.Infof("[tarot] 牌阵已发送（%d 张图）", len(urls))
			}()
		})
}

// loadMeta 读 tarots.json / formation.json 并填充内存表。
//
// 与上游一致：优先读 data/Tarot 下的文件；缺失时把内置副本写过去，
// 保证数据目录里始终有这两个文件（上游 GetLazyData 也会落盘）。
func loadMeta() error {
	if len(cardMap) > 0 {
		return nil
	}
	data, err := readTarotMeta("tarots.json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &cardMap); err != nil {
		return err
	}
	for _, c := range cardMap {
		infoMap[c.Name] = c.CardInfo
	}
	majorArcanaName = majorArcanaName[:0]
	for i := 0; i < 22 && i < len(cardMap); i++ {
		majorArcanaName = append(majorArcanaName, cardMap[strconv.Itoa(i)].Name)
	}

	formation, err := readTarotMeta("formation.json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(formation, &formationMap); err != nil {
		return err
	}
	formationName = formationName[:0]
	for k := range formationMap {
		formationName = append(formationName, k)
	}
	logrus.Infof("[tarot] 加载 %d 张牌 / %d 组牌阵", len(cardMap), len(formationMap))
	return nil
}

func readTarotMeta(name string) ([]byte, error) {
	p := filepath.Join("data", "Tarot", name)
	if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
		return b, nil
	}
	b, err := tarotMeta.ReadFile("assets/" + name)
	if err != nil {
		return nil, err
	}
	if e := os.MkdirAll(filepath.Join("data", "Tarot"), 0o755); e == nil {
		_ = os.WriteFile(p, b, 0o644)
	}
	return b, nil
}

var tarotWarmOnce sync.Once

// triggerTarotPrefetch 首次使用后后台把 77 张牌的正/逆位图全部缓存
// （对齐上游 data/Tarot 预缓存；NB_NO_PREFETCH=1 可关闭）。
func triggerTarotPrefetch() {
	tarotWarmOnce.Do(func() {
		go func() {
			time.Sleep(5 * time.Second)
			prefetchTarotImages()
		}()
	})
}

func prefetchTarotImages() {
	if os.Getenv("NB_NO_PREFETCH") != "" {
		return
	}
	if err := loadMeta(); err != nil {
		return
	}
	urls := make([]string, 0, len(cardMap)*2)
	for _, c := range cardMap {
		if c.CardInfo.ImgURL == "" {
			continue
		}
		urls = append(urls, c.CardInfo.ImgURL, "Reverse/"+c.CardInfo.ImgURL)
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	var fails int32
	for _, u := range urls {
		if _, err := os.Stat(filepath.Join("data", "Tarot", filepath.FromSlash(u))); err == nil {
			continue
		}
		if atomic.LoadInt32(&fails) >= 10 {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(u string) {
			defer wg.Done()
			defer func() { <-sem }()
			if _, err := loadCardImage(u); err != nil {
				atomic.AddInt32(&fails, 1)
			}
		}(u)
	}
	wg.Wait()
}

var drawRE = regexp.MustCompile(`^抽(\d{1,2}张)?((塔罗牌|大阿(尔)?卡纳)|小阿(尔)?卡纳)$`)

func parseDraw(text string) ([]string, bool) {
	m := drawRE.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return nil, false
	}
	return m, true
}

func tarotDrawRule(ctx *zero.Ctx) bool { _, ok := parseDraw(textutil.Plain(ctx)); return ok }

func tarotExplainRule(ctx *zero.Ctx) bool {
	plain := textutil.Plain(ctx)
	if !strings.HasPrefix(plain, "解塔罗牌") {
		return false
	}
	rest := strings.TrimPrefix(plain, "解塔罗牌")
	if rest == "" {
		return true
	}
	// 上游允许“解塔罗牌愚者”无空格连写：已知牌名放行。
	name := strings.TrimSpace(rest)
	name = strings.TrimSpace(strings.TrimPrefix(name, "："))
	name = strings.TrimSpace(strings.TrimPrefix(name, ":"))
	if _, known := infoMap[name]; known {
		return true
	}
	// 未知牌名则必须有空白/冒号分隔才算指令（由 handler 回“没有找到”），
	// 避免“解塔罗牌是什么意思”这类普通聊天误触发。
	r, _ := utf8.DecodeRuneInString(rest)
	return unicode.IsSpace(r) || r == '：' || r == ':'
}

func tarotFormationRule(ctx *zero.Ctx) bool {
	text := strings.TrimSpace(textutil.Plain(ctx))
	_, name, ok := parseFormation(text)
	if !ok {
		return false
	}
	// 已知牌阵允许无空格连写（塔罗牌阵四要素）；未知名字只有在牌阵后显式
	// 空格/冒号分隔时才算指令（由 handler 回“没有找到”），避免“塔罗牌阵是什么”误触发。
	if _, known := formationMap[name]; known {
		return true
	}
	if idx := strings.LastIndex(text, "牌阵"); idx >= 0 {
		rest := text[idx+len("牌阵"):]
		if rest != "" {
			r, _ := utf8.DecodeRuneInString(rest)
			return unicode.IsSpace(r) || r == '：' || r == ':'
		}
	}
	return false
}

// formationPattern 匹配"…牌阵 <名字>"。
//
// 只保留两个捕获组：1=牌种，2=牌阵名。
// 上一版把 (尔)? 的括号也算进组号，结果 m[4] 取到的是"尔"，牌阵名永远为空，
// 于是所有牌阵都回"没有找到"。
var formationPattern = `^(塔罗|大阿尔?卡纳|小阿尔?卡纳|混合)牌阵\s*(.*)$`

// parseFormation 从整条消息里解析牌种和牌阵名。
func parseFormation(raw string) (cardType, name string, ok bool) {
	re := regexp.MustCompile(formationPattern)
	m := re.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return "", "", false
	}
	cardType = m[1]
	name = strings.TrimSpace(m[2])
	name = strings.TrimPrefix(name, "：")
	name = strings.TrimPrefix(name, ":")
	name = strings.TrimSpace(name)
	if name == "" {
		return "", "", false
	}
	return cardType, name, true
}

// reverseLabel 返回『正位』/『逆位』。
func reverseLabel(p int) string {
	if p == 1 {
		return "『逆位』"
	}
	return "『正位』"
}

// loadCardImage 取一张牌面图。
//
// 磁盘只保留原始图 data/Tarot/<url>（与上游一致）；发送前缩到 600px 的
// JPEG 只放内存（tarotSmall），不再生成 data/Tarot-small 目录。
var tarotSmall sync.Map // imgURL -> 已缩放的 JPEG（约 40KB/张）

func loadCardImage(imgURL string) ([]byte, error) {
	if imgURL == "" {
		return nil, errNoImage
	}
	if v, ok := tarotSmall.Load(imgURL); ok {
		return v.([]byte), nil
	}
	full := filepath.Join("data", "Tarot", filepath.FromSlash(imgURL))
	data, err := os.ReadFile(full)
	if err != nil || len(data) == 0 {
		data, err = nbdata.GetRace("data", nbdata.RepoData, "Tarot/"+imgURL, "Tarot/"+imgURL, 25*time.Second)
		if err != nil {
			logrus.Infof("[tarot] 获取图片失败（%s）: %v", imgURL, err)
			return nil, err
		}
	}
	small := imgutil.DownscaleJPEG(data, 600, 85)
	tarotSmall.Store(imgURL, small)
	return small, nil
}

var errNoImage = errors.New("没有牌面图")

// sendCard 发"单张图 + 文字"；图片拿不到时只发文字。
func sendCard(ctx *zero.Ctx, imgURL, text string) {
	// 文字先发，图片后补：buildPost 会先上传图片再发消息，图片上传慢时
	// 文字会被拖住；拆成两次发送后用户先看到释义。
	ctx.SendChain(message.Text(text))
	if data, err := loadCardImage(imgURL); err == nil {
		ctx.SendChain(message.ImageBytes(data))
	}
}

// sendCards 把多张牌拼成**一张**图，再配一条文字说明。
//
// 为什么拼图：官方接口里 msg_type=7（图片）不能带 content，所以"图+文"必然
// 拆成两条消息；一张图一条文的组合里，两张牌就是 4 条、三张牌 6 条，直接超过
// 普通机器人 5 次的被动回复额度。拼成一张后无论几张都只占 2 条。
func sendCards(ctx *zero.Ctx, head string, urls []string, texts []string) {
	var b strings.Builder
	b.WriteString(head)
	for _, t := range texts {
		b.WriteString(t)
		b.WriteString("\n\n")
	}
	text := strings.TrimSpace(b.String())
	ctx.SendChain(message.Text(text))

	// 并发下载：一张牌图要 10 秒上下，串行 3 张就是 30 秒，用户等不起
	images := make([][]byte, len(urls))
	var wg sync.WaitGroup
	for i, u := range urls {
		wg.Add(1)
		go func(i int, u string) {
			defer wg.Done()
			if data, err := loadCardImage(u); err == nil {
				images[i] = data
			}
		}(i, u)
	}
	wg.Wait()
	var got [][]byte
	for _, d := range images {
		if len(d) > 0 {
			got = append(got, d)
		}
	}
	if len(got) == 0 {
		return
	}
	if merged, err := composeCards(got); err == nil {
		ctx.SendChain(message.ImageBytes(merged))
		return
	}
	// 拼图失败就退回第一张图，别把整条回复弄丢
	ctx.SendChain(message.ImageBytes(got[0]))
}

// composeCards 把多张牌横向拼成一张（单张时原样返回）。
func composeCards(images [][]byte) ([]byte, error) {
	if len(images) == 1 {
		return images[0], nil
	}
	decoded := make([]image.Image, 0, len(images))
	for _, data := range images {
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			continue
		}
		decoded = append(decoded, img)
	}
	if len(decoded) == 0 {
		return nil, errors.New("没有可用的牌面图")
	}
	if len(decoded) == 1 {
		return images[0], nil
	}
	const (
		cardH = 420
		gap   = 8
	)
	scaled := make([]image.Image, 0, len(decoded))
	totalW := gap * (len(decoded) - 1)
	for _, img := range decoded {
		w := img.Bounds().Dx() * cardH / img.Bounds().Dy()
		if w <= 0 {
			w = cardH * 2 / 3
		}
		scaled = append(scaled, imaging.Resize(img, w, cardH, imaging.Lanczos))
		totalW += w
	}
	canvas := imaging.New(totalW, cardH, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	x := 0
	for _, img := range scaled {
		canvas = imaging.Paste(canvas, img, image.Pt(x, 0))
		x += img.Bounds().Dx() + gap
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 88}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
