package score

// 字体与头像缓存：签到图每次都要排版，而字体解析（十几 MB 的 TTF/OTF）是纯 CPU 开销，
// 每人每天第一次出图时最容易感觉到。这里把这些一次性成本摊掉。

import (
	"bytes"
	"image"
	"sync"
	"time"

	"github.com/FloatTech/floatbox/file"
	"github.com/FloatTech/gg"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/img/text"
	"golang.org/x/image/font/opentype"
)

var (
	fontMu    sync.Mutex
	fontCache = map[string]*opentype.Collection{}
)

// getFont 解析并缓存字体集合；同一个文件只解析一次。
func getFont(key string, data []byte) (*opentype.Collection, error) {
	fontMu.Lock()
	if f, ok := fontCache[key]; ok {
		fontMu.Unlock()
		return f, nil
	}
	fontMu.Unlock()

	f, err := opentype.ParseCollection(data)
	if err != nil {
		return nil, err
	}
	fontMu.Lock()
	fontCache[key] = f
	fontMu.Unlock()
	return f, nil
}

// setFontFace 等价于 dc.ParseFontFace(data, size)，但复用已解析的字体集合。
func setFontFace(dc *gg.Context, key string, data []byte, size float64) error {
	coll, err := getFont(key, data)
	if err != nil {
		return err
	}
	fnf, err := coll.Font(0)
	if err != nil {
		return err
	}
	face, err := opentype.NewFace(fnf, &opentype.FaceOptions{Size: size, DPI: 72})
	if err != nil {
		return err
	}
	dc.SetFontFace(face)
	return nil
}

var (
	avatarMu    sync.Mutex
	avatarCache = map[int64]avatarEntry{}
	// avatarBytes 缓存头像原始字节（按人 + 按天），避免重复下载
	avatarBytes = map[int64]avatarByteEntry{}
)

type avatarByteEntry struct {
	data []byte
	day  string
}

// cachedAvatarBytes 取当天已下载的头像字节。
func cachedAvatarBytes(uid int64) []byte {
	day := time.Now().Format("20060102")
	avatarMu.Lock()
	defer avatarMu.Unlock()
	if e, ok := avatarBytes[uid]; ok && e.day == day {
		return e.data
	}
	return nil
}

// storeAvatarBytes 缓存头像字节。
func storeAvatarBytes(uid int64, data []byte) {
	day := time.Now().Format("20060102")
	avatarMu.Lock()
	if len(avatarBytes) > 500 {
		avatarBytes = map[int64]avatarByteEntry{}
	}
	avatarBytes[uid] = avatarByteEntry{data: data, day: day}
	avatarMu.Unlock()
}

type avatarEntry struct {
	img image.Image
	day string
}

// cachedAvatar 解码并缓存头像（按人 + 按天），避免重复解码。
func cachedAvatar(uid int64, raw []byte) (image.Image, bool) {
	day := time.Now().Format("20060102")
	avatarMu.Lock()
	if e, ok := avatarCache[uid]; ok && e.day == day {
		avatarMu.Unlock()
		return e.img, true
	}
	avatarMu.Unlock()

	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, false
	}
	avatarMu.Lock()
	if len(avatarCache) > 500 {
		avatarCache = map[int64]avatarEntry{}
	}
	avatarCache[uid] = avatarEntry{img: img, day: day}
	avatarMu.Unlock()
	return img, true
}

// warmFonts 在后台把签到要用的字体先解析好，避免第一个用户吃冷启动。
func warmFonts() {
	for _, f := range []string{text.BoldFontFile, text.FontFile, text.GlowSansFontFile} {
		data, err := file.GetLazyData(f, control.Md5File, true)
		if err != nil {
			continue
		}
		_, _ = getFont(f, data)
	}
}
