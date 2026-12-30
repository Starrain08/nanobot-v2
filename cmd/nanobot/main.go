// Command nanobot runs the QQ-official backend for the ZeroBot kernel.
//
//	nanobot -config bots.yaml          # run configured bots
//	nanobot -appid ... -secret ...     # run one bot from flags
//	nanobot -demo                      # self-contained demo against a fake platform
package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
	"gopkg.in/yaml.v3"

	// 必须排在插件之前：它的 init 要在 zbputils/control 之前执行。
	_ "github.com/FloatTech/NanoBot/v2/internal/bootstrap"

	"github.com/FloatTech/floatbox/file"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
	"github.com/FloatTech/NanoBot/v2/internal/logx"
	"github.com/FloatTech/NanoBot/v2/internal/prefetch"
	"github.com/FloatTech/NanoBot/v2/internal/render"

	// 插件的加载顺序就是优先级顺序（数字越小越先执行），与 ZeroBot-Plugin
	// 的 main.go 一致；plugin/prio 会解析这份文件生成优先级表。
	// 注释掉某一行即可停用该插件。
	//
	// ----------------------------高优先级区---------------------------- //
	// 前置能力检查：必须排在所有插件之前，才能在"娶群友"这类指令上先做拦截。
	_ "github.com/FloatTech/NanoBot/v2/plugin/guard"
	_ "github.com/FloatTech/NanoBot/v2/plugin/manage"
	_ "github.com/FloatTech/NanoBot/v2/plugin/manager"

	// ----------------------------中优先级区---------------------------- //
	_ "github.com/FloatTech/NanoBot/v2/plugin/aifalse"
	_ "github.com/FloatTech/NanoBot/v2/plugin/breakrepeat"
	_ "github.com/FloatTech/NanoBot/v2/plugin/btn"
	_ "github.com/FloatTech/NanoBot/v2/plugin/buckshot"
	_ "github.com/FloatTech/NanoBot/v2/plugin/chat"
	_ "github.com/FloatTech/NanoBot/v2/plugin/choose"
	_ "github.com/FloatTech/NanoBot/v2/plugin/chrev"
	_ "github.com/FloatTech/NanoBot/v2/plugin/cpstory"
	_ "github.com/FloatTech/NanoBot/v2/plugin/dish"
	_ "github.com/FloatTech/NanoBot/v2/plugin/esign"
	_ "github.com/FloatTech/NanoBot/v2/plugin/feedback"
	_ "github.com/FloatTech/NanoBot/v2/plugin/fortune"
	_ "github.com/FloatTech/NanoBot/v2/plugin/funny"
	_ "github.com/FloatTech/NanoBot/v2/plugin/gif"
	_ "github.com/FloatTech/NanoBot/v2/plugin/httpcat"
	_ "github.com/FloatTech/NanoBot/v2/plugin/joinverify"
	_ "github.com/FloatTech/NanoBot/v2/plugin/mcfish"
	_ "github.com/FloatTech/NanoBot/v2/plugin/qqwife"
	_ "github.com/FloatTech/NanoBot/v2/plugin/robbery"
	_ "github.com/FloatTech/NanoBot/v2/plugin/roulette"
	_ "github.com/FloatTech/NanoBot/v2/plugin/runcode"
	_ "github.com/FloatTech/NanoBot/v2/plugin/score"
	// 具名依赖已去掉：shindan 的浏览器清理走 nb.RegisterShutdown 自注册，
	// 于是「注释掉这一行 import = 停用该插件」对 shindan 也成立了。
	_ "github.com/FloatTech/NanoBot/v2/plugin/shindan"
	_ "github.com/FloatTech/NanoBot/v2/plugin/tarot"
	_ "github.com/FloatTech/NanoBot/v2/plugin/vuln"
	_ "github.com/FloatTech/NanoBot/v2/plugin/wallet"
	_ "github.com/FloatTech/NanoBot/v2/plugin/wife"
	_ "github.com/FloatTech/NanoBot/v2/plugin/xiaotu"

	// ----------------------------低优先级区---------------------------- //
	_ "github.com/FloatTech/NanoBot/v2/plugin/base16384"
	_ "github.com/FloatTech/NanoBot/v2/plugin/cybercat"
	_ "github.com/FloatTech/NanoBot/v2/plugin/testmode"

	// plugin 包只负责运行期护栏（新群自动开启响应），不含插件。
	_ "github.com/FloatTech/NanoBot/v2/plugin"
)

