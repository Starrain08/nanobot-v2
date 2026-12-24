// Package cybercat 云养猫
package cybercat

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	fcext "github.com/FloatTech/floatbox/ctxext"
	"github.com/FloatTech/floatbox/file"
	"github.com/FloatTech/floatbox/web"
	sql "github.com/FloatTech/sqlite"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	"github.com/tidwall/gjson"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/extension/rate"
	"github.com/wdvxdr1123/ZeroBot/message"
)

// apiURL 改成变量, 方便测试时替换
var apiURL = "https://api.thecatapi.com/v1/images/"

// fallbackCatURL 是备用随机猫图源。
//
// api.thecatapi.com 在部分网络下会超时（用户实测报 context deadline exceeded），
// 所以加一层兜底：cataas.com 返回 {url: "https://cataas.com/cat/<id>"}，只有图、
// 没有品种信息，回复里就写"品种: 未知"。
const fallbackCatURL = "https://cataas.com/cat?json=true"

// 每用户限速: 允许 5 次突发, 之后每秒恢复 1 次
var catLimiter = ctxext.NewLimiterManager(time.Second, 5)

// limitByUser 本插件的限速规则
func limitByUser(ctx *zero.Ctx) *rate.Limiter { return catLimiter.LimitByUser(ctx) }

// rateLimited 被限速时的提示, 避免指令被静默丢弃(用户以为没响应)
func rateLimited(ctx *zero.Ctx) {
	ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("猫猫有点忙不过来啦, 请等一秒再试~"))
}

var typeEN2ZH = map[string]string{
	"Abyssinian": "阿比西尼亚猫", "Aegean": "爱琴猫", "American Bobtail": "美国短尾猫", "American Curl": "美国卷耳猫", "American Shorthairs": "美洲短毛猫", "American Wirehair": "美国硬毛猫",
	"Arabian Mau": "美英猫", "Australian Mist": "澳大利亚雾猫", "Balinese": "巴厘岛猫", "Bambino": "班比诺猫", "Bengal": "孟加拉虎", "Birman": "比尔曼猫", "Bombay": "孟买猫", "British Longhair": "英国长毛猫",
	"British Shorthair": "英国短毛猫", "Burmese": "缅甸猫", "Burmilla": "博美拉猫", "California Spangled": "加州闪亮猫", "Chantilly-Tiffany": "查达利/蒂法尼猫", "Chartreux": "夏特鲁斯猫", "Chausie": "非洲狮子猫",
	"Cheetoh": "奇多猫", "Colorpoint Shorthair": "重点色短毛猫", "Cornish Rex": "康沃尔-雷克斯猫", "Cymric": "威尔士猫", "Cyprus": "塞浦路斯猫", "Devon Rex": "德文狸猫", "Donskoy": "顿斯科伊猫", "Dragon Li": "中国狸花猫",
	"Egyptian Mau": "埃及猫", "European Burmese": "欧洲缅甸猫", "Exotic Shorthair": "异国短毛猫", "Havana Brown": "哈瓦那褐猫", "Himalayan": "喜马拉雅猫", "Japanese Bobtail": "日本短尾猫", "Javanese": "爪哇猫",
	"Khao Manee": "泰国御猫", "Korat": "呵叻猫", "Kurilian": "千岛短尾猫", "LaPerm": "拉邦猫", "Maine Coon": "缅因猫", "Malayan": "马来猫", "Manx": "马恩岛猫", "Munchkin": "曼基康猫", "Nebelung": "内华达猫",
	"Norwegian Forest Cat": "挪威森林猫", "Ocicat": "欧西猫", "Oriental Shorthair": "东方短毛猫", "Persian": "波斯猫", "Pixie-bob": "北美洲短毛猫", "Ragamuffin": "褴褛猫", "Ragdoll": "布偶猫",
	"Russian Blue": "俄罗斯蓝猫", "Savannah": "沙凡那猫", "Scottish Fold": "苏格兰折耳猫", "Selkirk Rex": "塞尔凯克卷毛猫", "Siamese": "暹罗猫", "Siberian": "西伯利亚猫", "Singapura": "新加坡猫", "Snowshoe": "雪鞋猫",
	"Somali": "索马里猫", "Sphynx": "斯芬克斯猫", "Tonkinese": "东京猫", "Toyger": "玩具虎猫", "Turkish Angora": "土耳其安哥拉猫",
	"Turkish Van": "土耳其梵猫", "York Chocolate": "约克巧克力猫"}

