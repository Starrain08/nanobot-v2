package xiaotu

// 图片与名字表随插件内置，运行期同步到 data/xiaotu/。
//
// 上游把图片放在 data/xiaotu/ 里由用户自行维护；这样做的好处是用户可以随时
// 增删图片，所以这里只在文件缺失时补齐，不覆盖已有内容。

import (
	"embed"
	"os"
	"path/filepath"

	log "github.com/sirupsen/logrus"
)

//go:embed assets
var assetsFS embed.FS

// ensureAssets 把内置素材补齐到数据目录（已存在的不覆盖）。
func ensureAssets() error {
	entries, err := assetsFS.ReadDir("assets")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataFolder, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		dst := filepath.Join(dataFolder, e.Name())
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		data, err := assetsFS.ReadFile("assets/" + e.Name())
		if err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func init() {
	if err := ensureAssets(); err != nil {
		log.Warnln("[xiaotu] 素材同步失败:", err)
	}
}
