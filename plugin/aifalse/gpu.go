package aifalse

// GPU 状态采集。
//
// 优先用 nvidia-smi（能拿到利用率/显存/温度），
// 没有 N 卡或没有 nvidia-smi 时退回系统接口读型号与驱动：
//   Windows: wmic Win32_VideoController（失败再试 PowerShell CIM）
//   Linux:   lspci（尽力而为）
// 全部失败就返回零值，卡片上不显示 GPU 段落。

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// gpuInfo 是一块显卡的状态快照。
type gpuInfo struct {
	Name     string  // 型号
	Driver   string  // 驱动版本
	Util     float64 // 利用率百分比（0-100，未知为 0）
	MemUsed  uint64  // 已用显存（字节）
	MemTotal uint64  // 总显存（字节）
	Temp     float64 // 温度（摄氏度，未知为 0）
	HasUtil  bool    // 是否真的拿到了利用率
	cpuTemp  float64 // 顺带拿到的 CPU 温度（摄氏度），仅内部使用
}

var errTimeout = errors.New("命令超时")

// known 判断是否采到了有效信息。
func (g gpuInfo) known() bool { return g.Name != "" }

// detectGPU 采集显卡状态。
//
// N 卡优先 nvidia-smi（信息最全）；其他显卡（Intel/AMD）在 Windows 上
// 用系统性能计数器拿利用率与显存占用——这两个计数器对所有 WDDM 显卡都有效，
// 也是任务管理器显示 GPU 使用率的数据来源。
// gpuCache 缓存一次采集结果：PowerShell 一次要几秒，短时间重复自检没必要重采。
var gpuCache struct {
	mu  sync.Mutex
	g   gpuInfo
	at  time.Time
	ttl time.Duration
}

// detectGPUCached 带 20 秒缓存。
func detectGPUCached() gpuInfo {
	gpuCache.mu.Lock()
	defer gpuCache.mu.Unlock()
	if gpuCache.ttl == 0 {
		gpuCache.ttl = 20 * time.Second
	}
	if !gpuCache.at.IsZero() && time.Since(gpuCache.at) < gpuCache.ttl {
		return gpuCache.g
	}
	g := detectGPU()
	gpuCache.g, gpuCache.at = g, time.Now()
	return g
}

func detectGPU() gpuInfo {
	if g, ok := nvidiaSMI(); ok {
		return g
	}
	switch runtime.GOOS {
	case "windows":
		// 先试"一次拿齐"；拿不到再走分步兜底
		if g, cpuTemp, ok := windowsGPUAll(); ok {
			g.cpuTemp = cpuTemp
			return g
		}
		g := windowsGPU()
		if util, used, total, ok := windowsGPUCounters(); ok {
			g.Util, g.HasUtil = util, true
			if used > 0 {
				g.MemUsed = used
			}
			if total > 0 && g.MemTotal < total {
				g.MemTotal = total
			}
		}
		return g
	case "linux":
		return linuxGPU()
	}
	return gpuInfo{}
}

// windowsGPUCounters 用 PDH 计数器读 GPU 利用率与显存（任何厂商的显卡都支持）。
//
//	\GPU Engine(*)\Utilization Percentage  → 取所有引擎的最大值（≈任务管理器的"GPU 使用率"）
//	\GPU Adapter Memory(*)\Dedicated Usage  → 专用显存已用
//	\GPU Adapter Memory(*)\Dedicated Limit  → 专用显存上限
func windowsGPUCounters() (util float64, used, total uint64, ok bool) {
	script := `$ErrorActionPreference='SilentlyContinue'
$u=(Get-Counter '\GPU Engine(*)\Utilization Percentage').CounterSamples | Measure-Object -Property CookedValue -Maximum
$m=(Get-Counter '\GPU Adapter Memory(*)\Dedicated Usage').CounterSamples | Measure-Object -Property CookedValue -Sum
$l=(Get-Counter '\GPU Adapter Memory(*)\Dedicated Limit').CounterSamples | Measure-Object -Property CookedValue -Sum
"$([math]::Round($u.Maximum,2)) $([math]::Round($m.Sum,0)) $([math]::Round($l.Sum,0))"`
	out, err := runWithTimeout(8*time.Second, "powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil {
		return 0, 0, 0, false
	}
	return parseGPUCounters(out)
}