var typeZH2Breeds = map[string]string{
	"阿比西尼亚猫": "abys", "爱琴猫": "aege", "美国短尾猫": "abob", "美国卷耳猫": "acur", "美洲短毛猫": "asho", "美国硬毛猫": "awir", "美英猫": "amau", "澳大利亚雾猫": "amis", "巴厘岛猫": "bali",
	"班比诺猫": "bamb", "孟加拉虎": "beng", "比尔曼猫": "birm", "孟买猫": "bomb", "英国长毛猫": "bslo", "英国短毛猫": "bsho", "缅甸猫": "bure", "博美拉猫": "buri", "加州闪亮猫": "cspa",
	"查达利/蒂法尼猫": "ctif", "夏特鲁斯猫": "char", "非洲狮子猫": "chau", "奇多猫": "chee", "重点色短毛猫": "csho", "康沃尔-雷克斯猫": "crex", "威尔士猫": "cymr", "塞浦路斯猫": "cypr",
	"德文狸猫": "drex", "顿斯科伊猫": "dons", "中国狸花猫": "lihu", "埃及猫": "emau", "欧洲缅甸猫": "ebur", "异国短毛猫": "esho", "哈瓦那褐猫": "hbro", "喜马拉雅猫": "hima", "日本短尾猫": "jbob",
	"爪哇猫": "java", "泰国御猫": "khao", "呵叻猫": "kora", "千岛短尾猫": "kuri", "拉邦猫": "lape", "缅因猫": "mcoo", "马来猫": "mala", "马恩岛猫": "manx", "曼基康猫": "munc", "内华达猫": "nebe",
	"挪威森林猫": "norw", "欧西猫": "ocic", "东方短毛猫": "orie", "波斯猫": "pers", "北美洲短毛猫": "pixi", "褴褛猫": "raga", "布偶猫": "ragd", "俄罗斯蓝猫": "rblu", "沙凡那猫": "sava",
	"苏格兰折耳猫": "sfol", "塞尔凯克卷毛猫": "srex", "暹罗猫": "siam", "西伯利亚猫": "sibe", "新加坡猫": "sing", "雪鞋猫": "snow", "索马里猫": "soma", "斯芬克斯猫": "sphy", "东京猫": "tonk",
	"玩具虎猫": "toyg", "土耳其安哥拉猫": "tang", "土耳其梵猫": "tvan", "约克巧克力猫": "ycho", "金力克长毛猫": "cymr"}

type catdb struct {
	db sql.Sqlite
	sync.RWMutex
}

type catInfo struct {
	User      int64   // 主人
	Name      string  // 喵喵名称
	Type      string  // 品种
	Satiety   float64 // 饱食度
	Mood      int     // 心情
	Weight    float64 // 体重
	LastTime  int64   // 上次喂养时间
	Work      int64   // 打工时间
	ArenaTime int64   // 上次PK时间
	Food      float64 // 食物数量
	Picurl    string  // 猫猫图片
}

// avatarExts 头像缓存支持的扩展名
var avatarExts = []string{"png", "jpg", "gif", "webp"}

// avatarCachePrefix 返回头像缓存路径前缀(不含扩展名)。
// 扩展名按图片真实格式决定, 避免 JPEG 存成 .png 被客户端按扩展名误判。
func avatarCachePrefix(uid, gid int64) string {
	return absPath(path.Join(engine.DataFolder(), "cache"), fmt.Sprintf("%d_%d", uid, gid))
}

// findAvatarCache 读取已经落地的头像缓存
func findAvatarCache(uid, gid int64) (string, []byte, bool) {
	prefix := avatarCachePrefix(uid, gid)
	for _, ext := range avatarExts {
		f := prefix + "." + ext
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if actualExt, ok := imageExt(data); ok {
			// 旧版缓存曾把所有图片一律存成 .png（上游历史行为），里面可能是
			// JPEG/GIF/WebP。这里按真实字节自愈成正确扩展名，否则后续素材库
			// 上传会因 file_name 扩展名与 content_type 不一致而被拒绝。
			if ext != actualExt {
				if nf, err := saveAvatarCache(uid, gid, data); err == nil {
					return nf, data, true
				}
				// 重命名失败也不影响取字节：返回原路径，上传时另按字节判断扩展名。
			}
			return f, data, true
		}
		// 空文件/半截文件/错误页, 删掉重建
		fmt.Println("[cybercat] 头像缓存不可用, 已删除:", f)
		_ = os.Remove(f)
	}
	return "", nil, false
}

