package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"strings"

	"github.com/disintegration/imaging"
	_ "golang.org/x/image/webp"
)

const (
	// VisualAlgThumbNCC 是基于规范化灰度缩略图的多尺度局部归一化互相关（ZNCC）视觉参考算法。
	// 它不是密码学摘要，仅用于裁切/压缩后的“弱派生匹配”。
	VisualAlgThumbNCC = "thumb-ncc-v1"

	WeakVisualThreshold = 0.82

	weakThumbMaxSide = 64
	weakThumbVersion = 1
	weakMinRefSide   = 16
	weakMinQuerySide = 12
)

// BuildVisualReference 从图片字节生成视觉参考（alg / sha256(payload) / base64(payload)）。
// 仅支持可解码的常见图片（JPEG/PNG/GIF/WebP）；视觉参考不替代原文件摘要。
func BuildVisualReference(data []byte) (alg, digestHex, payloadB64 string, err error) {
	img, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err != nil {
		return "", "", "", fmt.Errorf("无法解码图片: %w", err)
	}
	gray, w, h, err := normalizeGrayThumb(img, weakThumbMaxSide)
	if err != nil {
		return "", "", "", err
	}
	raw := make([]byte, 3+w*h)
	raw[0] = weakThumbVersion
	raw[1] = byte(w)
	raw[2] = byte(h)
	copy(raw[3:], gray)
	sum := sha256.Sum256(raw)
	return VisualAlgThumbNCC, hex.EncodeToString(sum[:]), base64.StdEncoding.EncodeToString(raw), nil
}

// normalizeGrayThumb 将图片按长边缩放到 maxSide 并转为灰度字节数组（0..255）。
// 透明区域先合成到白色背景，减少 PNG 透明图转 JPEG 后的差异。
func normalizeGrayThumb(img image.Image, maxSide int) (pix []byte, w, h int, err error) {
	b := img.Bounds()
	ow, oh := b.Dx(), b.Dy()
	if ow < 1 || oh < 1 {
		return nil, 0, 0, errors.New("图片尺寸非法")
	}
	gray := image.NewGray(image.Rect(0, 0, ow, oh))
	for y := 0; y < oh; y++ {
		for x := 0; x < ow; x++ {
			c := color.NRGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
			a := uint32(c.A)
			r := (uint32(c.R)*a + 255*(255-a)) / 255
			g := (uint32(c.G)*a + 255*(255-a)) / 255
			bl := (uint32(c.B)*a + 255*(255-a)) / 255
			lum := (299*r + 587*g + 114*bl + 500) / 1000
			gray.SetGray(x, y, color.Gray{Y: uint8(lum)})
		}
	}
	if ow >= oh {
		w = maxSide
		h = int(math.Round(float64(oh) * float64(maxSide) / float64(ow)))
	} else {
		h = maxSide
		w = int(math.Round(float64(ow) * float64(maxSide) / float64(oh)))
	}
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	resized := imaging.Resize(gray, w, h, imaging.Lanczos)
	out := make([]byte, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			out[y*w+x] = color.GrayModel.Convert(resized.At(x, y)).(color.Gray).Y
		}
	}
	return out, w, h, nil
}

func decodeVisualPayload(payloadB64 string) (w, h int, pix []byte, err error) {
	raw, err := base64.StdEncoding.DecodeString(payloadB64)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("视觉参考 base64 非法: %w", err)
	}
	if len(raw) < 3 || raw[0] != weakThumbVersion {
		return 0, 0, nil, errors.New("视觉参考版本非法")
	}
	w, h = int(raw[1]), int(raw[2])
	if w < 4 || h < 4 || w > weakThumbMaxSide || h > weakThumbMaxSide {
		return 0, 0, nil, errors.New("视觉参考尺寸非法")
	}
	if len(raw) != 3+w*h {
		return 0, 0, nil, errors.New("视觉参考长度非法")
	}
	return w, h, raw[3:], nil
}

func grayFullFromImage(data []byte) ([]byte, int, int, error) {
	img, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("无法解码图片: %w", err)
	}
	b := img.Bounds()
	ow, oh := b.Dx(), b.Dy()
	if ow < weakMinQuerySide || oh < weakMinQuerySide {
		return nil, 0, 0, fmt.Errorf("图片尺寸过小（%dx%d），无法进行视觉匹配", ow, oh)
	}
	pix := make([]byte, ow*oh)
	for y := 0; y < oh; y++ {
		for x := 0; x < ow; x++ {
			c := color.NRGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
			a := uint32(c.A)
			r := (uint32(c.R)*a + 255*(255-a)) / 255
			g := (uint32(c.G)*a + 255*(255-a)) / 255
			bl := (uint32(c.B)*a + 255*(255-a)) / 255
			pix[y*ow+x] = uint8((299*r + 587*g + 114*bl + 500) / 1000)
		}
	}
	return pix, ow, oh, nil
}