func main() {
	var (
		cfgPath   = flag.String("config", "", "path to a YAML config (list of bots)")
		appID     = flag.String("appid", "", "bot AppID")
		secret    = flag.String("secret", "", "bot AppSecret")
		dataDir   = flag.String("data", "data", "data directory (id map, plugin data)")
		debug     = flag.Bool("D", false, "debug logging")
		demo      = flag.Bool("demo", false, "run a self-contained demo (no credentials)")
		smoke     = flag.Bool("smoke", false, "start with the webhook transport and verify it end to end")
		fontCheck = flag.Bool("fontcheck", false, "report font/asset resolution and exit")
		check     = flag.Bool("check", false, "run the built-in self checks and exit")
		prewarm   = flag.Bool("prefetch", false, "download public assets (fonts etc.) and exit")
		github    = flag.Bool("github", false, "prefer GitHub over mirrors for lazy data")
		intents   = flag.Int("intents", 0, "override the intents bitmask (diagnostics, e.g. 16777216 = only GROUP_MEMBER_EVENT)")
	)
	flag.Parse()

	// 彩色分级的日志：基座用的 bot 日志与 ZeroBot/zbputils 的标准 logger 都切过去。
	logx.Setup(*debug)

	if *github {
		file.SkipOriginal = false // 默认走镜像；加 -github 恢复"GitHub 优先"
	}
	if *prewarm {
		fmt.Println("[*] 预热公共数据（字体/素材）...")
		ok, failed := prefetch.Run(*dataDir)
		fmt.Printf("[*] 预热结束：已就绪 %d 个，失败 %d 个\n", ok, failed)
		if failed > 0 {
			os.Exit(1) // 让启动脚本能把"预热失败"显式暴露出来
		}
		return
	}
	if *check {
		runSelfCheck()
		return
	}
	if *fontCheck {
		runFontCheck()
		return
	}
	if *demo {
		runDemo()
		return
	}
	if *smoke {
		runSmoke()
		return
	}

	// 没显式给 -config / -appid 时，自动在"当前目录 / 程序目录 / 上一级"找
	// bots.yaml。这样双击 bin\nanobot.exe 也能直接启动（以前会 fatal 闪退）。
	cfg := *cfgPath
	if cfg == "" && *appID == "" {
		if p, ok := findConfig(); ok {
			cfg = p
			fmt.Printf("[启动] 未指定 -config，自动使用 %s\n", p)
		}
	}

	var cfgs []nb.Config
	if cfg != "" {
		raw, err := os.ReadFile(cfg)
		if err != nil {
			wd, _ := os.Getwd()
			fatal("read config %q 失败: %v\n"+
				"当前工作目录是 %s。若用快捷方式 / 计划任务 / 服务启动，请把起始位置（工作目录）设成本目录，"+
				"或改用绝对路径：-config D:\\bot\\nanobot-v2\\bots.yaml", cfg, err, wd)
		}
		if err := yaml.Unmarshal(raw, &cfgs); err != nil {
			fatal("parse config: %v", err)
		}
	} else if *appID != "" && *secret != "" {
		cfgs = []nb.Config{{AppID: *appID, Secret: *secret}}
	} else {
		fatal("need -config, or -appid and -secret (or -demo)")
	}
	if len(cfgs) == 0 {
		fatal("config contains no bots")
	}
	if *intents != 0 {
		for i := range cfgs {
			cfgs[i].Intents = *intents
		}
		fmt.Printf("[启动] intents 已被 -intents 覆盖为 %d（%s）\n", *intents, strings.Join(nb.IntentNames(*intents), " "))
	}

	var (
		drivers []zero.Driver
		bots    []*nb.Bot
		nicks   []string
		supers  []int64
	)
	for i := range cfgs {
		if cfgs[i].DataDir == "" {
			cfgs[i].DataDir = fmt.Sprintf("%s/bot%d", *dataDir, i)
		}
		if cfgs[i].Debug == false {
			cfgs[i].Debug = *debug
		}
		bot, err := nb.New(cfgs[i])
		if err != nil {
			fatal("bot %d: %v", i, err)
		}
		bots = append(bots, bot)
		drivers = append(drivers, nb.NewDriver(bot))
		nicks = append(nicks, cfgs[i].NickName...)
		supers = append(supers, bot.SuperUserIDs()...)
	}
	defer func() {
		for _, b := range bots {
			_ = b.Close()
		}
	}()

	if len(supers) == 0 {
		fmt.Println("[提示] 未配置超管：在 bots.yaml 填 super_openids，群内发 /我的ID 可查 openid")
	}
	if len(cfgs) > 1 {
		// ZeroBot 的 SuperUsers/NickName 是进程级单例；多 bot 只能取并集。
		// 这里显式说出来，避免"给 A 配的超管在 B 上也是超管"被当成漏洞。
		fmt.Printf("[提示] 多机器人共享 ZeroBot 全局权限：超管/昵称取各 bot 配置的并集（%d 个超管 id），任一超管对所有 bot 生效\n", len(supers))
	}
	// 启动即报一次"我在哪、读哪个配置、数据写到哪"，出路径问题时不用猜。
	wd, _ := os.Getwd()
	absData, _ := filepath.Abs(*dataDir)
	fmt.Printf("[启动] cwd=%s\n[启动] config=%s data=%s\n", wd, cfg, absData)

	// 首次启动时后台并行预热公共数据（字体/素材），别让第一条指令等下载。
	// 目录跟随 -data（默认 data），不要写死，否则改过数据目录后会往错的地方下载。
	prefetch.Start(*dataDir)
	for _, b := range bots {
		t := b.Telemetry()
		fmt.Printf("[启动] selfID=%d transport=%s intents=%d (%s)\n",
			t.SelfID, t.Transport, t.Intents, strings.Join(nb.IntentNames(t.Intents), " "))
		if t.Intents&(1<<25) == 0 {
			fmt.Println("[警告] intents 未包含 GROUP_AND_C2C_EVENT(1<<25)，群里不会收到任何消息")
		}
		if t.Intents&(1<<24) == 0 {
			fmt.Println("[警告] intents 未包含 GROUP_MEMBER_EVENT(1<<24)，入群/退群/入群申请事件收不到")
		}
	}
	zero.Run(&zero.Config{
		// ZeroBot default is "/"; being explicit keeps 管理命令 与 ZeroBot-Plugin 一致。
		CommandPrefix:  "", // 前缀在事件层剥离，OnCommand/OnPrefix 都能命中
		NickName:       nicks,
		SuperUsers:     supers,
		Driver:         drivers,
		MaxProcessTime: 4 * time.Minute,
	})

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	fmt.Println("shutting down")
	// 插件在 init 里注册的清理钩子（shindan 的常驻 Edge、其它子进程等）。
	// 以前这里直接调 shindan.CloseBrowser()，main 因此必须具名导入该插件，
	// 注释掉 import 就编译失败；现在 main 不需要认识任何具体插件。
	nb.RunShutdown()
}