// saveAvatarCache 按图片真实格式写入缓存, 并清掉其它扩展名的旧文件
func saveAvatarCache(uid, gid int64, data []byte) (string, error) {
	ext, ok := imageExt(data)
	if !ok {
		return "", errors.New("not a valid image")
	}
	prefix := avatarCachePrefix(uid, gid)
	if err := os.MkdirAll(filepath.Dir(prefix), 0755); err != nil {
		return "", err
	}
	f := prefix + "." + ext
	tmp := f + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, f); err != nil {
		return "", err
	}
	for _, e := range avatarExts {
		if e != ext {
			_ = os.Remove(prefix + "." + e)
		}
	}
	return f, nil
}

// downloadToCache 下载图片并按真实格式落地, 返回文件路径
func downloadToCache(url string, uid, gid int64) (string, error) {
	if url == "" {
		return "", errors.New("empty url")
	}
	data, err := httpGet(url)
	if err != nil {
		return "", err
	}
	return saveAvatarCache(uid, gid, data)
}

// clearAvatarCache 删除指定用户的头像缓存(猫猫没了 / 图片被替换时调用)
func clearAvatarCache(gid, uid string) {
	prefix := absPath(path.Join(engine.DataFolder(), "cache"), uid+"_"+strings.TrimPrefix(gid, "group"))
	for _, e := range avatarExts {
		_ = os.Remove(prefix + "." + e)
	}
}

// absPath 拼接 BOTPATH 与相对路径, 并尽量转成绝对路径
func absPath(elem ...string) string {
	p := filepath.Join(append([]string{file.BOTPATH}, elem...)...)
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// httpGet 带超时的 GET, 避免网络异常时把整条指令卡死。
// 先用 floatbox 的客户端(带特殊 DNS 处理), 失败再用标准库兜底,
// 提高抓取 QQ 图片的成功率。
func httpGet(url string) ([]byte, error) {
	if url == "" {
		return nil, errors.New("empty url")
	}
	client := web.NewDefaultClient()
	// 10 秒：thecatapi 在慢网下 4 秒不够，实测能到 6~8 秒才返回响应头
	client.Timeout = 10 * time.Second
	data, err := web.RequestDataWith(client, url, "GET", "", web.RandUA(), nil)
	if err == nil {
		return data, nil
	}
	req, rerr := http.NewRequest(http.MethodGet, url, nil)
	if rerr != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", web.RandUA())
	fallback := &http.Client{Timeout: 10 * time.Second}
	resp, rerr := fallback.Do(req)
	if rerr != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, err
	}
	return io.ReadAll(resp.Body)
}

// isQQTempImage 判断是否是 QQ 系"带 rkey 的临时图片链接"。
// 这种链接存库后很快就会失效, 再拿去当图片发必然失败, 而且客户端会把
// 整条消息(含文字)一起丢掉, 表现就是指令"没有任何反应"。
func isQQTempImage(u string) bool {
	u = strings.ToLower(u)
	if u == "" {
		return false
	}
	return strings.Contains(u, "multimedia.nt.qq.com.cn") ||
		strings.Contains(u, "gchat.qpic.cn") ||
		strings.Contains(u, "qpic.cn") ||
		strings.Contains(u, "rkey=")
}

// imageExt 根据文件头判断图片真实格式, 返回扩展名
func imageExt(b []byte) (string, bool) {
	if len(b) < 12 {
		return "", false
	}
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "png", true
	case bytes.HasPrefix(b, []byte{0xFF, 0xD8, 0xFF}):
		return "jpg", true
	case bytes.HasPrefix(b, []byte("GIF87a")), bytes.HasPrefix(b, []byte("GIF89a")):
		return "gif", true
	case string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "webp", true
	}
	return "", false
}

// imageSegment 把本地图片转成可以直接发送的 file 字段。
// 小图走 base64://, 彻底绕开 Windows 路径/中文路径/权限/转义问题;
// 大图仍用 file:// (大 base64 会让 send_group_msg 变得很重)。
func imageSegment(imgpath string, data []byte) string {
	if len(data) <= 2<<20 {
		return "base64://" + base64.StdEncoding.EncodeToString(data)
	}
	return "file:///" + filepath.ToSlash(imgpath)
}

