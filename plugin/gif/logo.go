package gif

import (
	"errors"
	"image"

	"github.com/FloatTech/floatbox/file"
	"github.com/FloatTech/floatbox/process"
	"github.com/FloatTech/gg/factory"
)

// prepareFromURLs 把两张头像下载到本地（官方 API 没有 QQ 号，头像只能从
// thirdqq.qlogo.cn / appid+openid 拼出来的地址拿，或者直接是用户发来的图片 URL）。
//
// 原来的 prepareLogos 依赖 QQ 号拼 qlogo（nk=<qq>），在官方 API 下拿到的只是
// 内部 IID，必然 404 —— 这是移植时必须替换的部分。
func (cc *context) prepareFromURLs(url0, url1 string) error {
	for i, u := range []string{url0, url1} {
		if u == "" {
			u = url1
		}
		if u == "" {
			return errNoAvatar
		}
		if err := file.DownloadTo(u, cc.headimgsdir[i]); err != nil {
			return err
		}
		if i == 0 {
			process.SleepAbout1sTo2s()
		}
	}
	return nil
}

var errNoAvatar = errors.New("拿不到头像地址（对方可能没有可用头像）")

func (cc *context) getLogo(w int, h int) (*image.NRGBA, error) {
	frame, err := factory.LoadFirstFrame(cc.headimgsdir[0], w, h)
	if err != nil {
		return nil, err
	}
	return frame.Circle(0).Image(), nil
}

func (cc *context) getLogo2(w int, h int) (*image.NRGBA, error) {
	frame, err := factory.LoadFirstFrame(cc.headimgsdir[1], w, h)
	if err != nil {
		return nil, err
	}
	return frame.Circle(0).Image(), nil
}
