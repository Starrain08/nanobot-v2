package score

// 上游假设 pic.re 返回 jpeg/png，但现在它会给 image/webp，fio.LoadImage 解不了，
// 结果是"签到成功，但签到图生成失败: image: unknown format"。这里在落盘前把
// webp 转成 png，其余格式原样返回。

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"os/exec"
	"time"

	_ "image/gif"
	_ "image/jpeg"

	"golang.org/x/image/webp"
)

// ensureDecodable 返回 fio/gg 能解码的图片数据。
//
// 支持的输入：jpeg / png / gif / webp（webp 会转成 png）。
// AVIF 标准库解不了：先尝试 ffmpeg（有就转），没有则返回 nil，
// 让调用方去换下一个图源——绝不能把 AVIF 原样落盘，否则签到图必然生成失败。
func ensureDecodable(data []byte) []byte {
	if len(data) == 0 {
		return nil
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err == nil {
		return data
	}
	if img, err := webp.Decode(bytes.NewReader(data)); err == nil {
		var buf bytes.Buffer
		if png.Encode(&buf, img) == nil {
			return buf.Bytes()
		}
	}
	if isAVIF(data) {
		if converted, err := avifToPNG(data); err == nil {
			return converted
		}
	}
	return nil
}

// isAVIF 判断是不是 AVIF/HEIC（ftyp box 里的 brand）。
func isAVIF(data []byte) bool {
	if len(data) < 12 || string(data[4:8]) != "ftyp" {
		return false
	}
	brand := string(data[8:12])
	return brand == "avif" || brand == "avis" || brand == "heic" || brand == "mif1"
}

// avifToPNG 用系统 ffmpeg 把 AVIF 转成 PNG；没有 ffmpeg 就报错。
func avifToPNG(data []byte) ([]byte, error) {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-v", "error", "-i", "pipe:0",
		"-f", "image2pipe", "-vcodec", "png", "pipe:1")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return nil, fmt.Errorf("ffmpeg 转码失败: %v", err)
	}
	if _, _, derr := image.Decode(bytes.NewReader(out)); derr != nil {
		return nil, derr
	}
	return out, nil
}