// remoteImage 下载远程图片并转成可直接发送的形式。
// 失败、内容不是图片或过大时返回 false, 调用方应改为只发文字。
// 绝不能把远程 URL 直接塞进 message.Image —— 客户端拉不动时整条消息
// 会卡到 ZeroBot 的 60s 超时(context deadline exceeded), 表现就是"没反应"。
func remoteImage(url string) (string, bool) {
	if url == "" {
		return "", false
	}
	data, err := httpGet(url)
	if err != nil || len(data) > 2<<20 {
		return "", false
	}
	if _, ok := imageExt(data); !ok {
		return "", false
	}
	return "base64://" + base64.StdEncoding.EncodeToString(data), true
}

// avatarData 返回猫猫图片的本地缓存路径和字节数据。
//
// 分工: 猫娘只看用户上传的图(本地缓存); 其它品种用购买时按品种取到的
// API 图(库里的 Picurl), 缓存丢了会自动重新下载。
func (c *catInfo) avatarData(gid int64) (string, []byte, bool) {
	// 1. 本地缓存
	if f, data, ok := findAvatarCache(c.User, gid); ok {
		return f, data, true
	}
	// 猫娘的图只能来自用户上传。链接已失效又没缓存时不要再等网络,
	// 否则每条状态指令都要卡几秒, 用户同样会觉得"没反应"。
	if c.Type == "猫娘" && isQQTempImage(c.Picurl) {
		return "", nil, false
	}
	// 2. 库里记录的图片(普通猫 = 购买时按品种取到的 API 图)
	if c.Picurl != "" && !isQQTempImage(c.Picurl) {
		if f, err := downloadToCache(c.Picurl, c.User, gid); err == nil {
			if data, err := os.ReadFile(f); err == nil {
				return f, data, true
			}
		} else {
			fmt.Println("[cybercat] 下载 Picurl 失败:", err)
		}
	}
	// 3. 按品种现取一张(兜底)。猫娘没有对应的 breed code,
	// getPicByType 会退化成"随机取一张猫图"。
	if u, err := getPicByType(c.Type); err == nil && u != "" {
		if f, err := downloadToCache(u, c.User, gid); err == nil {
			if data, err := os.ReadFile(f); err == nil {
				return f, data, true
			}
		} else {
			fmt.Println("[cybercat] 下载品种猫图失败:", err)
		}
	}
	return "", nil, false
}

// avatar 返回 (可直接发送的图片, 图片是否可用)。
//
// 图片不可用时返回 false, 由调用方只发文字, 不让一张图拖垮整条消息。
func (c *catInfo) avatar(gid int64) (string, bool) {
	f, data, ok := c.avatarData(gid)
	if !ok {
		return "", false
	}
	return imageSegment(f, data), true
}

// markdownImage 把猫猫图片上传素材库并返回可内嵌 Markdown 的 qqbot-media 引用。
// 这样喂猫/状态/购买预览可以把文字和图片放进同一条消息，不再被基座拆成两条。
//
// 只有拿到本地图片字节并成功上传素材库才返回 markdown；上传/取图失败一律返回
// false，由调用方用原生图片兜底。绝不再退回 c.Picurl 外链：外链常被 QQ 转存
// 失败/防盗链/图源不可达，客户端会只显示 markdown 的 alt 文本（"川建国的猫猫"），
// 看起来就是"图文一体发送但没有图片"。
func (c *catInfo) markdownImage(ctx *zero.Ctx, alt string) (string, bool) {
	f, data, ok := c.avatarData(ctx.Event.GroupID)
	if !ok || len(data) == 0 {
		return "", false
	}
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		return "", false
	}
	// 扩展名必须以真实图片字节为准，不能信旧缓存文件名（旧版可能把 JPEG 存成 .png）。
	ext := "jpg"
	if actualExt, ok := imageExt(data); ok {
		ext = actualExt
	} else if fext := strings.TrimPrefix(strings.ToLower(filepath.Ext(f)), "."); fext != "" {
		ext = fext
	}
	uctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	ref, err := bot.ResolveMediaImage(uctx, "cybercat."+ext, data)
	cancel()
	if err != nil {
		fmt.Println("[cybercat] 上传猫图素材失败:", err)
		return "", false
	}
	// QQ 官方 Markdown 图片语法是 ![alt #宽px #高px](url)。缺尺寸时部分
	// 客户端只把图片语法当普通文本/alt 渲染（截图里只剩“bug的猫猫”）。
	// 按真实图片尺寸生成（宽上限 640，等比缩放），和 wife/xiaotu/qqwife 一致。
	w, h, ok := nb.MarkdownImageSize(data, 640)
	if !ok {
		w, h = 320, 240
	}
	return nb.MarkdownImage(alt, ref, w, h), true
}