// parseGPUCounters 解析 PowerShell 输出的 "利用率 已用 上限" 三个数。
func parseGPUCounters(out string) (util float64, used, total uint64, ok bool) {
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) < 1 {
		return 0, 0, 0, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, 0, 0, false
	}
	util = v
	if len(fields) > 1 {
		if f, err := strconv.ParseFloat(fields[1], 64); err == nil && f > 0 {
			used = uint64(f)
		}
	}
	if len(fields) > 2 {
		if f, err := strconv.ParseFloat(fields[2], 64); err == nil && f > 0 {
			total = uint64(f)
		}
	}
	if util <= 0 && used == 0 && total == 0 {
		return 0, 0, 0, false
	}
	return util, used, total, true
}

// nvidiaSMI 走 nvidia-smi，信息最全。
func nvidiaSMI() (gpuInfo, bool) {
	out, err := runWithTimeout(3*time.Second, "nvidia-smi",
		"--query-gpu=name,memory.used,memory.total,utilization.gpu,temperature.gpu,driver_version",
		"--format=csv,noheader,nounits")
	if err != nil {
		return gpuInfo{}, false
	}
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(out), "\n", 2)[0])
	parts := strings.Split(line, ",")
	if len(parts) < 3 {
		return gpuInfo{}, false
	}
	trim := func(s string) string { return strings.TrimSpace(s) }
	g := gpuInfo{
		Name:    trim(parts[0]),
		HasUtil: true,
	}
	if v, err := strconv.ParseFloat(trim(parts[1]), 64); err == nil {
		g.MemUsed = uint64(v) * 1024 * 1024 // MiB → B
	}
	if v, err := strconv.ParseFloat(trim(parts[2]), 64); err == nil {
		g.MemTotal = uint64(v) * 1024 * 1024
	}
	if len(parts) > 3 {
		if v, err := strconv.ParseFloat(trim(parts[3]), 64); err == nil {
			g.Util = v
		}
	}
	if len(parts) > 4 {
		if v, err := strconv.ParseFloat(trim(parts[4]), 64); err == nil {
			g.Temp = v
		}
	}
	if len(parts) > 5 {
		g.Driver = trim(parts[5])
	}
	if g.Name == "" {
		return gpuInfo{}, false
	}
	return g, true
}

// windowsGPU 用 wmic / PowerShell 读显卡型号与驱动。
// windowsGPUAll 用一次 PowerShell 调用把所有 GPU 信息取回来。
//
// 拆成多次调用每次都得起一个 PowerShell（各 1-3 秒），自检会明显变慢；
// 合并后通常 2-4 秒就能全部拿到。
func windowsGPUAll() (g gpuInfo, cpuTemp float64, ok bool) {
	script := `$ErrorActionPreference='SilentlyContinue'
$vc = Get-CimInstance Win32_VideoController | Where-Object { $_.Name -notmatch 'Virtual|Basic|Parsec|Docker' } | Select-Object -First 1
$u = (Get-Counter '\GPU Engine(*)\Utilization Percentage').CounterSamples | Measure-Object -Property CookedValue -Maximum
$m = (Get-Counter '\GPU Adapter Memory(*)\Dedicated Usage').CounterSamples | Measure-Object -Property CookedValue -Sum
$l = (Get-Counter '\GPU Adapter Memory(*)\Dedicated Limit').CounterSamples | Measure-Object -Property CookedValue -Sum
$tz = (Get-Counter '\Thermal Zone Information(*)\Temperature').CounterSamples
$gt = ($tz | Where-Object { $_.InstanceName -match 'gfx|gpu' } | Select-Object -First 1).CookedValue
$ct = ($tz | Where-Object { $_.InstanceName -match 'cpuz|cpu' } | Select-Object -First 1).CookedValue
"$($vc.Name)|$($vc.DriverVersion)|$($u.Maximum)|$($m.Sum)|$($l.Sum)|$gt|$ct"`
	out, err := runWithTimeout(12*time.Second, "powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil {
		return gpuInfo{}, 0, false
	}
	return parseGPUAll(out)
}

