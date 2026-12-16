package gif

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/FloatTech/floatbox/file"
	"github.com/FloatTech/gg/factory"
	"github.com/sirupsen/logrus"
)

// 素材源，按顺序依次尝试（主源失效时自动切换备用源）。
//
// 上游原先用 gitea.seku.su（第三方 gitea），仓库迁到 GitHub 后经常 404；
// 这里按社区修复版的思路，改用官方素材仓库 + jsDelivr CDN 兜底。
// 实测（2026-12）：ghproxy / gh-proxy 两个代理都返回 530，旧 gitea 也是 530，
// jsDelivr 时通时断；**raw.githubusercontent 反而是最稳的**（58KB 素材约 2 秒）。
// 所以顺序改成 raw → jsDelivr → 代理，每源再重试一次。
var materialURLs = [...]string{
	`https://raw.githubusercontent.com/FloatTech/zbp-gif-materials/master/`,
	`https://cdn.jsdelivr.net/gh/FloatTech/zbp-gif-materials@master/`,
	`https://ghproxy.net/https://raw.githubusercontent.com/FloatTech/zbp-gif-materials/master/`,
	`https://gh-proxy.com/https://raw.githubusercontent.com/FloatTech/zbp-gif-materials/master/`,
	`https://gitea.seku.su/fumiama/ImageMaterials/raw/branch/master/`,
}

// attemptsPerURL 是每个素材源的重试次数（网络抖动很常见）。
const attemptsPerURL = 3

// dlMaterial 依次尝试各素材源，任一成功即返回。
//
// 每个源都有 10 秒超时：floatbox 的 web.GetData 走的是 http.DefaultClient
// （Timeout=0），图源"连上但不吐数据"时会永久阻塞；gif 又是单并发，
// 一条挂死的下载就会把整个插件锁死。
func dlMaterial(name string) (data []byte, err error) {
	client := &http.Client{Timeout: 15 * time.Second}
	for _, u := range materialURLs {
		for i := 0; i < attemptsPerURL; i++ {
			data, err = getWith(client, u+name)
			if err == nil && len(data) > 0 {
				return data, nil
			}
			logrus.Debugln("[gif] 素材源失败", u, err)
			time.Sleep(200 * time.Millisecond)
		}
	}
	return nil, err
}

// getWith 用给定 client 下载并限制大小（素材都是几十 KB）。
func getWith(client *http.Client, u string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}

type context struct {
	usrdir      string
	headimgsdir []string
}

func dlchan(name string, s *string, wg *sync.WaitGroup, exit func(error)) {
	defer wg.Done()
	target := datapath + `materials/` + name
	if file.IsNotExist(target) {
		data, err := dlMaterial(name)
		if err != nil {
			_ = os.Remove(target)
			exit(err)
			return
		}
		f, err := os.Create(target)
		if err != nil {
			exit(err)
			return
		}
		_, err = f.Write(data)
		_ = f.Close()
		if err != nil {
			_ = os.Remove(target)
			exit(err)
			return
		}
		logrus.Debugln("[gif] dl", name, "to", target, "succeeded")
	} else {
		logrus.Debugln("[gif] dl", name, "exists at", target)
	}
	*s = target
}

func dlblock(name string) (string, error) {
	target := datapath + `materials/` + name
	if file.IsNotExist(target) {
		data, err := dlMaterial(name)
		if err != nil {
			_ = os.Remove(target)
			return "", err
		}
		f, err := os.Create(target)
		if err != nil {
			return "", err
		}
		_, err = f.Write(data)
		_ = f.Close()
		if err != nil {
			_ = os.Remove(target)
			return "", err
		}
		logrus.Debugln("[gif] dl", name, "to", target, "succeeded")
	} else {
		logrus.Debugln("[gif] dl", name, "exists at", target)
	}
	return target, nil
}

func dlrange(prefix string, end int, wg *sync.WaitGroup, exit func(error)) []string {
	if file.IsNotExist(datapath + `materials/` + prefix) {
		err := os.MkdirAll(datapath+`materials/`+prefix, 0755)
		if err != nil {
			exit(err)
			return nil
		}
	}
	c := make([]string, end)
	for i := range c {
		wg.Add(1)
		go dlchan(prefix+"/"+strconv.Itoa(i)+".png", &c[i], wg, exit)
	}
	return c
}

// 新的上下文
func newContext(user int64, atUser int64) *context {
	c := new(context)
	c.usrdir = datapath + "users/" + strconv.FormatInt(atUser, 10) + `/`
	_ = os.MkdirAll(c.usrdir, 0755)
	c.headimgsdir = make([]string, 2)
	c.headimgsdir[0] = datapath + "users/" + strconv.FormatInt(atUser, 10) + ".gif"
	c.headimgsdir[1] = datapath + "users/" + strconv.FormatInt(user, 10) + ".gif"
	return c
}

func loadFirstFrames(paths []string, size int) (imgs []*factory.Factory, err error) {
	imgs = make([]*factory.Factory, size)
	for i := range imgs {
		imgs[i], err = factory.LoadFirstFrame(paths[i], 0, 0)
		if err != nil {
			return nil, err
		}
	}
	return imgs, nil
}
