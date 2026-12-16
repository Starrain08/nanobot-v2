package aifalse

// 系统信息与背景图：都走本机/网络，不经过任何 QQ 接口。
//
// 上游用 OneBot 的 get_status、get_friend_list 取"机器人状态"，那在官方 API 下
// 不存在；但 CPU、内存、磁盘、开机时长本来就是本机数据，用 gopsutil 直接读
// 更准确，也不受平台接口变动影响。

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/FloatTech/floatbox/file"
	"github.com/FloatTech/floatbox/web"
	"github.com/FloatTech/gg"
	"github.com/FloatTech/zbputils/control"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/sirupsen/logrus"
	_ "golang.org/x/image/webp"
)

const (
	// bgSources 依次尝试：第一个与上游一致（pic.re），国内常连不上；
	// 后面两个是国内直出图片的图床，作为兜底。
	backgroundURL = "https://pic.re/image"
	referer       = "https://weibo.com/"
	// bgCacheFor 是背景图的复用时长，与上游一致：一天换一张。
	bgCacheFor = 24 * time.Hour
	// bgRetryAfter 下载失败后多久再试，避免图床抽风时每条自检都卡网。
	bgRetryAfter = 10 * time.Minute
)

// diskPart 是一个磁盘分区。
type diskPart struct {
	Mount string // Windows 是 "C:"，Linux 是 "/" "/home"
	Used  uint64
	Total uint64
}

// sysInfo 是一次本机状态快照。
type sysInfo struct {
	CPUPercent float64
	MemUsed    uint64
	MemTotal   uint64
	Disks      []diskPart // 全部分区，不只机器人所在盘
	GPU        gpuInfo    // 显卡状态（可能为空）
	CPUTemp    float64    // CPU 温度（摄氏度，未知为 0）
	Uptime     time.Duration
	Platform   string
	Hostname   string
}

// readSysInfo 采集本机状态；单项失败不影响其它项。
func readSysInfo() sysInfo {
	var si sysInfo
	// cpu.Percent 要一段采样窗口；50ms 在内核上经常测不出负载，
	// 200ms 才有稳定读数（自检本来就是低频指令，这点延迟无感）。
	if p, err := cpu.Percent(200*time.Millisecond, false); err == nil && len(p) > 0 {
		si.CPUPercent = p[0]
	}
	if v, err := mem.VirtualMemory(); err == nil {
		si.MemUsed, si.MemTotal = v.Used, v.Total
	}
	si.Disks = diskPartitions()
	si.GPU = detectGPUCached()
	// 温度：合并采集时已经顺带拿到 CPU 温度；没拿到再用 ACPI/hwmon 补一次
	if si.GPU.cpuTemp > 0 {
		si.CPUTemp = si.GPU.cpuTemp
	}
	if si.GPU.Temp == 0 || si.CPUTemp == 0 {
		if gpuTemp, cpuTemp, ok := readTemps(); ok {
			if si.GPU.Temp == 0 && gpuTemp > 0 {
				si.GPU.Temp = gpuTemp
			}
			if si.CPUTemp == 0 && cpuTemp > 0 {
				si.CPUTemp = cpuTemp
			}
		}
	}
	if u, err := host.Uptime(); err == nil {
		si.Uptime = time.Duration(u) * time.Second
	}
	if hi, err := host.Info(); err == nil {
		si.Platform = hi.Platform + " " + hi.PlatformVersion
		si.Hostname = hi.Hostname
	}
	return si
}

var (
	bgMu   sync.Mutex
	bgImg  image.Image
	bgAt   time.Time
	bgFail time.Time
)