// parseGPUAll 解析 "型号|驱动|利用率|已用|上限|GPU温度K|CPU温度K"。
func parseGPUAll(out string) (g gpuInfo, cpuTemp float64, ok bool) {
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(out), "\n", 2)[0])
	if line == "" || !strings.Contains(line, "|") {
		return gpuInfo{}, 0, false
	}
	f := strings.Split(line, "|")
	at := func(i int) string {
		if i < len(f) {
			return strings.TrimSpace(f[i])
		}
		return ""
	}
	g.Name = at(0)
	g.Driver = at(1)
	if v, err := strconv.ParseFloat(at(2), 64); err == nil {
		g.Util, g.HasUtil = v, true
	}
	if v, err := strconv.ParseFloat(at(3), 64); err == nil && v > 0 {
		g.MemUsed = uint64(v)
	}
	if v, err := strconv.ParseFloat(at(4), 64); err == nil && v > 0 {
		g.MemTotal = uint64(v)
	}
	if v, err := strconv.ParseFloat(at(5), 64); err == nil && v > 0 {
		if c := v - 273.15; c > -20 && c < 150 {
			g.Temp = c
		}
	}
	if v, err := strconv.ParseFloat(at(6), 64); err == nil && v > 0 {
		if c := v - 273.15; c > -20 && c < 150 {
			cpuTemp = c
		}
	}
	if !usableGPU(g.Name) {
		return gpuInfo{}, cpuTemp, cpuTemp > 0
	}
	return g, cpuTemp, true
}

func windowsGPU() gpuInfo {
	if out, err := runWithTimeout(4*time.Second, "wmic",
		"path", "win32_VideoController", "get", "Name,DriverVersion,AdapterRAM", "/format:csv"); err == nil {
		if g, ok := parseWMICVideo(out); ok {
			return g
		}
	}
	// wmic 在新系统上可能已被移除，退回 PowerShell
	out, err := runWithTimeout(6*time.Second, "powershell", "-NoProfile", "-Command",
		"Get-CimInstance Win32_VideoController | Select-Object -First 3 Name,DriverVersion,AdapterRAM | ConvertTo-Csv -NoTypeInformation")
	if err != nil {
		return gpuInfo{}
	}
	return parsePowerShellVideo(out)
}

// parseWMICVideo 解析 wmic csv（列为 Node,AdapterRAM,DriverVersion,Name，顺序不固定，按表头来）。
func parseWMICVideo(out string) (gpuInfo, bool) {
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	var header []string
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		fields := strings.Split(line, ",")
		if header == nil {
			header = fields
			continue
		}
		g := gpuInfo{}
		for i, h := range header {
			if i >= len(fields) {
				break // 该列为空时 PowerShell 会省略，按缺省处理
			}
			switch strings.TrimSpace(h) {
			case "Name":
				g.Name = fields[i]
			case "DriverVersion":
				g.Driver = fields[i]
			case "AdapterRAM":
				if v, err := strconv.ParseUint(strings.TrimSpace(fields[i]), 10, 64); err == nil {
					g.MemTotal = v
				}
			}
		}
		if usableGPU(g.Name) {
			return g, true
		}
	}
	return gpuInfo{}, false
}

// parsePowerShellVideo 解析 ConvertTo-Csv 的输出。
func parsePowerShellVideo(out string) gpuInfo {
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	var header []string
	for _, raw := range lines {
		// 注意：不能整行去引号，否则字段边界会被破坏；交给 splitCSVLine 逐字段处理
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		fields := splitCSVLine(line)
		if header == nil {
			header = fields
			continue
		}
		g := gpuInfo{}
		for i, h := range header {
			if i >= len(fields) {
				break
			}
			switch strings.TrimSpace(h) {
			case "Name":
				g.Name = fields[i]
			case "DriverVersion":
				g.Driver = fields[i]
			case "AdapterRAM":
				if v, err := strconv.ParseUint(strings.TrimSpace(fields[i]), 10, 64); err == nil {
					g.MemTotal = v
				}
			}
		}
		if usableGPU(g.Name) {
			return g
		}
	}
	return gpuInfo{}
}