var (
	dbpath  = "data/cybercat/catdata.db"
	catdata = &catdb{db: sql.New(dbpath)}
	engine  = control.Register("cybercat", &ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "云养猫",
		Help: "一款既能能赚钱(?)又能看猫的养成类插件\n----------指令----------\n" +
			"- 吸猫\n(随机返回一只猫)\n- 吸xxx猫\n(吸指定猫种的猫)\n- 买猫\n- 买xxx猫\n- 买n袋猫粮\n- 喂猫n斤猫粮\n" +
			"- 猫猫打工[1-9]小时\n- 撸猫\n- 猫猫状态\n- 猫猫改名叫xxx\n" +
			"- 喵喵pk@对方QQ\n- 猫猫排行榜\n" +
			"\n---------注意事项---------" +
			"\n1.科学养猪(划去)\n" +
			"猫店开门时间为6点-21点\n喂猫时间为6点-9点、11点-14点、17点-20点;\n工作时间为6点-21点" +
			"\n2.一袋有五斤猫粮" +
			"\n3.猫猫心情影响吃饭饭和打工" +
			"\n4.越重的猫猫饭量越大呢!" +
			"\n5.一天只能打工一次,打工期间的猫猫无法喂养哦" +
			"\n6.品种为猫娘的猫猫可以使用“上传猫猫照片”更换图片",
		PrivateDataFolder: "cybercat",
	}).ApplySingle(ctxext.DefaultSingle)
	getdb = fcext.DoOnceOnSuccess(func(ctx *zero.Ctx) bool {
		dbpath = engine.DataFolder() + "catdata.db"
		catdata.db = sql.New(dbpath)
		err := catdata.db.Open(time.Hour * 24)
		if err != nil {
			ctx.SendChain(message.Text("[ERROR]:", err))
			return false
		}
		return true
	})
)

func init() {
	engine.OnRegex(`^吸(.*猫)$`).SetBlock(true).Handle(func(ctx *zero.Ctx) {
		typeOfcat := ctx.State["regex_matched"].([]string)[1]
		if typeOfcat == "猫" {
			typeName, temperament, description, url, err := suineko()
			if err != nil {
				ctx.SendChain(message.Text("[ERROR]: ", err))
				return
			}
			// 图文混排：一条 markdown 里内嵌图片（和 xiaotu 一致）。
			// 图片是公网 URL，平台会自行转存；拿不到 URL 时退化成纯文字。
			md := "## 吸猫\n\n**品种**：" + typeName
			if strings.HasPrefix(url, "http") {
				md += "\n\n" + nb.MarkdownImage("猫", url, 320, 240)
			} else if img, ok := remoteImage(url); ok {
				// 不是公网地址（极少见）：退回原生图片，单独一条
				ctx.SendChain(message.Image(img), message.Text("品种: ", typeName))
				return
			}
			if temperament != "" {
				md += "\n\n**气质**：" + temperament
			}
			if description != "" {
				md += "\n\n**描述**：" + description
			}
			ctx.SendChain(nb.MarkdownText(md))
			return
		}
		breeds, ok := typeZH2Breeds[typeOfcat]
		if !ok {
			ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("没有相关该品种的猫图"))
			return
		}
		picurl, err := getPicByBreed(breeds)
		if err != nil {
			ctx.SendChain(message.Text("[ERROR]: ", err))
			return
		}
		md := "## 吸" + typeOfcat + "\n\n**品种**：" + typeOfcat
		if strings.HasPrefix(picurl, "http") {
			md += "\n\n" + nb.MarkdownImage(typeOfcat, picurl, 320, 240)
			ctx.SendChain(nb.MarkdownText(md))
			return
		}
		msg := message.Message{message.Text("品种: ", typeOfcat)}
		if img, ok := remoteImage(picurl); ok {
			msg = append(msg, message.Image(img))
		}
		ctx.Send(msg)
	})
}