// runFontCheck reports whether image rendering can work on this machine.
func runFontCheck() {
	if env := os.Getenv("NB_FONT"); env != "" {
		fmt.Println("[*] NB_FONT =", env)
	}
	if p, err := render.FontPath("data/Font"); err != nil {
		fmt.Println("[x] 字体:", err)
		fmt.Println("    渲染会回退为文本；设置 NB_FONT 指向 .ttf/.ttc 即可启用图片")
	} else {
		fmt.Println("[ok] 字体:", p)
	}
	// zbputils/control 在 init() 里拉取这些素材；缺失会联网下载，失败直接 panic。
	for _, f := range []string{
		"data/Control/kanban.png",
		"data/Control/zbpuwu.png",
		"data/Control/plugins.db",
	} {
		if _, err := os.Stat(f); err == nil {
			fmt.Println("[ok] 素材:", f)
		} else {
			fmt.Println("[!] 缺少", f, "（control 启动时会联网下载；下载失败会 panic）")
		}
	}
}

// runSelfCheck is what `start -check` runs: fonts/assets, the full event→plugin→
// reply chain on a fake platform, then the webhook signature path. Any failure
// exits non-zero through fatal.
func runSelfCheck() {
	fmt.Println("[check] 1/3 字体与素材")
	runFontCheck()
	fmt.Println()
	fmt.Println("[check] 2/3 事件 → 插件 → 回复")
	runDemo()
	fmt.Println()
	fmt.Println("[check] 3/3 Webhook 签名与分发")
	runSmoke()
	fmt.Println()
	fmt.Println("[check] PASS")
}

