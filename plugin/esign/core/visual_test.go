package core

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"testing"
	"time"
)

func makeTestImage(w, h int, seed int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r := uint8((x*255/w + seed*37) % 256)
			g := uint8((y*255/h + seed*71) % 256)
			b := uint8(((x+y)*255/(w+h) + seed*113) % 256)
			img.SetRGBA(x, y, color.RGBA{r, g, b, 255})
		}
	}
	// 添加明显几何块/条纹，模拟真实图片的局部结构。
	for y := 30; y < h-25; y += 5 {
		for x := 30; x < w-25; x++ {
			if (x/18+y/14+seed)%5 == 0 {
				img.SetRGBA(x, y, color.RGBA{uint8(240 - seed*17), uint8(40 + seed*23), 80, 255})
			}
		}
	}
	for i := 0; i < 6; i++ {
		cx := 50 + (i*53+seed*11)%(w-100)
		cy := 45 + (i*37+seed*7)%(h-90)
		for dy := -18; dy <= 18; dy++ {
			for dx := -18; dx <= 18; dx++ {
				if dx*dx+dy*dy <= 18*18 {
					img.SetRGBA(cx+dx, cy+dy, color.RGBA{uint8(30 + i*35), 220, uint8(200 - i*25), 255})
				}
			}
		}
	}
	return img
}

func encodePNGTest(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestWeakVisualCropCompressionMatch(t *testing.T) {
	orig := makeTestImage(480, 360, 3)
	origBytes := encodePNGTest(t, orig)
	alg, digest, payload, err := BuildVisualReference(origBytes)
	if err != nil {
		t.Fatal(err)
	}
	if alg != VisualAlgThumbNCC || len(digest) != 64 || payload == "" {
		t.Fatalf("unexpected visual ref: alg=%q digest=%q", alg, digest)
	}
	// 裁切到中间约 55% 区域，做质量 35 的 JPEG 压缩。
	crop := image.Rect(110, 70, 390, 300)
	var jb bytes.Buffer
	if err := jpeg.Encode(&jb, imageCropper(orig, crop), &jpeg.Options{Quality: 35}); err != nil {
		t.Fatal(err)
	}
	score, err := MatchVisualReference(payload, jb.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("crop+jpeg35 score=%.4f threshold=%.2f", score, WeakVisualThreshold)
	if score < WeakVisualThreshold {
		t.Fatalf("cropped+compressed score %.4f below threshold %.2f", score, WeakVisualThreshold)
	}
	// 不相关图片不应达到阈值。
	other := encodePNGTest(t, makeTestImage(480, 360, 11))
	oscore, err := MatchVisualReference(payload, other)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("unrelated score=%.4f", oscore)
	if oscore >= WeakVisualThreshold {
		t.Fatalf("unrelated image score %.4f unexpectedly >= threshold %.2f", oscore, WeakVisualThreshold)
	}
}

func imageCropper(img image.Image, r image.Rectangle) image.Image {
	out := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for y := 0; y < r.Dy(); y++ {
		for x := 0; x < r.Dx(); x++ {
			out.Set(x, y, img.At(r.Min.X+x, r.Min.Y+y))
		}
	}
	return out
}

func TestWeakAndHybridEnvelopeVerification(t *testing.T) {
	orig := makeTestImage(400, 300, 5)
	origBytes := encodePNGTest(t, orig)
	alg, digest, payload, err := BuildVisualReference(origBytes)
	if err != nil {
		t.Fatal(err)
	}
	// 生成裁切+压缩的 JPEG 查询图。
	var jb bytes.Buffer
	if err := jpeg.Encode(&jb, imageCropper(orig, image.Rect(90, 60, 320, 250)), &jpeg.Options{Quality: 40}); err != nil {
		t.Fatal(err)
	}
	query := jb.Bytes()
	digestHex, size, _ := HashBytesWithAlg(origBytes, HashSHA256)
	var pub, priv []byte
	a, _ := Lookup("ed25519")
	pub, priv, _ = a.KeyGen()
	key := &KeyRecord{KeyID: "K0123456789AB", OwnerUID: 1, Algorithm: a.ID,
		PublicKey: base64.StdEncoding.EncodeToString(pub), PrivateKey: base64.StdEncoding.EncodeToString(priv)}
	now := time.Now().Unix()
	for _, mode := range []string{ImageModeWeak, ImageModeHybrid} {
		env, err := SignArtifact(SignParams{
			Key: key, Mode: ModeHash, Prehash: PrehashLegacy, HashAlg: HashSHA256,
			FileName: "orig.png", ContentType: "image/png", FileSize: size, Digest: digestHex,
			IssuedAt: now, ExpiresAt: now + 3600, Nonce: "0123456789abcdef0123456789abcdef",
			ImageMatchMode: mode, VisualAlg: alg, VisualDigest: digest, VisualData: payload,
		})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := MarshalEnvelope(env)
		parsed, _, _, _, err := ParseEnvelope(raw)
		if err != nil {
			t.Fatalf("parse %s: %v", mode, err)
		}
		chk, err := VerifyVisualArtifact(parsed, query)
		if err != nil || !chk.SignatureValid || !chk.VisualMatch {
			t.Fatalf("%s weak check: %+v err=%v", mode, chk, err)
		}
		// 篡改视觉参考或模式必须导致解析/签名校验失败。
		bad := *parsed
		bad.VisualData = base64.StdEncoding.EncodeToString(encodePNGTest(t, makeTestImage(400, 300, 9)))
		chkBad, err := VerifyVisualArtifact(&bad, query)
		if err == nil && chkBad.SignatureValid {
			t.Fatalf("tampered visual data should fail for %s", mode)
		}
		bad2 := *parsed
		bad2.ImageMatchMode = ImageModeWeak
		if mode == ImageModeWeak {
			bad2.ImageMatchMode = ImageModeHybrid
		}
		chkMode, err := VerifyVisualArtifact(&bad2, query)
		if err == nil && chkMode.SignatureValid {
			t.Fatalf("tampering image_match_mode should fail manifest signature for %s", mode)
		}
	}
	_ = math.Abs(0)
}