// diskPartitions 列出所有真实分区（跳过光驱、内存盘、容量未知的挂载点）。
//
// gopsutil 的 Partitions(false) 只返回物理分区；Windows 上挂载点是 "C:" 这种，
// 每个分区单独统计，不再只看机器人所在盘。
func diskPartitions() []diskPart {
	parts, err := disk.Partitions(false)
	if err != nil {
		if wd, err2 := os.Getwd(); err2 == nil {
			if d, err3 := disk.Usage(wd); err3 == nil {
				return []diskPart{{Mount: "data", Used: d.Used, Total: d.Total}}
			}
		}
		return nil
	}
	seen := make(map[string]bool, 8)
	out := make([]diskPart, 0, len(parts))
	for _, p := range parts {
		if seen[p.Mountpoint] {
			continue
		}
		// 只保留真正可用的容量信息；光驱等会返回 total=0
		u, err := disk.Usage(p.Mountpoint)
		if err != nil || u.Total == 0 {
			continue
		}
		seen[p.Mountpoint] = true
		out = append(out, diskPart{Mount: p.Mountpoint, Used: u.Used, Total: u.Total})
	}
	// Windows 上按盘符排序，Linux 上按挂载点
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Mount < out[j-1].Mount; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// background 返回自检卡的底图。
//
// 与上游同源：先把 https://pic.re/image 解析成真实地址再下载，按天缓存。
// 失败时沿用旧图；一张都没有就返回 nil，让调用方画渐变底——
// 图床抽风不该让自检不可用。
func background() image.Image {
	// 先在锁外判断缓存，命中就直接返回（绝大多数自检走这条）
	bgMu.Lock()
	now := time.Now()
	if bgImg != nil && now.Sub(bgAt) < bgCacheFor {
		img := bgImg
		bgMu.Unlock()
		return img
	}
	if !bgFail.IsZero() && now.Sub(bgFail) < bgRetryAfter {
		img := bgImg
		bgMu.Unlock()
		return img
	}
	bgMu.Unlock()

	// 下载**必须在锁外**：pic.re 的 HEAD/GET 可能很慢，持锁会把后续每一次
	// 自检都堵在 mutex 上（goroutine 越堆越多）。并发重复下载几张图可以接受。
	img, err := downloadBackground()

	bgMu.Lock()
	defer bgMu.Unlock()
	if err != nil {
		bgFail = now
		if bgImg == nil {
			logrus.Warnf("[aifalse] 背景图获取失败，改用纯色底（%v）", err)
		}
		return bgImg
	}
	bgImg, bgAt, bgFail = img, now, time.Time{}
	return bgImg
}

// realURLWithTimeout 带超时地跟随一次跳转，拿最终地址。
func realURLWithTimeout(raw string, timeout time.Duration) (string, error) {
	client := &http.Client{Timeout: timeout}
	req, err := http.NewRequest(http.MethodHead, raw, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)")
	req.Header.Set("Referer", referer)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	return resp.Request.URL.String(), nil
}

// bgFallbacks 是 pic.re 不可用时的备用图源（都直接返回图片字节）。
var bgFallbacks = []string{
	"https://t.mwm.moe/pc",
	"https://api.dujin.org/bing/1920.php",
	"https://api.btstu.cn/sjbz/api.php?lx=dongman&format=images",
}

// downloadBackground 依次尝试图源，任何一个拿到可解码的图片就返回。
func downloadBackground() (image.Image, error) {
	var lastErr error
	// 与上游一致：先解析 pic.re 的真实地址（它是个跳转）。
	// AnimeAPI 的 GetRealURL 内部是裸 http.Head（无超时），这里套一层自己的
	// 带超时实现，避免图床不响应时把自检卡死。
	if realURL, err := realURLWithTimeout(backgroundURL, 8*time.Second); err == nil {
		if img, err := fetchImage(realURL, referer); err == nil {
			return img, nil
		} else {
			lastErr = err
		}
	} else {
		lastErr = err
	}
	for _, u := range bgFallbacks {
		if img, err := fetchImage(u, ""); err == nil {
			return img, nil
		} else {
			lastErr = err
		}
	}
	// 所有图源都不可用时用随包发布的 Control/kanban.png 兜底，
	// 保证自检卡一定有背景，而不是退回纯色。
	if img, err := localBackground(); err == nil {
		return img, nil
	} else {
		lastErr = err
	}
	return nil, lastErr
}

// localBackground 读取随包发布的素材当兜底背景。
func localBackground() (image.Image, error) {
	data, err := file.GetLazyData("Control/kanban.png", control.Md5File, false)
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	return img, err
}

func fetchImage(url, ref string) (image.Image, error) {
	client := web.NewDefaultClient()
	client.Timeout = 20 * time.Second
	data, err := web.RequestDataWith(client, url, "", ref, "", nil)
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return img, nil
}

// drawBackground 把底图等比铺满整张卡片再压一层暗色，保证前景可读；
// 没有底图时画渐变。
func drawBackground(dc *gg.Context, w, h float64, bg image.Image) {
	if bg == nil {
		grad := gg.NewLinearGradient(0, 0, w, h)
		grad.AddColorStop(0, mustColor("#2b2f3a"))
		grad.AddColorStop(1, mustColor("#4a3b52"))
		dc.SetFillStyle(grad)
		dc.DrawRectangle(0, 0, w, h)
		dc.Fill()
		return
	}
	bw, bh := float64(bg.Bounds().Dx()), float64(bg.Bounds().Dy())
	scale := w / bw
	if h/bh > scale {
		scale = h / bh
	}
	// 居中裁切：先缩放，再用一个和卡片等大的裁剪区
	dc.Push()
	dc.ScaleAbout(scale, scale, w/2, h/2)
	dc.DrawImageAnchored(bg, int(w/2), int(h/2), 0.5, 0.5)
	dc.Pop()

	dc.SetRGBA255(0, 0, 0, 165)
	dc.DrawRectangle(0, 0, w, h)
	dc.Fill()
}

// humanBytePair 显示成 "3.1 GB / 15.6 GB（20%）"。
func humanBytePair(used, total uint64) string {
	if total == 0 {
		return "-"
	}
	return fmt.Sprintf("%s / %s（%s）",
		humanBytes(used), humanBytes(total), humanPercent(float64(used)/float64(total)+1e-9))
}

// humanPercent 把 0.87 显示成 "87%"。
func humanPercent(v float64) string {
	return fmt.Sprintf("%.0f%%", v*100)
}