// MatchVisualReference 对视觉参考和查询图片做多尺度滑动 ZNCC 匹配，返回最高相似度（0..1）。
// 该分数仅表示视觉局部相关性，不是密码学完整性。
func MatchVisualReference(payloadB64 string, queryData []byte) (score float64, err error) {
	rw, rh, ref, err := decodeVisualPayload(payloadB64)
	if err != nil {
		return 0, err
	}
	qpix, qw, qh, err := grayFullFromImage(queryData)
	if err != nil {
		return 0, err
	}
	// 参考图积分图用于 O(1) 计算局部均值/方差。
	integral := make([]int64, (rw+1)*(rh+1))
	integralSq := make([]int64, (rw+1)*(rh+1))
	iw := rw + 1
	for y := 0; y < rh; y++ {
		var rowSum, rowSq int64
		for x := 0; x < rw; x++ {
			v := int64(ref[y*rw+x])
			rowSum += v
			rowSq += v * v
			integral[(y+1)*iw+(x+1)] = integral[y*iw+(x+1)] + rowSum
			integralSq[(y+1)*iw+(x+1)] = integralSq[y*iw+(x+1)] + rowSq
		}
	}
	rectSum := func(a []int64, x, y, w, h int) int64 {
		return a[(y+h)*iw+(x+w)] - a[y*iw+(x+w)] - a[(y+h)*iw+x] + a[y*iw+x]
	}

	qAspect := float64(qw) / float64(qh)
	// 可放置的最大模板高度：保证模板宽度不超过参考宽度。
	maxTH := rh
	if t := int(math.Floor(float64(rw) / qAspect)); t < maxTH {
		maxTH = t
	}
	minTH := int(math.Ceil(float64(rh) * 0.20))
	if minTH < weakMinQuerySide {
		minTH = weakMinQuerySide
	}
	if maxTH < weakMinQuerySide || minTH > maxTH {
		return 0, errors.New("查询图片比例与参考图片不匹配")
	}
	// 查询图先缩小到最大候选模板大小附近，降低重采样成本。
	steps := 14
	best := -1.0
	for si := 0; si < steps; si++ {
		th := maxTH
		if steps > 1 {
			th = maxTH - si*(maxTH-minTH)/(steps-1)
		}
		if th < minTH {
			th = minTH
		}
		tw := int(math.Round(float64(th) * qAspect))
		if tw < weakMinQuerySide || tw > rw || tw < 1 {
			continue
		}
		// 将查询图片缩放到模板尺寸并提取灰度。
		qImg := image.NewGray(image.Rect(0, 0, qw, qh))
		qImg.Pix = qpix
		qImg.Stride = qw
		tmp := imaging.Resize(qImg, tw, th, imaging.Lanczos)
		n := tw * th
		tpl := make([]float64, n)
		var sumT float64
		for y := 0; y < th; y++ {
			for x := 0; x < tw; x++ {
				v := float64(color.GrayModel.Convert(tmp.At(x, y)).(color.Gray).Y)
				tpl[y*tw+x] = v
				sumT += v
			}
		}
		meanT := sumT / float64(n)
		var normT2 float64
		for i := range tpl {
			tpl[i] -= meanT
			normT2 += tpl[i] * tpl[i]
		}
		if normT2 < 1e-6 {
			continue
		}
		normT := math.Sqrt(normT2)
		// 滑动窗口归一化互相关。
		for y := 0; y+th <= rh; y++ {
			for x := 0; x+tw <= rw; x++ {
				s := float64(rectSum(integral, x, y, tw, th))
				sq := float64(rectSum(integralSq, x, y, tw, th))
				meanR := s / float64(n)
				varR2 := sq - s*s/float64(n)
				if varR2 < 1e-6 {
					continue
				}
				dot := 0.0
				for j := 0; j < th; j++ {
					refRow := ref[(y+j)*rw+x : (y+j)*rw+x+tw]
					tplRow := tpl[j*tw : (j+1)*tw]
					for i := 0; i < tw; i++ {
						dot += (float64(refRow[i]) - meanR) * tplRow[i]
					}
				}
				sc := dot / (math.Sqrt(varR2) * normT)
				if sc > best {
					best = sc
				}
			}
		}
	}
	if best < 0 {
		return 0, errors.New("无法计算视觉相似度")
	}
	if best > 1 {
		best = 1
	}
	return best, nil
}

// VisualCheckResult 是弱派生匹配的结果。
type VisualCheckResult struct {
	SignatureValid bool
	VisualScore    float64
	Threshold      float64
	VisualMatch    bool
}

// VerifyVisualArtifact 校验弱视觉信封：
//  1. 用公钥验证元数据清单签名（保证视觉参考摘要和原始元数据未被篡改）；
//  2. 校验视觉参考数据摘要；
//  3. 对查询图片做弱视觉匹配，分数达到阈值视为弱派生匹配通过。
func VerifyVisualArtifact(env *Envelope, data []byte) (VisualCheckResult, error) {
	var out VisualCheckResult
	out.Threshold = WeakVisualThreshold
	if env == nil {
		return out, errors.New("nil envelope")
	}
	raw, err := MarshalEnvelope(env)
	if err != nil {
		return out, err
	}
	checked, alg, pub, sig, err := ParseEnvelope(raw)
	if err != nil {
		return out, err
	}
	_ = alg
	if checked.VisualAlg == "" || checked.VisualDigest == "" || checked.VisualData == "" {
		return out, errors.New("不是弱派生匹配信封")
	}
	payloadRaw, err := base64.StdEncoding.DecodeString(checked.VisualData)
	if err != nil {
		return out, errors.New("视觉参考不是合法 base64")
	}
	sum := sha256.Sum256(payloadRaw)
	if hex.EncodeToString(sum[:]) != strings.ToLower(checked.VisualDigest) {
		return out, errors.New("视觉参考摘要不匹配")
	}
	ok, err := verifyManifest(checked.Algorithm, pub, checked.ManifestBytes(), sig, checked.Prehash, checked.HashAlg)
	if err != nil {
		return out, err
	}
	out.SignatureValid = ok
	if !ok {
		return out, nil
	}
	if len(data) == 0 {
		return out, errors.New("弱派生匹配需要完整图片内容")
	}
	score, err := MatchVisualReference(checked.VisualData, data)
	if err != nil {
		return out, err
	}
	out.VisualScore = score
	out.VisualMatch = score >= WeakVisualThreshold
	return out, nil
}