// splitCSVLine 按逗号切分，忽略引号包起来的逗号（型号里偶尔有）。
func splitCSVLine(line string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	for _, r := range line {
		switch {
		case r == '"':
			inQuote = !inQuote
		case r == ',' && !inQuote:
			out = append(out, strings.Trim(strings.TrimSpace(cur.String()), "\""))
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	out = append(out, strings.Trim(strings.TrimSpace(cur.String()), "\""))
	return out
}

// usableGPU 过滤掉虚拟/远程桌面的伪显卡。
func usableGPU(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	for _, bad := range []string{"microsoft basic", "remote display", "virtual", "parsec", "docker"} {
		if strings.Contains(n, bad) {
			return false
		}
	}
	return true
}

// linuxGPU 在 Linux 上用 lspci 尽力识别型号。
func linuxGPU() gpuInfo {
	out, err := runWithTimeout(3*time.Second, "lspci")
	if err != nil {
		return gpuInfo{}
	}
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(strings.ToLower(line), "vga") && !strings.Contains(strings.ToLower(line), "3d controller") {
			continue
		}
		if i := strings.LastIndex(line, ": "); i >= 0 {
			return gpuInfo{Name: strings.TrimSpace(line[i+2:])}
		}
	}
	return gpuInfo{}
}

// runWithTimeout 跑一个外部命令并限制耗时（自检是低频指令，但不能卡住）。
func runWithTimeout(d time.Duration, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	done := make(chan struct{}, 1)
	var out []byte
	var err error
	go func() {
		out, err = cmd.Output()
		done <- struct{}{}
	}()
	select {
	case <-done:
		return string(out), err
	case <-time.After(d):
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return "", errTimeout
	}
}

// ---- 温度：不装第三方程序也能读 ----
//
// Windows 的性能计数器里有一组 ACPI 热区：
//
//	\Thermal Zone Information(*)\Temperature   单位开尔文，每台机器若干热区
//	实例名形如 \_tz.cpuz（CPU）、\_tz.gfxz（显卡）、\_tz.batz（电池）…
//
// 这是主板固件上报的分区温度，不需要任何额外软件；缺点是个别台式机固件
// 只给一个笼统的热区，这时就按"取不到"处理，不瞎猜。
//
// Linux 走 hwmon：/sys/class/drm/card*/device/hwmon/hwmon*/temp1_input（毫摄氏度）。

// readTemps 返回 (GPU 温度, CPU 温度, 是否有值)，单位摄氏度。
func readTemps() (gpuTemp, cpuTemp float64, ok bool) {
	if runtime.GOOS == "windows" {
		return windowsThermalZones()
	}
	if runtime.GOOS == "linux" {
		return linuxHwmonTemps()
	}
	return 0, 0, false
}

// windowsThermalZones 解析 ACPI 热区温度。
func windowsThermalZones() (gpuTemp, cpuTemp float64, ok bool) {
	out, err := runWithTimeout(6*time.Second, "powershell", "-NoProfile", "-NonInteractive", "-Command",
		"(Get-Counter '\\Thermal Zone Information(*)\\Temperature').CounterSamples | ForEach-Object { $_.InstanceName + '=' + $_.CookedValue }")
	if err != nil {
		return 0, 0, false
	}
	return parseThermalZones(out)
}

// parseThermalZones 解析 "实例名=开尔文" 行。
func parseThermalZones(out string) (gpuTemp, cpuTemp float64, ok bool) {
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		i := strings.LastIndex(line, "=")
		if i <= 0 {
			continue
		}
		name := strings.ToLower(line[:i])
		kelvin, err := strconv.ParseFloat(strings.TrimSpace(line[i+1:]), 64)
		if err != nil || kelvin <= 0 {
			continue
		}
		celsius := kelvin - 273.15
		if celsius < -20 || celsius > 150 { // 明显不合理的值直接丢弃
			continue
		}
		switch {
		case strings.Contains(name, "gfx"), strings.Contains(name, "gpu"):
			if gpuTemp == 0 {
				gpuTemp = celsius
			}
		case strings.Contains(name, "cpuz"), strings.Contains(name, "cpu"):
			if cpuTemp == 0 {
				cpuTemp = celsius
			}
		}
	}
	return gpuTemp, cpuTemp, gpuTemp > 0 || cpuTemp > 0
}

// linuxHwmonTemps 从 hwmon 读显卡温度。
func linuxHwmonTemps() (gpuTemp, cpuTemp float64, ok bool) {
	cards, err := filepath.Glob("/sys/class/drm/card*/device/hwmon/hwmon*/temp1_input")
	if err != nil {
		return 0, 0, false
	}
	for _, p := range cards {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
		if err != nil || v <= 0 {
			continue
		}
		gpuTemp = v / 1000.0
		break
	}
	return gpuTemp, 0, gpuTemp > 0
}
