package aifalse

import (
	"image/png"
	"os"
	"testing"

	nb "github.com/FloatTech/NanoBot/v2/internal"
)

// TestDrawCard 保证自检卡在拿不到基座快照时也能出图（纯本地字体 + 运行时指标）。
func TestDrawCard(t *testing.T) {
	img, err := drawCard("nanobot", nil, 0)
	if err != nil {
		t.Fatalf("drawCard: %v", err)
	}
	if img.Bounds().Dx() == 0 || img.Bounds().Dy() == 0 {
		t.Fatalf("空图: %v", img.Bounds())
	}
	// 有快照时多一行"传输方式"，尺寸不变
	tel := &nb.Telemetry{Events: 123, SendsOK: 100, SendsFailed: 2, Transport: "ws", Intents: 33554432}
	img2, err := drawCard("nanobot", tel, 7)
	if err != nil {
		t.Fatalf("drawCard with telemetry: %v", err)
	}
	if img2.Bounds().Dx() != img.Bounds().Dx() {
		t.Fatalf("宽度不该变: %v vs %v", img2.Bounds(), img.Bounds())
	}
	// 有快照时多一行"传输方式"，高度应当更大（说明高度是按行数算的）
	if img2.Bounds().Dy() <= img.Bounds().Dy() {
		t.Fatalf("多一行却没有变高: %v vs %v", img2.Bounds(), img.Bounds())
	}
	if testing.Verbose() {
		f, _ := os.Create("status-card.png")
		_ = png.Encode(f, img2)
		_ = f.Close()
	}
}

