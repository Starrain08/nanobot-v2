package gif

// 字体解析。
//
// 上游所有文字类命令都用 `file.GetLazyData(text.BoldFontFile, ...)`：它会去
// zbpdata 拉 md5 索引再下载 Font/regular-bold.ttf 到**本插件的数据目录**
// （data/gif/Font/）。实测这条链路现在直接失败（镜像 530 / 索引 404），于是
// "你的XXX / 万能表情 / 采访"等文字命令全部报 `status code: 530`。
//
// 本基座已经随包带了字体（data/Font/*.ttf|otf），签到卡也是用它们渲染的，
// 这里优先用本地字体，取不到再退回原来的懒加载。

import (
	"os"
	"path/filepath"

	"github.com/FloatTech/floatbox/file"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/img/text"
)

// boldFontFiles 是按优先级排列的本地字体候选（粗体优先）。
var boldFontFiles = []string{
	"GlowSansSC-Normal-ExtraBold.ttf",
	"regular-bold.ttf",
	"Impact.ttf",
	"FOT-Yuruka Std.ttf",
	"regular.ttf",
}

// boldFont 返回可用于 gg.ParseFontFace 的字体字节。
func boldFont() ([]byte, error) {
	for _, root := range []string{
		file.BOTPATH + "/data/Font",
		"data/Font",
	} {
		for _, name := range boldFontFiles {
			p := filepath.Join(root, name)
			if data, err := os.ReadFile(p); err == nil && len(data) > 0 {
				return data, nil
			}
		}
	}
	// 兜底：仍然走上游懒加载（服务器上如果配好了字体缓存也能用）
	return file.GetLazyData(text.BoldFontFile, control.Md5File, true)
}