func fatal(format string, args ...interface{}) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	// 双击 exe 时控制台会随进程退出立刻关闭，错误根本看不见（用户反馈的"闪退"）。
	// 只在"没有任何命令行参数"这种双击场景下等回车；脚本/服务传参启动保持原语义。
	if len(os.Args) == 1 {
		fmt.Fprintln(os.Stderr, "提示：推荐用 start.bat 启动；或把 bots.yaml 放在程序目录 / 上一级目录后重试。")
		fmt.Fprint(os.Stderr, "按回车键退出...")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	}
	os.Exit(1)
}

// findConfig 在未显式指定配置时寻找 bots.yaml：当前目录 → 程序目录 → 上一级。
//
// 双击 bin\nanobot.exe 时工作目录是 bin\，配置通常在上一级；找到后把工作
// 目录切到配置所在目录，保证 data/、字体、插件数据仍落在项目根，而不是 bin\。
func findConfig() (string, bool) {
	var cands []string
	cands = append(cands, "bots.yaml")
	if exe, err := os.Executable(); err == nil && exe != "" {
		dir := filepath.Dir(exe)
		cands = append(cands,
			filepath.Join(dir, "bots.yaml"),
			filepath.Join(dir, "..", "bots.yaml"),
		)
	}
	for _, c := range cands {
		st, err := os.Stat(c)
		if err != nil || st.IsDir() {
			continue
		}
		abs, err := filepath.Abs(c)
		if err != nil {
			continue
		}
		if err := os.Chdir(filepath.Dir(abs)); err != nil {
			continue
		}
		return abs, true
	}
	return "", false
}