// TestCompactBytes: 环形带下面的容量文字要短。
func TestCompactBytes(t *testing.T) {
	cases := map[uint64]string{
		512:                      "512B",
		1536:                     "1.5K",
		15 * 1024 * 1024:         "15.0M",
		320 * 1024 * 1024 * 1024: "320G",
	}
	for in, want := range cases {
		if got := compactBytes(in); got != want {
			t.Fatalf("compactBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

// TestDiskPartitions: 至少要能列出一个真实分区（含容量）。
func TestDiskPartitions(t *testing.T) {
	parts := diskPartitions()
	if len(parts) == 0 {
		t.Skip("拿不到分区信息（容器/受限环境）")
	}
	for _, p := range parts {
		if p.Total == 0 {
			t.Fatalf("分区 %q 容量为 0", p.Mount)
		}
		if p.Used > p.Total {
			t.Fatalf("分区 %q used %d > total %d", p.Mount, p.Used, p.Total)
		}
	}
	t.Logf("%d 个分区: %+v", len(parts), parts)
}

// GPU 文本解析：PowerShell 的 CSV 会省略空列，必须按位置映射而不是要求列数一致。
func TestParsePowerShellVideo(t *testing.T) {
	out := "\"Name\",\"DriverVersion\",\"AdapterRAM\"\r\n" +
		"\"GameViewer Virtual Display Adapter\",\"15.6.5.199\",\r\n" +
		"\"AMD Radeon (TM) Graphics\",\"31.0.21925.1001\",\"536870912\"\r\n"
	g := parsePowerShellVideo(out)
	if g.Name != "AMD Radeon (TM) Graphics" {
		t.Fatalf("型号解析错误: %q", g.Name)
	}
	if g.Driver != "31.0.21925.1001" {
		t.Fatalf("驱动解析错误: %q", g.Driver)
	}
	if g.MemTotal != 536870912 {
		t.Fatalf("显存解析错误: %d", g.MemTotal)
	}
	if usableGPU("GameViewer Virtual Display Adapter") {
		t.Fatal("虚拟显示器不应被采用")
	}
	if usableGPU("Microsoft Basic Display Adapter") {
		t.Fatal("基础显示适配器不应被采用")
	}
}

func TestParseWMICVideo(t *testing.T) {
	out := "Node,AdapterRAM,DriverVersion,Name\r\n" +
		"PC,,31.0.21925.1001,AMD Radeon (TM) Graphics\r\n"
	g, ok := parseWMICVideo(out)
	if !ok || g.Name != "AMD Radeon (TM) Graphics" {
		t.Fatalf("wmic 解析失败: %+v ok=%v", g, ok)
	}
}

// 跨厂商 GPU 计数器解析（Windows PDH：利用率 / 已用 / 上限）。
func TestParseGPUCounters(t *testing.T) {
	util, used, total, ok := parseGPUCounters("2.7 478150656 536870912\r\n")
	if !ok {
		t.Fatal("应解析成功")
	}
	if util != 2.7 || used != 478150656 || total != 536870912 {
		t.Fatalf("解析值不对: %v %v %v", util, used, total)
	}

	// 只有利用率也算可用（显存计数器偶尔读不到）
	if u, _, _, ok := parseGPUCounters("12.5"); !ok || u != 12.5 {
		t.Fatal("只有利用率时也应可用")
	}

	// 空输出/非数字 → 判定失败，卡片上不显示 GPU 段落
	if _, _, _, ok := parseGPUCounters(""); ok {
		t.Fatal("空输出不应可用")
	}
	if _, _, _, ok := parseGPUCounters("N/A N/A N/A"); ok {
		t.Fatal("非数字不应可用")
	}
}

// ACPI 热区温度解析（开尔文 → 摄氏度，按热区名区分 GPU/CPU）。
func TestParseThermalZones(t *testing.T) {
	out := "\\_tz.cpuz=329.5\r\n\\_tz.gfxz=298.15\r\n\\_tz.batz=294\r\n\\_tz.chgz=0\r\n"
	gpu, cpu, ok := parseThermalZones(out)
	if !ok {
		t.Fatal("应解析成功")
	}
	if int(gpu) != 25 {
		t.Fatalf("GPU 温度应为 25°C，得到 %.1f", gpu)
	}
	if int(cpu) != 56 {
		t.Fatalf("CPU 温度应为 56°C，得到 %.1f", cpu)
	}

	// 没有 gfx 热区时不应瞎给 GPU 温度
	gpu2, cpu2, ok2 := parseThermalZones("\\_tz.cpuz=330\r\n")
	if gpu2 != 0 || !ok2 || cpu2 <= 0 {
		t.Fatalf("只有 CPU 热区时应只返回 CPU 温度: gpu=%.1f cpu=%.1f ok=%v", gpu2, cpu2, ok2)
	}

	// 明显不合理的值要丢弃
	if _, _, ok3 := parseThermalZones("\\_tz.gfxz=1\r\n"); ok3 {
		t.Fatal("异常值不应被接受")
	}
}

// 一次 PowerShell 合并输出的解析。
func TestParseGPUAll(t *testing.T) {
	g, cpuTemp, ok := parseGPUAll("AMD Radeon|31.0.21925.1001|7.5|478150656|536870912|298.15|329.15\n")
	if !ok {
		t.Fatal("应解析成功")
	}
	if g.Name != "AMD Radeon" || g.Driver != "31.0.21925.1001" {
		t.Fatalf("型号/驱动错误: %+v", g)
	}
	if !g.HasUtil || int(g.Util) != 7 {
		t.Fatalf("利用率错误: %v", g.Util)
	}
	if g.MemUsed != 478150656 || g.MemTotal != 536870912 {
		t.Fatalf("显存错误: %d/%d", g.MemUsed, g.MemTotal)
	}
	if int(g.Temp) != 25 || int(cpuTemp) != 56 {
		t.Fatalf("温度错误: gpu=%.1f cpu=%.1f", g.Temp, cpuTemp)
	}

	// 虚拟显卡要被过滤
	if _, _, ok := parseGPUAll("Todesk Virtual Display|1.0|0|0|0|0|0"); ok {
		t.Fatal("虚拟显卡不应被接受")
	}
}
