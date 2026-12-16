// Package imgutil 是插件发图前的轻量预处理。
//
// 动机：zbpdata 里的塔罗牌是 1.6MB 的 PNG、老婆图是 1MB 的 JPEG，直接发官方
// 接口要现上传这一整坨，弱网下一次 60 秒+。缩到 600px 宽再转 JPEG，体积降到
// 几十 KB，观感几乎无差别（手机上是缩略图）。
package imgutil

import (
	"bytes"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"

	"github.com/disintegration/imaging"
)

// DownscaleJPEG 把图片缩到最多 maxWidth 宽并转成 JPEG。
//
// 解码/编码失败时原样返回（宁可不缩，也不能把图弄丢）。
func DownscaleJPEG(data []byte, maxWidth int, quality int) []byte {
	if len(data) == 0 || maxWidth <= 0 {
		return data
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data
	}
	if q := quality; q <= 0 || q > 100 {
		quality = 85
	}
	dst := img
	if b := img.Bounds(); b.Dx() > maxWidth {
		dst = imaging.Resize(img, maxWidth, 0, imaging.Lanczos)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: quality}); err != nil {
		return data
	}
	// 只有确实更小才用缩略图
	if buf.Len() >= len(data) {
		return data
	}
	return buf.Bytes()
}