// runDemo boots a fake api.bot.qq.com, drives one group message through the
// whole stack (gateway payload -> OneBot event -> matcher -> send) and prints
// what the platform received.
func runDemo() {
	fp := fakeplatform.New()
	defer fp.Close()

	dir, err := os.MkdirTemp("", "nanobot-demo")
	if err != nil {
		fatal("temp dir: %v", err)
	}
	defer os.RemoveAll(dir)

	bot, err := nb.New(nb.Config{
		AppID:     "10000001",
		Secret:    "DEMO_SECRET",
		BaseURL:   fp.URL(),
		DataDir:   dir,
		Debug:     true,
		Transport: "none",
	})
	if err != nil {
		fatal("bot: %v", err)
	}
	defer bot.Close()

	zero.Run(&zero.Config{
		CommandPrefix:  "", // 前缀在事件层剥离，OnCommand/OnPrefix 都能命中
		NickName:       []string{"nanobot"},
		Driver:         []zero.Driver{nb.NewDriver(bot)},
		MaxProcessTime: 10 * time.Second,
	})

	// Let Driver.Listen subscribe before feeding events.
	time.Sleep(300 * time.Millisecond)

	// role 决定权限：管理命令要求群主/管理员（没有超管这个概念了）。
	events := []struct{ text, id, role string }{
		{"echo hello from nano", "MSG_1", "member"},
		{"ping", "MSG_2", "member"},
		{"whoami", "MSG_3", "member"},
		{"选择 火锅还是烧烤", "MSG_4", "member"}, // 原样移植的 ZeroBot 插件 choose
		{"/插件列表", "MSG_5", "owner"},      // 管理插件：查看托管插件与启停状态
		{"/服务列表", "MSG_6", "member"},     // 管理插件：服务清单卡片（素材缺失时退文本）
		{"/用法 choose", "MSG_7", "owner"}, // 管理插件：单个服务的用法/帮助文本
	}
	fmt.Printf("[demo] driving %d events\n", len(events))
	for _, e := range events {
		fmt.Printf("[demo] -> %q\n", e.text)
		e := e
		if err := bot.Feed(fakeplatform.EventAs("G_OPENID_TEST", "M_OPENID_TEST", e.role, e.text, e.id)); err != nil {
			fmt.Println("feed error:", err)
		}
		select {
		case r := <-fp.Sent:
			fmt.Printf("\n[platform] received %s %s\n  body: %s\n", r.Method, r.Path, string(r.Body))
		case <-time.After(3 * time.Second):
			fmt.Printf("\n[platform] no reply for %q within 3s\n", e.text)
		}
	}

	// Rich media: base64 -> direct upload (<=5MB) -> msg_type=7.
	img := base64.StdEncoding.EncodeToString([]byte("PNG-LIKE-BYTES"))
	if _, err := bot.SendGroup(context.Background(), "G_OPENID_TEST",
		message.Message{message.Image("base64://" + img)}); err != nil {
		fmt.Println("image send:", err)
	} else if r, ok := <-fp.Sent; ok {
		fmt.Printf("\n[platform] image -> %s\n", string(r.Body))
	}

	// Markdown: "text + markdown" is split into two messages because msg_type=2
	// may not carry content.
	if _, err := bot.SendGroup(context.Background(), "G_OPENID_TEST", message.Message{
		message.Text("markdown 示例（这一条是文本）"),
		nb.MarkdownSegment("## 标题\n\n- 列表项 1\n- 列表项 2"),
	}); err != nil {
		fmt.Println("markdown send:", err)
	} else {
		for i := 1; i <= 2; i++ {
			if r, ok := <-fp.Sent; ok {
				fmt.Printf("\n[platform] markdown#%d -> %s\n", i, string(r.Body))
			}
		}
	}

	// Markdown with a platform-hosted image: upload once, then reference the
	// qqbot-media:// link (no public URL needed).
	png := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("demo-image-bytes")...)
	if ref, err := bot.ResolveMediaImage(context.Background(), "chart.png", png); err != nil {
		fmt.Println("material upload:", err)
	} else if _, err := bot.SendGroup(context.Background(), "G_OPENID_TEST", message.Message{
		nb.MarkdownSegment("## 素材图\n\n" + nb.MarkdownImage("图表", ref, 320, 160)),
	}); err != nil {
		fmt.Println("material markdown:", err)
	} else if r, ok := <-fp.Sent; ok {
		fmt.Printf("\n[platform] markdown+material -> %s\n", string(r.Body))
	}

	// Streaming: one C2C event, three cumulative chunks.
	_ = bot.Feed(fakeplatform.C2CEvent("UO_OPENID_TEST", "hi", "MSG_C2C"))
	time.Sleep(200 * time.Millisecond)
	if s, err := bot.NewStream(context.Background(), "UO_OPENID_TEST"); err != nil {
		fmt.Println("stream:", err)
	} else {
		_ = s.Append(context.Background(), " world")
		_ = s.Finish(context.Background(), "!")
		fmt.Printf("[stream] id=%s chunks=%d\n", s.ID(), countStream(fp))
	}

	// Prove the id map is stable and persisted.
	gid := bot.IDs().IID("group", "G_OPENID_TEST")
	fmt.Printf("\n[idmap] group openid -> %d (entries=%d)\n", gid, bot.IDs().Len())
	if err := bot.IDs().Save(); err != nil {
		fmt.Println("[idmap] save:", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if st, err := bot.BotState(ctx, "G_OPENID_TEST"); err == nil {
		fmt.Printf("[bot_state] allow_proactive=%v recv=%s role=%s\n",
			st.AllowProactiveMsg, st.RecvMsgSetting, st.MemberRole)
	}
	fmt.Println("\ndemo finished")
}

// countStream counts how many stream chunks reached the platform.
func countStream(fp *fakeplatform.Platform) int {
	n := 0
	for _, r := range fp.Requests() {
		if strings.HasSuffix(r.Path, "/stream_messages") {
			n++
		}
	}
	return n
}

// runSmoke starts the bot with the real webhook transport and drives one
// callback through it: op13 verification, op0 dispatch, plugin reply.
func runSmoke() {
	fp := fakeplatform.New()
	defer fp.Close()

	port, err := freePort()
	if err != nil {
		fatal("free port: %v", err)
	}
	dir, err := os.MkdirTemp("", "nanobot-smoke")
	if err != nil {
		fatal("temp dir: %v", err)
	}
	defer os.RemoveAll(dir)

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	bot, err := nb.New(nb.Config{
		AppID: "30000001", Secret: "SMOKE_SECRET", BaseURL: fp.URL(),
		DataDir: dir, Transport: "webhook", Debug: false,
		Webhook: &nb.WebhookConfig{Addr: addr, Path: "/qqbot"},
	})
	if err != nil {
		fatal("bot: %v", err)
	}
	defer bot.Close()

	zero.Run(&zero.Config{
		CommandPrefix:  "", // 前缀在事件层剥离，OnCommand/OnPrefix 都能命中
		NickName:       []string{"nanobot"},
		Driver:         []zero.Driver{nb.NewDriver(bot)},
		MaxProcessTime: 5 * time.Second,
	})

	base := "http://" + addr + "/qqbot"
	if err := waitHTTP(base, 5*time.Second); err != nil {
		fatal("webhook never came up: %v", err)
	}
	fmt.Println("[smoke] webhook listening on", addr)

	// 时间戳必须取当前时间：webhook 对非 op13 回调有 ±10 分钟防重放校验
	// （internal/webhook.go）。写死一个旧时间戳会让 -check 永远停在
	// "stale callback"——2026-12 就是这么坏掉的（单测当时改成了当前时间，
	// 但自检这条调用链漏了，教训：改校验必须同步所有调用方）。
	now := time.Now().Unix()
	resp, err := http.Post(base, "application/json",
		strings.NewReader(fmt.Sprintf(`{"op":13,"d":{"plain_token":"tok","event_ts":"%d"}}`, now)))
	if err != nil {
		fatal("op13 post: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var v struct {
		PlainToken string `json:"plain_token"`
		Signature  string `json:"signature"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || v.PlainToken != "tok" || len(v.Signature) != 128 {
		fatal("op13 verification failed: %s", raw)
	}
	fmt.Printf("[smoke] op13 ok (signature %d hex chars)\n", len(v.Signature))

	time.Sleep(200 * time.Millisecond)
	// Every callback except op13 must be signed (X-Signature-Ed25519).
	body := string(fakeplatform.Event("G_SMOKE", "U_SMOKE", "echo smoke ok", "MSG_SMOKE"))
	ts := fmt.Sprintf("%d", now)
	seed := "SMOKE_SECRET"
	for len(seed) < ed25519.SeedSize {
		seed += seed
	}
	priv := ed25519.NewKeyFromSeed([]byte(seed[:ed25519.SeedSize]))
	req, _ := http.NewRequest("POST", base, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Signature-Timestamp", ts)
	req.Header.Set("X-Signature-Ed25519", hex.EncodeToString(ed25519.Sign(priv, []byte(ts+body))))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		fatal("op0 post: %v", err)
	}
	ack, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(ack), `"op":12`) {
		fatal("dispatch not ACKed with op12: %s", ack)
	}
	fmt.Println("[smoke] op0 ACKed with op12")

	select {
	case r := <-fp.Sent:
		fmt.Printf("[smoke] plugin reply reached platform: %s\n", string(r.Body))
		fmt.Println("[smoke] PASS")
	case <-time.After(5 * time.Second):
		fatal("[smoke] FAIL: no reply within 5s")
	}
}

// freePort asks the OS for an unused TCP port.
func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// waitHTTP polls url until any HTTP response arrives.
func waitHTTP(url string, d time.Duration) error {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		r, err := http.Post(url, "application/json", strings.NewReader(`{"op":99,"d":{}}`))
		if err == nil {
			_ = r.Body.Close()
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("timeout after %s", d)
}