func suineko() (typeName, temperament, description, url string, err error) {
	data, err := httpGet(apiURL + "search?has_breeds=1")
	if err == nil {
		// search 的响应里通常已经带 breeds，直接取，少一次请求也就少一次超时机会
		first := gjson.ParseBytes(data).Get("0")
		if name := first.Get("breeds.0.name").String(); name != "" {
			return typeEN2ZH[name],
				first.Get("breeds.0.temperament").String(),
				first.Get("breeds.0.description").String(),
				first.Get("url").String(), nil
		}
		picID := first.Get("id").String()
		var picdata []byte
		if picdata, err = httpGet(apiURL + picID); err == nil {
			name := gjson.ParseBytes(picdata).Get("breeds.0.name").String()
			if name == "" {
				name = "unknown"
			}
			return typeEN2ZH[name],
				gjson.ParseBytes(picdata).Get("breeds.0.temperament").String(),
				gjson.ParseBytes(picdata).Get("breeds.0.description").String(),
				gjson.ParseBytes(picdata).Get("url").String(), nil
		}
	}
	// 主图源不可用：退回没有品种信息的随机猫图
	if u, ferr := randomCatFallback(); ferr == nil {
		return "未知", "", "（图片来自备用图源，暂无品种信息）", u, nil
	}
	return "", "", "", "", err
}

// randomCatFallback 从备用图源取一张随机猫图。
func randomCatFallback() (string, error) {
	data, err := httpGet(fallbackCatURL)
	if err != nil {
		return "", err
	}
	u := gjson.ParseBytes(data).Get("url").String()
	if u == "" {
		return "", errors.New("备用图源没有返回图片地址")
	}
	if strings.HasPrefix(u, "/") {
		u = "https://cataas.com" + u
	}
	return u, nil
}

func getPicByBreed(catBreed string) (url string, err error) {
	data, err := httpGet(apiURL + "search?breed_ids=" + catBreed)
	if err == nil {
		if u := gjson.ParseBytes(data).Get("0.url").String(); u != "" {
			return u, nil
		}
	}
	// 指定品种拿不到（接口超时/无结果）时退回随机猫图，至少别报错
	return randomCatFallback()
}

// getPicByType 根据猫品种获取对应图片；现实已有品种返回对应猫图，自定义品种返回随机猫图
func getPicByType(breed string) (url string, err error) {
	id, ok := typeZH2Breeds[breed]
	if !ok {
		id = "" // 自定义品种：随机猫图
	}
	return getPicByBreed(id)
}

func (sql *catdb) insert(gid string, dbInfo *catInfo) error {
	sql.Lock()
	defer sql.Unlock()
	err := sql.db.Create(gid, &catInfo{})
	if err != nil {
		return err
	}
	return sql.db.Insert(gid, dbInfo)
}

func (sql *catdb) find(gid, uid string) (dbInfo catInfo, err error) {
	sql.Lock()
	defer sql.Unlock()
	err = sql.db.Create(gid, &catInfo{})
	if err != nil {
		return
	}
	if !sql.db.CanFind(gid, "where user = "+uid) {
		return catInfo{}, nil // 规避没有该用户数据的报错
	}
	err = sql.db.Find(gid, &dbInfo, "where user = "+uid)
	return
}

func (sql *catdb) del(gid, uid string) error {
	sql.Lock()
	defer sql.Unlock()
	clearAvatarCache(gid, uid) // 猫猫没了, 头像缓存一并清掉
	return sql.db.Del(gid, "where user = "+uid)
}

func (sql *catdb) delcat(gid, uid string) error {
	sql.Lock()
	defer sql.Unlock()
	dbInfo := catInfo{}
	_ = sql.db.Find(gid, &dbInfo, "where user = "+uid)
	newInfo := catInfo{
		User: dbInfo.User,
		Food: dbInfo.Food,
	}
	clearAvatarCache(gid, uid) // 重新养猫时不能显示上一只猫的样子
	return sql.db.Insert(gid, &newInfo)
}

func (c *catdb) getGroupdata(gid string) (list []catInfo, err error) {
	c.Lock()
	defer c.Unlock()
	// 该群可能还从未有过猫/从未建过表，直接 SELECT 会报 no such table，
	// 排行榜在空群会变成 [ERROR] 而不是“没有人养猫哦”。
	if err = c.db.Create(gid, &catInfo{}); err != nil {
		return
	}
	info := catInfo{}
	err = c.db.FindFor(gid, &info, "order by Weight DESC", func() error {
		if info.Name != "" {
			list = append(list, info)
		}
		return nil
	})
	if errors.Is(err, sql.ErrNullResult) {
		err = nil
	}
	return
}
