// Package esign 文件/图片签名校验插件（经典非对称 + 后量子签名）。
//
// 安全设计：
//   - v2 信封签名为哈希模式（流式摘要）与整文件模式（raw pure 文件签名 +
//     元数据清单签名）双模式；
//   - 元数据（文件名、媒体类型、大小、摘要、算法、密钥指纹、签发/过期时间、
//     nonce）全部进入规范化清单签名，改名/改时间/替换元数据均会验签失败；
//   - 标准 prehash 模式：HashML-DSA（FIPS 204）、HashSLH-DSA（FIPS 205）、
//     Ed25519ph（RFC 8032），RSA-PSS/ECDSA 使用所选 SHA-256/384/512 标准哈希签名；
//   - 密钥信任：严格（默认，需显式信任公钥指纹）/首次信任 TOFU/宽松；自己生成的
//     密钥自动加入本人信任列表；
//   - 重放防护：v2 信封带签发时间、过期时间、随机 nonce；默认严格模式下同一
//     验签作用域内每个签名只能使用一次，过期签名拒绝；
//   - 后台签名/验签：先流式下载到临时缓存，完成/失败后自动删除临时文件。
package esign

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sirupsen/logrus"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/textutil"
	"github.com/FloatTech/NanoBot/v2/plugin/esign/core"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

const (
	MaxSignatureFileBytes int64 = 16 << 20

	defaultMaxFileMB       = 512
	defaultWholeFileMaxMB  = 256
	defaultConcurrency     = 2
	defaultDownloadTimeout = 10 * time.Minute
	clockSkewSeconds       = 300
)

var (
	engine = control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "文件签名",
		Help: "【文件/图片签名】\n" +
			"签名密钥生成 <算法> [标签]\n" +
			"签名密钥列表 / 签名公钥 <密钥编号> / 签名密钥删除 <密钥编号>\n" +
			"文件签名 [密钥编号] [序号] [整文件]\n" +
			"整文件签名 [密钥编号] [序号]\n" +
			"文件验签 [序号]：可先发指令再上传原文件，或引用原文件发送确认；确认后上传一个或多个 .sig 批量验签\n" +
			"签名详情 <签名编号>\n" +
			"签名算法 / 签名帮助\n\n" +
			"【设置】\n" +
			"签名设置 [查看]\n" +
			"签名设置 哈希算法 SHA-256|SHA-384|SHA-512\n" +
			"签名设置 prehash 兼容|标准\n" +
			"签名设置 密钥信任 严格|首次信任|宽松\n" +
			"签名设置 重放保护 开启|关闭\n" +
			"签名设置 有效期 24h|无限\n" +
			"签名设置 外部兼容 独立|兼容\n" +
			"签名设置 文件名签名 纳入|不纳入\n" +
			"签名设置 图片签名 强签名|弱派生匹配|混合\n" +
			"签名设置 信任指纹 <指纹> [密钥编号]\n" +
			"签名设置 信任密钥 <本地密钥编号>\n" +
			"签名设置 取消信任 <指纹|密钥编号>\n" +
			"签名设置 信任列表\n\n" +
			"用法：附带或引用文件发送签名指令；验签先引用原文件发送「文件验签」，再上传 .sig；多附件按提示加序号；群设置需管理员（个人信任列表除外）。\n" +
			"独立模式仅本插件可验签；兼容模式输出标准原始 .sig 与 SPKI PEM .pub，外部工具可验。\n" +
			"语音/视频暂不处理。",
		PrivateDataFolder: "esign",
	})

	storeOnce        sync.Once
	sigStore         *core.Store
	interactionEngin = zero.New()

	maxFileBytes      int64
	wholeFileMaxBytes int64
	downloadTimeout   time.Duration
	jobSlots          chan struct{}
	wholeFileSem      = make(chan struct{}, 1)
	jobMu             sync.Mutex
	busyUsers         = map[int64]bool{}
	httpCli           *http.Client
)

func envInt(name string, def int) int {
	if s := strings.TrimSpace(os.Getenv(name)); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			return n
		}
	}
	return def
}

func envDuration(name string, def time.Duration) time.Duration {
	if s := strings.TrimSpace(os.Getenv(name)); s != "" {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			return d
		}
	}
	return def
}

func init() {
	maxFileBytes = int64(envInt("NB_ESIGN_MAX_FILE_MB", defaultMaxFileMB)) << 20
	wholeFileMaxBytes = int64(envInt("NB_ESIGN_WHOLE_FILE_MAX_MB", defaultWholeFileMaxMB)) << 20
	downloadTimeout = envDuration("NB_ESIGN_DOWNLOAD_TIMEOUT", defaultDownloadTimeout)
	jobSlots = make(chan struct{}, envInt("NB_ESIGN_CONCURRENCY", defaultConcurrency))

	httpCli = &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			ExpectContinueTimeout: 5 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConns:          32,
			DisableCompression:    true,
		},
	}
	engine.On("message", isEsignCommand).SetBlock(true).Handle(dispatch)
	// 先发「文件签名/整文件签名」指令后进入等待待签文件状态：仅触发者上传的下一条附件消息会被签名。
	engine.On("message", isEsignPendingSignUpload).SetBlock(true).Handle(handlePendingSignUpload)
	// 先发「文件验签」指令后进入等待原文件状态：下一条带普通附件的消息作为待验签原文件。
	engine.On("message", isEsignSourceUpload).SetBlock(true).Handle(handleSourceUpload)
	// 收到上传的 .sig（一个或多个）后与已确认原文件批量校对；此步无需指令。
	engine.On("message", isEsignAutoVerify).SetBlock(true).Handle(handleAutoVerify)
	// 独立裸引擎处理帮助/设置/算法页面的回调按钮；不依赖 control 的消息规则。
	interactionEngin.OnNotice().SetBlock(false).Handle(handleInteraction)
}

func getStore() *core.Store {
	storeOnce.Do(func() {
		sigStore = core.NewStore(engine.DataFolder())
		cleanupStaleTemps()
	})
	return sigStore
}

func tmpDirPath() string { return filepath.Join(engine.DataFolder(), "tmp") }
func scopeIDForCtx(ctx *zero.Ctx) int64 {
	if ctx.Event.GroupID != 0 {
		return ctx.Event.GroupID
	}
	return -ctx.Event.UserID
}

func cleanupStaleTemps() {
	entries, err := os.ReadDir(tmpDirPath())
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-time.Hour)
	for _, ent := range entries {
		info, ierr := ent.Info()
		if ierr != nil || info.IsDir() {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(tmpDirPath(), ent.Name()))
		}
	}
}

func tryStartJob(uid int64) (release func(), busyReason string) {
	jobMu.Lock()
	defer jobMu.Unlock()
	if busyUsers[uid] {
		return nil, "你已有签名/验签任务正在处理中，请等待完成后再试。"
	}
	select {
	case jobSlots <- struct{}{}:
		busyUsers[uid] = true
		var once sync.Once
		return func() {
			once.Do(func() {
				jobMu.Lock()
				delete(busyUsers, uid)
				jobMu.Unlock()
				<-jobSlots
			})
		}, ""
	default:
		return nil, fmt.Sprintf("当前签名/验签任务并发已满（上限 %d），请稍后再试。", cap(jobSlots))
	}
}

type command struct {
	name string
	rest string
}

func parseCommand(ctx *zero.Ctx) (command, bool) {
	if ctx == nil || ctx.Event == nil {
		return command{}, false
	}
	plain := strings.TrimSpace(textutil.Plain(ctx))
	if plain == "" {
		return command{}, false
	}
	for _, name := range []string{"签名帮助", "签名算法", "签名密钥列表"} {
		if plain == name {
			return command{name: name}, true
		}
	}
	for _, name := range []string{"签名密钥生成", "签名密钥删除", "签名公钥", "文件签名", "整文件签名", "文件验签", "签名导入", "签名详情", "签名设置"} {
		if plain == name {
			return command{name: name}, true
		}
		if strings.HasPrefix(plain, name) {
			rest := plain[len(name):]
			r, _ := utf8.DecodeRuneInString(rest)
			if unicode.IsSpace(r) {
				return command{name: name, rest: strings.TrimSpace(rest)}, true
			}
		}
	}
	return command{}, false
}

func isEsignCommand(ctx *zero.Ctx) bool {
	_, ok := parseCommand(ctx)
	return ok
}

func reply(ctx *zero.Ctx, text string) {
	ctx.SendChain(nb.MarkdownSegment(markdownReply(text)))
}

// markdownReply 把普通回复文本整理为 Markdown：首行作为标题（错误信息加粗），
// 后续条目/字段转为块引用，避免纯文本换行在客户端挤成一团。
func markdownReply(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if strings.HasPrefix(text, "#") || strings.Contains(text, "\n## ") || strings.Contains(text, "\n### ") {
		return text
	}
	lines := strings.Split(text, "\n")
	var b strings.Builder
	first := strings.TrimSpace(lines[0])
	if strings.HasPrefix(first, "【签名插件】") || strings.Contains(first, "失败") || strings.Contains(first, "出错") || strings.Contains(first, "错误") {
		b.WriteString("**" + first + "**")
	} else {
		b.WriteString("### " + first)
	}
	for _, raw := range lines[1:] {
		line := strings.TrimSpace(raw)
		if line == "" {
			b.WriteString("\n\n")
			continue
		}
		if strings.HasPrefix(line, "#") || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "- ") {
			b.WriteString("\n" + line)
			continue
		}
		if strings.Contains(line, "：") || strings.Contains(line, ":") {
			b.WriteString("\n> - " + line)
		} else {
			b.WriteString("\n> " + line)
		}
	}
	return b.String()
}

// replyWithSignerButton 发送验签结果 Markdown，并附带仅触发验签用户可点击的「查看签名者信息」按钮。
func replyWithSignerButton(ctx *zero.Ctx, text string, ownerUID int64, sigID string) {
	md := nb.MarkdownSegment(markdownReply(text))
	btn := callbackButton(ctx, ownerUID, "查看签名者信息", "signer", sigID)
	kb := nb.Keyboard{Content: &nb.KeyboardContent{Rows: []nb.Row{{Buttons: []nb.Button{btn}}}}}
	ctx.SendChain(md, nb.KeyboardSegment(kb))
}

func replyError(ctx *zero.Ctx, format string, args ...interface{}) {
	reply(ctx, "【签名插件】"+fmt.Sprintf(format, args...))
}

func sendFile(ctx *zero.Ctx, name string, data []byte) {
	ctx.SendChain(message.File("base64://"+base64.StdEncoding.EncodeToString(data), name))
}

func modeDisplay(mode string) string {
	switch mode {
	case core.ModeFile:
		return "整文件签名（file）"
	case core.ModeExternal:
		return "外部兼容签名（external）"
	default:
		return "流式哈希签名（hash）"
	}
}

// envelopeModeDisplay 展示信封的签名模式（视觉集合含弱/混合图片模式）。
func envelopeModeDisplay(env *core.Envelope) string {
	if env != nil && env.VisualAlg != "" {
		if env.ImageMatchMode == core.ImageModeHybrid {
			return "混合图片签名（hybrid）"
		}
		return "弱派生匹配签名（weak）"
	}
	if env == nil {
		return modeDisplay(core.ModeHash)
	}
	return modeDisplay(env.EffectiveMode())
}

func prehashDisplay(p string) string {
	if p == core.PrehashStandard {
		return "标准 prehash（HashML-DSA/HashSLH-DSA/Ed25519ph/标准ECDSA-RSA）"
	}
	return "兼容 pure 签名（legacy）"
}

func hashDisplay(h string) string {
	switch h {
	case core.HashSHA384:
		return "SHA-384"
	case core.HashSHA512:
		return "SHA-512"
	default:
		return "SHA-256"
	}
}

func trustDisplay(t string) string {
	switch t {
	case core.KeyTrustTOFU:
		return "首次信任（TOFU）"
	case core.KeyTrustOff:
		return "宽松（不校验信任）"
	default:
		return "严格（需显式信任公钥指纹）"
	}
}

func replayDisplay(r string) string {
	if r == core.ReplayOff {
		return "关闭（仅校验有效期）"
	}
	return "开启（作用域内每人一次）"
}

func fmtUnix(ts int64) string {
	if ts <= 0 {
		return "（无）"
	}
	return time.Unix(ts, 0).Format("2006-01-02 15:04:05")
}

func fmtExpiry(ts int64) string {
	if ts <= 0 {
		return "永久有效（无限期）"
	}
	return fmtUnix(ts)
}

func dispatch(ctx *zero.Ctx) {
	cmd, ok := parseCommand(ctx)
	if !ok {
		return
	}
	switch cmd.name {
	case "签名帮助":
		sendHelp(ctx)
	case "签名算法":
		sendAlgorithms(ctx, "")
	case "签名设置":
		handleSettings(ctx, cmd.rest)
	case "签名密钥生成":
		handleGenerateKey(ctx, cmd.rest)
	case "签名密钥列表":
		handleListKeys(ctx)
	case "签名公钥":
		handlePublicKey(ctx, cmd.rest)
	case "签名密钥删除":
		handleDeleteKey(ctx, cmd.rest)
	case "文件签名":
		handleSign(ctx, cmd.rest, core.ModeHash)
	case "整文件签名":
		handleSign(ctx, cmd.rest, core.ModeFile)
	case "签名导入":
		handleImport(ctx, cmd.rest)
	case "文件验签":
		handleVerify(ctx, cmd.rest)
	case "签名详情":
		handleDetail(ctx, cmd.rest)
	default:
		sendHelp(ctx)
	}
}

// cmdInputTag 生成官方 markdown 文本交互标签：点击后把 text 填入输入框，
// 用户可继续补充参数再发送。text/show 参数按官方要求进行 urlencode。
func cmdInputTag(text, show string) string {
	if show == "" {
		show = text
	}
	return `<qqbot-cmd-input text="` + url.QueryEscape(text) + `" show="` + url.QueryEscape(show) + `" reference="false" />`
}

// userPermission 返回「仅指定用户」可点击的按钮权限（指定触发者 openid）。
func userPermission(ctx *zero.Ctx, uid int64) *nb.Permission {
	if ctx != nil && ctx.Event != nil {
		if bot, ok := nb.BotOf(ctx.Event.SelfID); ok {
			if oid, ok := bot.IDs().OID(uid); ok && strings.TrimSpace(oid) != "" {
				return &nb.Permission{Type: 0, SpecifyUserIDs: []string{oid}}
			}
		}
	}
	// 拿不到 openid 时降级为仅管理员可点，避免对所有群员开放。
	return &nb.Permission{Type: 1}
}

// callbackButton 构造仅 ownerUID 可点击的回调按钮，data 中带 ownerUID 供服务端二次校验。
func callbackButton(ctx *zero.Ctx, ownerUID int64, label, action, extra string) nb.Button {
	data := fmt.Sprintf("esign:%s:%d", action, ownerUID)
	if extra != "" {
		data += ":" + extra
	}
	btn := nb.CallbackButton(label, data)
	btn.Action.Permission = userPermission(ctx, ownerUID)
	return btn
}

func navKeyboard(ctx *zero.Ctx) nb.Keyboard {
	owner := ctx.Event.UserID
	return nb.Keyboard{Content: &nb.KeyboardContent{Rows: []nb.Row{
		{Buttons: []nb.Button{callbackButton(ctx, owner, "签名设置", "settings", ""), callbackButton(ctx, owner, "签名算法", "algorithms", "")}},
		{Buttons: []nb.Button{callbackButton(ctx, owner, "签名帮助", "help", "")}},
	}}}
}

// sendMarkdownNav 发送带快捷回调按钮的 Markdown（普通消息回复）；按钮仅触发者本人可点。
func sendMarkdownNav(ctx *zero.Ctx, md string) {
	if ctx.Event.GroupID != 0 {
		ctx.SendChain(nb.MarkdownSegment(md), nb.KeyboardSegment(navKeyboard(ctx)))
		return
	}
	ctx.SendChain(nb.MarkdownSegment(md))
}

// sendMarkdownEvent 用 INTERACTION_CREATE 的 outer event_id 被动回复 Markdown。
func sendMarkdownEvent(ctx *zero.Ctx, outerID, md string) {
	segs := make([]message.Segment, 0, 3)
	if ctx.Event.GroupID != 0 && outerID != "" {
		segs = append(segs, nb.EventReplySegment(outerID))
	}
	segs = append(segs, nb.MarkdownSegment(md))
	if ctx.Event.GroupID != 0 {
		segs = append(segs, nb.KeyboardSegment(navKeyboard(ctx)))
		ctx.SendGroupMessage(ctx.Event.GroupID, segs)
		return
	}
	ctx.SendChain(segs...)
}

func sendHelp(ctx *zero.Ctx) {
	sendMarkdownNav(ctx, helpMarkdown())
}

// helpMarkdown 用原生 Markdown + 文本交互指令标签返回精简帮助；设置指令改为底部按钮触发。
func helpMarkdown() string {
	var b strings.Builder
	b.WriteString("# 文件签名帮助\n\n")
	b.WriteString("点击蓝色指令可填入输入框；点击底部按钮可查看设置/算法。\n\n")
	b.WriteString("## 常用指令\n\n")
	common := []struct {
		text, show, desc string
	}{
		{"文件签名 ", "文件签名 [密钥编号] [序号] [整文件]", "附带/引用文件或图片，后台签名"},
		{"整文件签名 ", "整文件签名 [密钥编号] [序号]", "整文件 raw 签名 + 元数据签名"},
		{"文件验签 ", "文件验签 [序号]", "可先发指令再上传原文件，或引用原文件发送；确认后上传一个或多个 .sig 批量验签"},
		{"签名密钥生成 ", "签名密钥生成 <算法> [标签]", "生成密钥（私钥只保存在服务端）"},
		{"签名密钥列表", "签名密钥列表", "查看密钥与公钥指纹"},
		{"签名公钥 ", "签名公钥 <密钥编号>", "导出公钥（独立=JSON，兼容=SPKI PEM）"},
		{"签名算法", "签名算法", "查看算法 ID 与简短说明"},
		{"签名详情 ", "签名详情 <签名编号>", "查看签名元数据与时间"},
		{"签名设置", "签名设置", "查看/修改设置（或点底部「签名设置」）"},
	}
	for i, c := range common {
		fmt.Fprintf(&b, "> %d. %s · %s\n", i+1, cmdInputTag(c.text, c.show), c.desc)
	}
	b.WriteString("\n## 说明\n\n")
	b.WriteString("- 验签支持先发「文件验签」再传原文件，或引用原文件发送确认；确认原文件后上传一个或多个 .sig 批量校对（单批最多 20 个）。\n")
	b.WriteString("- 附件与指令放在同一条消息，或引用刚发送的附件消息；多附件按提示加序号。\n")
	b.WriteString("- 修改群设置需管理员/超管；个人信任列表任何用户可操作。\n")
	b.WriteString("- 图片签名模式：强签名只按原字节校验；弱派生匹配/混合可对裁切压缩后的图片做弱视觉匹配（非强证明）。\n")
	b.WriteString("- 独立模式仅本插件可验签；兼容模式输出标准原始 .sig 与 SPKI PEM 公钥。\n")
	b.WriteString("- 语音/视频暂不参与签名。\n")
	return b.String()
}

// algorithmMarkdown 使用与「常用指令」一致的块引用列表样式：
// 每条算法以「- 算法ID（显示名）：说明」展示；算法 ID 是可点击的文本交互标签，
// 点击后填入「签名密钥生成 <算法> 」方便直接生成密钥。
func algorithmMarkdown() string {
	groups := []struct {
		family string
		title  string
	}{
		{"经典非对称", "经典非对称（Ed25519 / ECDSA / RSA-PSS）"},
		{"后量子", "后量子（FIPS 204 / FIPS 205）"},
	}
	var b strings.Builder
	b.WriteString("## 签名算法\n")
	for _, g := range groups {
		b.WriteString("\n### " + g.title + "\n\n")
		for _, a := range core.ListAlgorithms() {
			if a.Family != g.family {
				continue
			}
			fmt.Fprintf(&b, "> - %s（%s）：%s\n", cmdInputTag("签名密钥生成 "+a.ID+" ", a.ID), a.Display, a.Note)
		}
	}
	b.WriteString("\n用「签名密钥生成 <算法> [标签]」创建对应密钥；点击算法 ID 可自动填入输入框。")
	return b.String()
}

func sendAlgorithms(ctx *zero.Ctx, outerEventID string) {
	if outerEventID != "" {
		sendMarkdownEvent(ctx, outerEventID, algorithmMarkdown())
		return
	}
	sendMarkdownNav(ctx, algorithmMarkdown())
}

// settingsCurrentList 以块引用列表展示当前设置。
func settingsCurrentList(scope int64, cfg core.ScopeSettings) string {
	pre := "兼容"
	if cfg.Prehash == core.PrehashStandard {
		pre = "标准"
	}
	trust := "严格"
	switch cfg.KeyTrust {
	case core.KeyTrustTOFU:
		trust = "首次信任"
	case core.KeyTrustOff:
		trust = "宽松"
	}
	replay := "开启"
	if cfg.Replay == core.ReplayOff {
		replay = "关闭"
	}
	ext := "独立（independent）"
	if cfg.ExternalCompat == core.ExternalCompatible {
		ext = "兼容（compatible）"
	}
	fileSigned := "纳入（include）"
	if cfg.FileNameSigned == core.FileNameSignedExclude {
		fileSigned = "不纳入（exclude）"
	}
	imageMode := "强签名（strong）"
	switch cfg.ImageMode {
	case core.ImageModeWeak:
		imageMode = "弱派生匹配（weak）"
	case core.ImageModeHybrid:
		imageMode = "混合（hybrid）"
	}
	ttlText := fmt.Sprintf("%d 秒", cfg.TTLSeconds)
	if cfg.TTLSeconds == core.TTLInfinite {
		ttlText = "永久有效（无限期）"
	}
	return fmt.Sprintf("> - 作用域：%d\n> - 哈希算法：%s（%s）\n> - Prehash：%s（%s）\n> - 密钥信任：%s（%s）\n> - 重放保护：%s（%s）\n> - 有效期：%s\n> - 外部兼容：%s\n> - 文件名签名：%s\n> - 图片签名：%s\n",
		scope, hashDisplay(cfg.HashAlg), cfg.HashAlg, pre, cfg.Prehash, trust, cfg.KeyTrust, replay, cfg.Replay, ttlText, ext, fileSigned, imageMode)
}

func settingsOverviewMarkdown(scope int64, cfg core.ScopeSettings, uid int64) string {
	var b strings.Builder
	b.WriteString("## 签名设置\n\n### 当前签名设置\n\n")
	b.WriteString(settingsCurrentList(scope, cfg))
	b.WriteString("\n### 修改设置\n\n")
	items := []struct {
		text, show, desc string
	}{
		{"签名设置 哈希算法 ", "签名设置 哈希算法 SHA-256|SHA-384|SHA-512", "新签名的摘要算法"},
		{"签名设置 prehash ", "签名设置 prehash 兼容|标准", "标准=HashML-DSA / HashSLH-DSA / Ed25519ph"},
		{"签名设置 密钥信任 ", "签名设置 密钥信任 严格|首次信任|宽松", "验签时的公钥信任策略"},
		{"签名设置 重放保护 ", "签名设置 重放保护 开启|关闭", "同作用域内每个用户可验证同一签名各一次"},
		{"签名设置 外部兼容 ", "签名设置 外部兼容 独立|兼容", "兼容=标准原始 .sig + SPKI PEM .pub"},
		{"签名设置 文件名签名 ", "签名设置 文件名签名 纳入|不纳入", "不纳入后改名仍可通过，内容/媒体类型仍校验"},
		{"签名设置 图片签名 ", "签名设置 图片签名 强签名|弱派生匹配|混合", "仅图片且独立流式hash签名生效；弱/混合支持裁切压缩后的弱视觉匹配"},
		{"签名设置 有效期 ", "签名设置 有效期 24h|无限", "自定义 30m/2h/7d/1w 等，或 无限（永久有效）"},
	}
	for i, it := range items {
		fmt.Fprintf(&b, "> %d. %s · %s\n", i+1, cmdInputTag(it.text, it.show), it.desc)
	}
	b.WriteString("\n### 个人信任列表\n\n")
	trust := []struct {
		text, show, desc string
	}{
		{"签名设置 信任指纹 ", "签名设置 信任指纹 <指纹> [密钥编号]", "信任外部公钥指纹"},
		{"签名设置 信任密钥 ", "签名设置 信任密钥 <本地密钥编号>", "信任本地密钥"},
		{"签名设置 取消信任 ", "签名设置 取消信任 <指纹|密钥编号>", "取消已信任的公钥"},
		{"签名设置 信任列表", "签名设置 信任列表", "查看个人信任列表"},
	}
	for i, it := range trust {
		fmt.Fprintf(&b, "> %d. %s · %s\n", i+1, cmdInputTag(it.text, it.show), it.desc)
	}
	adminNote := "群聊修改安全选项需管理员/超管；私聊本人即可。"
	if list, err := getStore().ListTrusted(uid); err == nil {
		fmt.Fprintf(&b, "\n你的个人信任公钥：%d 个。%s\n", len(list), adminNote)
	} else {
		fmt.Fprintf(&b, "\n%s\n", adminNote)
	}
	return b.String()
}

func settingsUpdatedMarkdown(scope int64, cfg core.ScopeSettings) string {
	return "## 签名设置已更新\n\n" + settingsCurrentList(scope, cfg)
}

func sendSettingsOverview(ctx *zero.Ctx, scope int64, cfg core.ScopeSettings, outerEventID string) {
	md := settingsOverviewMarkdown(scope, cfg, ctx.Event.UserID)
	if outerEventID != "" {
		sendMarkdownEvent(ctx, outerEventID, md)
		return
	}
	sendMarkdownNav(ctx, md)
}

func handleInteraction(ctx *zero.Ctx) {
	if ctx == nil || ctx.Event == nil || ctx.Event.NoticeType != "interaction" {
		return
	}
	hit, ok := nb.InteractionOf(ctx)
	if !ok {
		if bot, bok := nb.BotOf(ctx.Event.SelfID); bok {
			hit, ok = bot.LastInteraction(ctx.Event.GroupID)
		}
	}
	if !ok || !strings.HasPrefix(hit.Data, "esign:") {
		return
	}
	rest := strings.TrimPrefix(hit.Data, "esign:")
	parts := strings.Split(rest, ":")
	if len(parts) == 0 || parts[0] == "" {
		return
	}
	action := parts[0]
	extra := ""
	if len(parts) >= 2 {
		ownerUID, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || ownerUID == 0 {
			sendMarkdownEvent(ctx, hit.EventID, "# 按钮参数无效\n\n请重新发送对应指令。")
			return
		}
		// 服务端二次校验：按钮仅指令触发者本人可点击（平台侧同时有 permission.type=0 限制）。
		if ctx.Event.UserID != ownerUID {
			sendMarkdownEvent(ctx, hit.EventID, "# 无权操作\n\n这些按钮仅指令触发者本人可以点击。")
			return
		}
		if len(parts) >= 3 {
			extra = strings.Join(parts[2:], ":")
		}
	}
	switch action {
	case "settings":
		scope := scopeIDForCtx(ctx)
		cfg, err := getStore().GetSettings(scope)
		if err != nil {
			sendMarkdownEvent(ctx, hit.EventID, "读取签名设置失败："+err.Error())
			return
		}
		sendSettingsOverview(ctx, scope, cfg, hit.EventID)
	case "algorithms":
		sendAlgorithms(ctx, hit.EventID)
	case "help":
		sendMarkdownEvent(ctx, hit.EventID, helpMarkdown())
	case "signer":
		if extra == "" {
			sendMarkdownEvent(ctx, hit.EventID, "# 签名信息不可用\n\n缺少签名编号。")
			return
		}
		rec, found, err := getStore().GetSignature(core.NormalizeSigID(extra))
		if err != nil {
			sendMarkdownEvent(ctx, hit.EventID, "读取签名信息失败："+err.Error())
			return
		}
		if !found {
			sendMarkdownEvent(ctx, hit.EventID, "# 签名信息不可用\n\n找不到对应签名记录，可能已过期或已被清理。")
			return
		}
		sendMarkdownEvent(ctx, hit.EventID, signerInfoMarkdown(rec))
	default:
		sendMarkdownEvent(ctx, hit.EventID, "未知按钮操作，请重新发送「签名帮助」。")
	}
}

// signerInfoMarkdown 展示签名者信息与签名所在群聊信息。
func signerInfoMarkdown(rec *core.SignatureRecord) string {
	env := &rec.Envelope
	signerUID := env.SignerUID
	signerName := env.SignerName
	if signerUID == 0 {
		signerUID = rec.OwnerUID
	}
	if signerName == "" {
		signerName = "（未记录签名者昵称）"
	}
	algName := env.Algorithm
	alg, _ := core.Lookup(env.Algorithm)
	if alg != nil {
		algName = alg.Display
	}
	var b strings.Builder
	b.WriteString("# 签名者信息\n\n")
	fmt.Fprintf(&b, "> - 签名者：%s\n", signerName)
	if signerUID != 0 {
		fmt.Fprintf(&b, "> - 签名者 UID：%d\n", signerUID)
	}
	fmt.Fprintf(&b, "> - 签名编号：%s\n", rec.SigID)
	fmt.Fprintf(&b, "> - 算法：%s（%s）\n", algName, env.Algorithm)
	fmt.Fprintf(&b, "> - 密钥编号：%s\n", orNone(env.KeyID))
	fmt.Fprintf(&b, "> - 公钥指纹：%s\n", orNone(env.KeyFingerprint))
	fmt.Fprintf(&b, "> - 签名文件：%s（%s）\n", orNone(env.FileName), orNone(env.ContentType))
	fmt.Fprintf(&b, "> - 签发时间：%s\n", fmtUnix(env.IssuedAt))
	fmt.Fprintf(&b, "> - 过期时间：%s\n", fmtExpiry(env.ExpiresAt))
	// 只有签名发生在群聊时才显示群聊信息；私聊签名只显示签名者信息。
	if env.SignGroupID != 0 {
		gname := env.SignGroupName
		if gname == "" {
			gname = "（未记录群名称）"
		}
		fmt.Fprintf(&b, "> - 签名所在群聊：%s（群 ID：%d）\n", gname, env.SignGroupID)
	}
	return b.String()
}

// ---------- 设置、信任与重放 ----------

func canChangeScopeSettings(ctx *zero.Ctx) bool {
	if ctx.Event.GroupID == 0 {
		return true
	}
	return zero.SuperUserPermission(ctx) || zero.AdminPermission(ctx)
}

func settingsSummary(scope int64, cfg core.ScopeSettings) string {
	ext := "独立（仅本插件验签，v2 JSON 信封 + JSON 公钥）"
	if cfg.ExternalCompat == core.ExternalCompatible {
		ext = "兼容（外部验证器可用：原始二进制 .sig + SPKI PEM .pub）"
	}
	return fmt.Sprintf("当前签名设置（作用域 %d）：\n- 摘要算法：%s（%s）\n- Prehash 模式：%s（%s）\n- 密钥信任策略：%s\n- 重放保护：%s\n- 签名有效期：%d 秒（%s）\n- 外部兼容：%s\n",
		scope, hashDisplay(cfg.HashAlg), cfg.HashAlg, prehashDisplay(cfg.Prehash), cfg.Prehash, trustDisplay(cfg.KeyTrust), replayDisplay(cfg.Replay), cfg.TTLSeconds, (time.Duration(cfg.TTLSeconds) * time.Second).String(), ext)
}

var ttlTokenRE = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)(ms|s|m|h|d|w|天|周|小时|分钟|秒)`)

// parseCustomTTL 支持自定义有效期：
//   - Go 时长：30m、2h、1h30m、90s；
//   - 扩展天/周：7d、1w、1.5d、2天、1周，可与小时组合（如 7d12h）；
//   - 返回秒数；范围校验由调用方完成。
func parseCustomTTL(s string) (int64, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return 0, errors.New("empty duration")
	}
	// 优先支持带天/周/中文单位的组合。
	if strings.ContainsAny(s, "dw天周小时分钟秒") {
		pos := 0
		var total float64
		for pos < len(s) {
			loc := ttlTokenRE.FindStringSubmatchIndex(s[pos:])
			if loc == nil || loc[0] != 0 {
				return 0, fmt.Errorf("无法识别的有效期 %q", s)
			}
			num, err := strconv.ParseFloat(s[pos+loc[2]:pos+loc[3]], 64)
			if err != nil {
				return 0, err
			}
			unit := s[pos+loc[4] : pos+loc[5]]
			switch unit {
			case "ms":
				total += num / 1000
			case "s", "秒":
				total += num
			case "m", "分钟":
				total += num * 60
			case "h", "小时":
				total += num * 3600
			case "d", "天":
				total += num * 86400
			case "w", "周":
				total += num * 7 * 86400
			}
			pos += loc[1]
		}
		if total < 0 || total > float64(core.MaxTTLSeconds)+1 {
			return 0, errors.New("duration out of range")
		}
		return int64(total), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	return int64(d / time.Second), nil
}

func handleSettings(ctx *zero.Ctx, rest string) {
	st := getStore()
	scope := scopeIDForCtx(ctx)
	uid := ctx.Event.UserID
	fields := strings.Fields(rest)
	if len(fields) == 0 || fields[0] == "查看" {
		cfg, err := st.GetSettings(scope)
		if err != nil {
			replyError(ctx, "读取设置失败：%v", err)
			return
		}
		sendSettingsOverview(ctx, scope, cfg, "")
		return
	}
	sub := strings.ToLower(fields[0])
	switch fields[0] {
	case "信任指纹":
		if len(fields) < 2 {
			reply(ctx, "用法：签名设置 信任指纹 <16位公钥指纹> [密钥编号]")
			return
		}
		fp := core.NormalizeFingerprint(fields[1])
		keyID, alg := "", ""
		if len(fields) >= 3 {
			keyID = core.NormalizeKeyID(fields[2])
		}
		if err := st.TrustKey(uid, fp, keyID, alg); err != nil {
			replyError(ctx, "信任失败：%v", err)
			return
		}
		reply(ctx, fmt.Sprintf("已信任公钥指纹：%s\n密钥编号：%s\n仅加入你个人的信任列表；验签时会优先结合指纹确认身份。", fp, orNone(keyID)))
		return
	case "信任密钥":
		if len(fields) < 2 {
			reply(ctx, "用法：签名设置 信任密钥 <密钥编号>")
			return
		}
		kid := core.NormalizeKeyID(fields[1])
		rec, ok, err := st.GetKey(kid)
		if err != nil {
			replyError(ctx, "读取密钥失败：%v", err)
			return
		}
		if !ok {
			replyError(ctx, "找不到本地密钥 %s。如果是外部签名，请先导入 .sig 后把回复中的公钥指纹发给「签名设置 信任指纹」。", kid)
			return
		}
		pub, _ := base64.StdEncoding.DecodeString(rec.PublicKey)
		fp := core.Fingerprint(pub)
		if err := st.TrustKey(uid, fp, rec.KeyID, rec.Algorithm); err != nil {
			replyError(ctx, "信任失败：%v", err)
			return
		}
		reply(ctx, fmt.Sprintf("已信任本地密钥 %s\n算法：%s\n公钥指纹：%s", rec.KeyID, rec.Algorithm, fp))
		return
	case "取消信任":
		if len(fields) < 2 {
			reply(ctx, "用法：签名设置 取消信任 <公钥指纹|密钥编号>")
			return
		}
		if err := st.UntrustKey(uid, fields[1]); err != nil {
			replyError(ctx, "取消信任失败：%v", err)
			return
		}
		reply(ctx, fmt.Sprintf("已从你的个人信任列表移除：%s", strings.ToUpper(fields[1])))
		return
	case "信任列表":
		list, err := st.ListTrusted(uid)
		if err != nil {
			replyError(ctx, "读取信任列表失败：%v", err)
			return
		}
		if len(list) == 0 {
			reply(ctx, "你的个人信任列表为空。自己生成的密钥会自动信任；外部密钥请发送「签名设置 信任指纹 <指纹> [密钥编号]」。")
			return
		}
		var b strings.Builder
		fmt.Fprintf(&b, "你的个人信任公钥（%d 个）：\n", len(list))
		for i, t := range list {
			fmt.Fprintf(&b, "%d. 指纹：%s\n   密钥编号：%s\n   算法：%s\n   添加时间：%s\n", i+1, t.Fingerprint, orNone(t.KeyID), orNone(t.Algorithm), fmtUnix(t.AddedAt))
		}
		reply(ctx, strings.TrimRight(b.String(), "\n"))
		return
	}

	// 作用域安全设置：群聊需管理员/超管，私聊本人可改。
	if !canChangeScopeSettings(ctx) {
		replyError(ctx, "只有群管理员或超级用户可以修改签名设置（个人信任列表操作不受此限制）。")
		return
	}
	cfg, err := st.GetSettings(scope)
	if err != nil {
		replyError(ctx, "读取设置失败：%v", err)
		return
	}
	needArg := func(n int) bool {
		if len(fields) < n {
			reply(ctx, "参数不足。发送「签名设置」查看全部选项和示例。")
			return false
		}
		return true
	}
	switch sub {
	case "哈希算法", "hash":
		if !needArg(2) {
			return
		}
		h, herr := core.NormalizeHashAlg(fields[1])
		if herr != nil {
			replyError(ctx, "%v", herr)
			return
		}
		cfg.HashAlg = h
	case "prehash":
		if !needArg(2) {
			return
		}
		p, perr := core.NormalizePrehash(fields[1])
		if perr != nil {
			replyError(ctx, "%v", perr)
			return
		}
		cfg.Prehash = p
	case "密钥信任", "信任策略", "keytrust":
		if !needArg(2) {
			return
		}
		t, terr := core.NormalizeKeyTrust(fields[1])
		if terr != nil {
			replyError(ctx, "%v", terr)
			return
		}
		cfg.KeyTrust = t
	case "重放保护", "replay":
		if !needArg(2) {
			return
		}
		r, rerr := core.NormalizeReplay(fields[1])
		if rerr != nil {
			replyError(ctx, "%v", rerr)
			return
		}
		cfg.Replay = r
	case "有效期", "ttl":
		if !needArg(2) {
			return
		}
		arg := strings.ToLower(strings.TrimSpace(fields[1]))
		switch arg {
		case "无限", "无限期", "永久", "永久有效", "never", "infinite", "off":
			cfg.TTLSeconds = core.TTLInfinite
		default:
			ttl, derr := parseCustomTTL(arg)
			if derr != nil || ttl < 60 || ttl > core.MaxTTLSeconds {
				replyError(ctx, "有效期格式或范围非法（示例：30m / 2h / 7d / 1w / 无限；范围 1 分钟 ~ %d 年，或 无限）", core.MaxTTLSeconds/(365*86400))
				return
			}
			cfg.TTLSeconds = ttl
		}
	case "外部兼容", "兼容外部", "external", "compat":
		if !needArg(2) {
			return
		}
		mode, merr := core.NormalizeExternalCompat(fields[1])
		if merr != nil {
			replyError(ctx, "%v", merr)
			return
		}
		cfg.ExternalCompat = mode
	case "图片签名", "图片模式", "image", "image_mode":
		if !needArg(2) {
			return
		}
		im, ierr := core.NormalizeImageMode(fields[1])
		if ierr != nil {
			replyError(ctx, "%v", ierr)
			return
		}
		cfg.ImageMode = im
	case "文件名签名", "文件名", "filename", "filename_signed":
		if !needArg(2) {
			return
		}
		fm, ferr := core.NormalizeFileNameSigned(fields[1])
		if ferr != nil {
			replyError(ctx, "%v", ferr)
			return
		}
		cfg.FileNameSigned = fm
	default:
		reply(ctx, "无法识别的设置项。发送「签名设置」查看全部选项和示例。")
		return
	}
	if err := st.SaveSettings(scope, cfg); err != nil {
		replyError(ctx, "保存设置失败：%v", err)
		return
	}
	sendMarkdownNav(ctx, settingsUpdatedMarkdown(scope, cfg))
}

// ---------- 密钥管理 ----------

// publicKeyExportData 根据当前作用域的外部兼容设置，导出公钥文件内容。
// 独立模式：插件 JSON（含算法/编号/指纹）；兼容模式：标准 SPKI PEM PUBLIC KEY。
func publicKeyExportData(ctx *zero.Ctx, rec *core.KeyRecord) (data []byte, desc string, err error) {
	cfg, cfgErr := getStore().GetSettings(scopeIDForCtx(ctx))
	if cfgErr == nil && cfg.ExternalCompat == core.ExternalCompatible {
		pub, derr := base64.StdEncoding.DecodeString(rec.PublicKey)
		if derr != nil {
			return nil, "", derr
		}
		pemData, perr := core.MarshalPublicKeyPEM(rec.Algorithm, pub)
		if perr != nil {
			return nil, "", perr
		}
		return pemData, "标准 SPKI PEM 公钥（PUBLIC KEY）", nil
	}
	pubFile := core.PublicKeyFileFromRecord(rec)
	jsonData, jerr := json.MarshalIndent(pubFile, "", "  ")
	if jerr != nil {
		return nil, "", jerr
	}
	return append(jsonData, '\n'), "插件独立格式公钥 JSON（含元数据）", nil
}

func handleGenerateKey(ctx *zero.Ctx, rest string) {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		reply(ctx, "用法：签名密钥生成 <算法> [标签]\n例如：签名密钥生成 ed25519 我的日常签名\n发送「签名算法」查看全部可用算法。")
		return
	}
	alg, ok := core.Lookup(fields[0])
	if !ok {
		replyError(ctx, "不支持的算法 %q。发送「签名算法」查看支持列表。", fields[0])
		return
	}
	label := ""
	if len(rest) > len(fields[0]) {
		label = strings.TrimSpace(rest[len(fields[0]):])
	}
	release, busy := tryStartJob(ctx.Event.UserID)
	if release == nil {
		replyError(ctx, "%s", busy)
		return
	}
	defer release()
	rec, err := getStore().CreateKey(ctx.Event.UserID, alg, label)
	if err != nil {
		logrus.Warnf("[esign] 生成密钥失败 uid=%d alg=%s: %v", ctx.Event.UserID, alg.ID, err)
		replyError(ctx, "生成签名密钥失败：%v", err)
		return
	}
	pubFile := core.PublicKeyFileFromRecord(rec)
	data, pubDesc, err := publicKeyExportData(ctx, rec)
	if err != nil {
		replyError(ctx, "编码公钥文件失败：%v", err)
		return
	}
	reply(ctx, fmt.Sprintf("签名密钥已生成\n密钥编号：%s\n算法：%s（%s）\n标签：%s\n公钥指纹：%s\n\n私钥仅保存在机器人私有目录，不会发送到聊天中；公钥已自动加入你的个人信任列表。\n公钥文件格式：%s，见下方附件（%s.pub）。",
		rec.KeyID, alg.Display, alg.ID, orNone(rec.Label), pubFile.Fingerprint, pubDesc, rec.KeyID))
	sendFile(ctx, rec.KeyID+".pub", data)
}

func handleListKeys(ctx *zero.Ctx) {
	keys, err := getStore().ListKeys(ctx.Event.UserID)
	if err != nil {
		replyError(ctx, "读取签名密钥失败：%v", err)
		return
	}
	if len(keys) == 0 {
		reply(ctx, "你还没有签名密钥。发送「签名密钥生成 <算法> [标签]」创建，例如：签名密钥生成 ed25519 日常签名。")
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "你的签名密钥（%d 把）：\n", len(keys))
	for i, k := range keys {
		alg, _ := core.Lookup(k.Algorithm)
		algName := k.Algorithm
		if alg != nil {
			algName = alg.Display
		}
		pub, _ := base64.StdEncoding.DecodeString(k.PublicKey)
		fmt.Fprintf(&b, "%d. %s\n   算法：%s（%s）\n   标签：%s\n   公钥指纹：%s\n   创建时间：%s\n",
			i+1, k.KeyID, algName, k.Algorithm, orNone(k.Label), core.Fingerprint(pub), fmtUnix(k.CreatedAt))
	}
	b.WriteString("\n签名：附带/引用文件或图片发送「文件签名 <密钥编号>」；查看公钥：签名公钥 <密钥编号>。")
	reply(ctx, b.String())
}

func handlePublicKey(ctx *zero.Ctx, rest string) {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		reply(ctx, "用法：签名公钥 <密钥编号>")
		return
	}
	id := core.NormalizeKeyID(fields[0])
	rec, ok, err := getStore().GetKey(id)
	if err != nil {
		replyError(ctx, "读取密钥失败：%v", err)
		return
	}
	if !ok {
		replyError(ctx, "找不到密钥 %s。", id)
		return
	}
	pubFile := core.PublicKeyFileFromRecord(rec)
	data, pubDesc, err := publicKeyExportData(ctx, rec)
	if err != nil {
		replyError(ctx, "编码公钥文件失败：%v", err)
		return
	}
	alg, _ := core.Lookup(rec.Algorithm)
	name := rec.Algorithm
	if alg != nil {
		name = alg.Display
	}
	reply(ctx, fmt.Sprintf("公钥导出\n密钥编号：%s\n算法：%s（%s）\n标签：%s\n公钥指纹：%s\n公钥格式：%s\n\n公钥文件见下方附件；公钥可公开分享，私钥不会随公钥导出。\n兼容模式公钥为 SPKI PEM（PUBLIC KEY），可被外部验签工具读取。\n别人信任该公钥：签名设置 信任指纹 %s %s",
		rec.KeyID, name, rec.Algorithm, orNone(rec.Label), pubFile.Fingerprint, pubDesc, pubFile.Fingerprint, rec.KeyID))
	sendFile(ctx, rec.KeyID+".pub", data)
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "（无）"
	}
	return s
}

func handleDeleteKey(ctx *zero.Ctx, rest string) {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		reply(ctx, "用法：签名密钥删除 <密钥编号>")
		return
	}
	release, busy := tryStartJob(ctx.Event.UserID)
	if release == nil {
		replyError(ctx, "%s", busy)
		return
	}
	defer release()
	id := core.NormalizeKeyID(fields[0])
	if err := getStore().DeleteKey(ctx.Event.UserID, id); err != nil {
		replyError(ctx, "%v", err)
		return
	}
	reply(ctx, fmt.Sprintf("已删除签名密钥 %s。\n注意：之前已经生成的 .sig 签名文件内含公钥，仍然可以继续验签；但该密钥不能再用于新签名。", id))
}

// ---------- 附件选择 ----------

type signOptions struct {
	keyID   string
	index   int
	hasIdx  bool
	mode    string
	hasMode bool
}

func parseSignArgs(rest, defaultMode string) (signOptions, error) {
	opts := signOptions{mode: defaultMode}
	for _, tok := range strings.Fields(rest) {
		low := strings.ToLower(tok)
		switch {
		case low == "hash" || low == "digest" || tok == "流式" || tok == "流式哈希" || tok == "哈希":
			if opts.hasMode && opts.mode != core.ModeHash {
				return opts, errors.New("签名模式参数重复或冲突")
			}
			opts.mode, opts.hasMode = core.ModeHash, true
		case low == "file" || low == "whole" || tok == "整文件" || tok == "整文件签名":
			if opts.hasMode && opts.mode != core.ModeFile {
				return opts, errors.New("签名模式参数重复或冲突")
			}
			opts.mode, opts.hasMode = core.ModeFile, true
		case strings.HasPrefix(tok, "K") || strings.HasPrefix(tok, "k"):
			if opts.keyID != "" {
				return opts, errors.New("只能指定一个密钥编号")
			}
			opts.keyID = core.NormalizeKeyID(tok)
		default:
			n, err := strconv.Atoi(tok)
			if err != nil || n < 1 {
				return opts, fmt.Errorf("无法识别的参数 %q", tok)
			}
			if opts.hasIdx {
				return opts, errors.New("只能指定一个附件序号")
			}
			opts.index, opts.hasIdx = n, true
		}
	}
	return opts, nil
}

func parseOptionalIndex(rest, usage string) (index int, has bool, err error) {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return 0, false, nil
	}
	if len(fields) > 1 {
		return 0, false, fmt.Errorf("用法：%s", usage)
	}
	n, err := strconv.Atoi(fields[0])
	if err != nil || n < 1 {
		return 0, false, fmt.Errorf("用法：%s", usage)
	}
	return n, true, nil
}

func collectAttachments(ctx *zero.Ctx) ([]nb.Attachment, error) {
	atts := nb.MessageAttachments(ctx)
	if len(atts) == 0 {
		atts = nb.QuotedAttachments(ctx)
	}
	valid := make([]nb.Attachment, 0, len(atts))
	for _, a := range atts {
		if a.URL != "" {
			valid = append(valid, a)
		}
	}
	if len(valid) == 0 {
		return nil, errors.New("没有找到文件/图片附件。请在同一条消息上传文件或图片，或引用包含文件/图片的消息发送指令")
	}
	return valid, nil
}

func attachmentKind(a nb.Attachment) string {
	ct := strings.ToLower(strings.TrimSpace(a.ContentType))
	switch {
	case strings.HasPrefix(ct, "image/"):
		return "图片"
	case strings.HasPrefix(ct, "voice"), strings.HasPrefix(ct, "audio"):
		return "语音"
	case strings.HasPrefix(ct, "video/"):
		return "视频"
	case ct == "file" || ct == "application/octet-stream" || ct == "":
		return "文件"
	default:
		return "附件"
	}
}

func attachmentListText(atts []nb.Attachment) string {
	var b strings.Builder
	for i, a := range atts {
		size := "大小未知"
		if a.Size > 0 {
			size = fmt.Sprintf("%d 字节", a.Size)
		}
		fmt.Fprintf(&b, "%d. [%s] %s（%s）\n", i+1, attachmentKind(a), cleanFileName(a.Filename), size)
	}
	return strings.TrimRight(b.String(), "\n")
}

func chooseAttachment(ctx *zero.Ctx, index int, hasIndex bool, hint string) (nb.Attachment, string, error) {
	atts, err := collectAttachments(ctx)
	if err != nil {
		return nb.Attachment{}, "", err
	}
	if hasIndex {
		if index >= 1 && index <= len(atts) {
			return atts[index-1], "", nil
		}
		return nb.Attachment{}, fmt.Sprintf("附件序号 %d 超出范围（当前共 %d 个附件）：\n%s\n请重新选择并发送：\n%s",
			index, len(atts), attachmentListText(atts), hint), nil
	}
	if len(atts) == 1 {
		return atts[0], "", nil
	}
	return nb.Attachment{}, fmt.Sprintf("检测到 %d 个附件：\n%s\n\n请指定附件序号后重新发送：\n%s",
		len(atts), attachmentListText(atts), hint), nil
}

func checkContentAttachment(a nb.Attachment) error {
	ct := strings.ToLower(strings.TrimSpace(a.ContentType))
	if strings.HasPrefix(ct, "voice") || strings.HasPrefix(ct, "audio") || strings.HasPrefix(ct, "video") {
		return errors.New("只支持文件或图片附件（语音/视频暂不进行签名处理）")
	}
	return nil
}

func normalizeAttachmentMediaType(a nb.Attachment) string {
	mt := core.NormalizeMediaType(a.ContentType)
	if mt == "" {
		return "application/octet-stream"
	}
	return mt
}

func limitForMode(mode string) int64 {
	if (mode == core.ModeFile || mode == core.ModeExternal) && wholeFileMaxBytes > 0 && wholeFileMaxBytes < maxFileBytes {
		return wholeFileMaxBytes
	}
	return maxFileBytes
}

// ---------- 签名 ----------

type signJob struct {
	mode            string
	hashAlg         string
	prehash         string
	ttlSecond       int64
	external        bool
	signerUID       int64
	signerName      string
	groupID         int64
	groupName       string
	excludeFileName bool
	imageMode       string
}

const pendingSignTTL = 10 * time.Minute

type pendingSign struct {
	Key             string
	ScopeID         int64
	UID             int64
	KeyID           string
	Mode            string
	HashAlg         string
	Prehash         string
	TTLSeconds      int64
	External        bool
	SignerUID       int64
	SignerName      string
	GroupID         int64
	GroupName       string
	ExcludeFileName bool
	ImageMode       string
	CreatedAt       time.Time
}

var (
	pendingSignMu sync.Mutex
	pendingSigns  = map[string]*pendingSign{}
)

func cleanupPendingSignsLocked(now time.Time) {
	for k, p := range pendingSigns {
		if now.Sub(p.CreatedAt) > pendingSignTTL {
			delete(pendingSigns, k)
		}
	}
}

func putPendingSign(p *pendingSign) {
	pendingSignMu.Lock()
	defer pendingSignMu.Unlock()
	now := time.Now()
	cleanupPendingSignsLocked(now)
	p.Key = pendingKey(p.ScopeID, p.UID)
	p.CreatedAt = now
	pendingSigns[p.Key] = p
}

func getPendingSign(scope, uid int64) (*pendingSign, bool) {
	pendingSignMu.Lock()
	defer pendingSignMu.Unlock()
	cleanupPendingSignsLocked(time.Now())
	p, ok := pendingSigns[pendingKey(scope, uid)]
	if !ok {
		return nil, false
	}
	cp := *p
	return &cp, true
}

func takePendingSign(scope, uid int64) (*pendingSign, bool) {
	pendingSignMu.Lock()
	defer pendingSignMu.Unlock()
	cleanupPendingSignsLocked(time.Now())
	k := pendingKey(scope, uid)
	p, ok := pendingSigns[k]
	if !ok {
		return nil, false
	}
	delete(pendingSigns, k)
	cp := *p
	return &cp, true
}

// clearPendingFlows 用户在发起新的签名/验签指令时，清掉该用户旧的等待流程，避免旧状态误接收后续文件。
func clearPendingFlows(scope, uid int64) {
	_, _ = takePendingSign(scope, uid)
	pendingMu.Lock()
	k := pendingKey(scope, uid)
	if p := pendingVerifies[k]; p != nil {
		discardPendingLocked(p)
		delete(pendingVerifies, k)
	}
	pendingMu.Unlock()
}

// captureSignerInfo 记录签名者与签名发生时的聊天来源。
func captureSignerInfo(ctx *zero.Ctx) (uid int64, name string, gid int64, gname string) {
	if ctx == nil || ctx.Event == nil {
		return 0, "", 0, ""
	}
	uid = ctx.Event.UserID
	name = strings.TrimSpace(string(ctx.CardOrNickName(uid)))
	if name == "" && ctx.Event.Sender != nil {
		name = strings.TrimSpace(ctx.Event.Sender.NickName)
	}
	gid = ctx.Event.GroupID
	if gid != 0 {
		gname = strings.TrimSpace(ctx.Event.RawEvent.Get("group_name").String())
	}
	if len([]rune(name)) > 80 {
		name = string([]rune(name)[:80])
	}
	if len([]rune(gname)) > 80 {
		gname = string([]rune(gname)[:80])
	}
	return
}

type signGroupNameEntry struct {
	name    string
	expires time.Time
}

var (
	signGroupNameMu    sync.Mutex
	signGroupNameCache = map[int64]signGroupNameEntry{}
)

// resolveGroupName 通过基座群信息接口读取群名并做短时缓存。
// 群消息事件本身不带 group_name，必须在签名阶段按群 ID 反查；失败时返回空，
// 签名者信息里仍显示群 ID，不影响签名流程。
func resolveGroupName(ctx *zero.Ctx, gid int64) string {
	if gid == 0 || ctx == nil || ctx.Event == nil {
		return ""
	}
	now := time.Now()
	signGroupNameMu.Lock()
	if ent, ok := signGroupNameCache[gid]; ok && now.Before(ent.expires) {
		signGroupNameMu.Unlock()
		return ent.name
	}
	signGroupNameMu.Unlock()
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok || bot == nil {
		return ""
	}
	oid, ok := bot.IDs().OID(gid)
	if !ok || strings.TrimSpace(oid) == "" {
		return ""
	}
	cctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	name := ""
	info, err := bot.GroupInfo(cctx, oid)
	if err == nil && info != nil {
		name = strings.TrimSpace(info.GroupName)
	}
	if len([]rune(name)) > 80 {
		name = string([]rune(name)[:80])
	}
	ttl := 10 * time.Minute
	if name == "" {
		ttl = time.Minute
	}
	signGroupNameMu.Lock()
	signGroupNameCache[gid] = signGroupNameEntry{name: name, expires: now.Add(ttl)}
	signGroupNameMu.Unlock()
	return name
}

// isEsignPendingSignUpload 仅当当前用户自己发起过待签流程时才接收其上传的文件。
func isEsignPendingSignUpload(ctx *zero.Ctx) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	if _, ok := parseCommand(ctx); ok {
		return false
	}
	plain := strings.TrimSpace(textutil.Plain(ctx))
	if strings.HasPrefix(plain, "/") {
		return false
	}
	if _, ok := getPendingSign(scopeIDForCtx(ctx), ctx.Event.UserID); !ok {
		return false
	}
	for _, a := range collectNonSigAttachments(ctx) {
		if a.URL != "" {
			return true
		}
	}
	return false
}

func handlePendingSignUpload(ctx *zero.Ctx) {
	scope := scopeIDForCtx(ctx)
	uid := ctx.Event.UserID
	pending, ok := getPendingSign(scope, uid)
	if !ok {
		return
	}
	sources := collectNonSigAttachments(ctx)
	if len(sources) == 0 {
		return
	}
	if len(sources) > maxBatchVerifyFiles {
		replyError(ctx, "一次最多确认 %d 个待签文件（本次 %d 个），请分批发送。", maxBatchVerifyFiles, len(sources))
		return
	}
	rec, exists, err := getStore().GetKey(pending.KeyID)
	if err != nil {
		replyError(ctx, "读取密钥失败：%v", err)
		return
	}
	if !exists || rec.OwnerUID != uid {
		replyError(ctx, "找不到属于你的签名密钥 %s，无法继续签名。请重新发送签名指令。", pending.KeyID)
		return
	}
	limit := limitForMode(pending.Mode)
	for _, a := range sources {
		if err := checkContentAttachment(a); err != nil {
			replyError(ctx, "%s：%v", cleanFileName(a.Filename), err)
			return
		}
		if int64(a.Size) > limit {
			replyError(ctx, "%s 文件过大：%d 字节（当前模式上限 %d MiB）。", cleanFileName(a.Filename), a.Size, limit>>20)
			return
		}
	}
	release, busy := tryStartJob(uid)
	if release == nil {
		replyError(ctx, "%s", busy)
		return
	}
	pending, ok = takePendingSign(scope, uid)
	if !ok || pending.KeyID != rec.KeyID {
		release()
		replyError(ctx, "待签任务已失效，请重新发送文件签名指令。")
		return
	}
	job := signJob{
		mode: pending.Mode, hashAlg: pending.HashAlg, prehash: pending.Prehash, ttlSecond: pending.TTLSeconds,
		external: pending.External, signerUID: pending.SignerUID, signerName: pending.SignerName,
		groupID: pending.GroupID, groupName: pending.GroupName, excludeFileName: pending.ExcludeFileName,
		imageMode: pending.ImageMode,
	}
	alg, _ := core.Lookup(rec.Algorithm)
	algName := rec.Algorithm
	if alg != nil {
		algName = alg.Display
	}
	reply(ctx, fmt.Sprintf("已确认待签文件 %d 个\n密钥编号：%s\n算法：%s（%s）\n签名模式：%s\n\n正在后台签名处理，完成后逐个返回签名结果与 .sig 附件。",
		len(sources), rec.KeyID, algName, rec.Algorithm, modeDisplay(pending.Mode)))
	recCopy := *rec
	sourcesCopy := append([]nb.Attachment(nil), sources...)
	go func() {
		defer release()
		for _, a := range sourcesCopy {
			fileName := cleanFileName(a.Filename)
			mediaType := normalizeAttachmentMediaType(a)
			runSignJob(ctx, uid, &recCopy, job, a, fileName, mediaType)
		}
	}()
}

func handleSign(ctx *zero.Ctx, rest, defaultMode string) {
	uid := ctx.Event.UserID
	opts, err := parseSignArgs(rest, defaultMode)
	if err != nil {
		replyError(ctx, "%v\n用法：文件签名 [密钥编号] [附件序号] [整文件] / 整文件签名 [密钥编号] [附件序号]", err)
		return
	}
	clearPendingFlows(scopeIDForCtx(ctx), uid)
	release, busy := tryStartJob(uid)
	if release == nil {
		replyError(ctx, "%s", busy)
		return
	}
	started := false
	defer func() {
		if !started {
			release()
		}
	}()

	keyID := opts.keyID
	if keyID == "" {
		keys, kerr := getStore().ListKeys(uid)
		if kerr != nil {
			replyError(ctx, "读取密钥失败：%v", kerr)
			return
		}
		if len(keys) == 0 {
			reply(ctx, "你还没有签名密钥。请先发送：签名密钥生成 <算法> [标签]，例如：签名密钥生成 ed25519 日常签名")
			return
		}
		if len(keys) > 1 {
			reply(ctx, "你有多个签名密钥，请指定密钥编号：文件签名 <密钥编号> [附件序号]\n发送「签名密钥列表」查看你的密钥。")
			return
		}
		keyID = keys[0].KeyID
	}
	rec, ok, err := getStore().GetKey(keyID)
	if err != nil {
		replyError(ctx, "读取密钥失败：%v", err)
		return
	}
	if !ok || rec.OwnerUID != uid {
		replyError(ctx, "找不到属于你的签名密钥 %s。发送「签名密钥列表」查看自己的密钥。", keyID)
		return
	}
	cfg, err := getStore().GetSettings(scopeIDForCtx(ctx))
	if err != nil {
		replyError(ctx, "读取签名设置失败：%v", err)
		return
	}
	external := cfg.ExternalCompat == core.ExternalCompatible
	mode := opts.mode
	if external {
		mode = core.ModeExternal
	}
	signerUID, signerName, groupID, groupName := captureSignerInfo(ctx)
	// 先发送签名指令（未附带/引用文件）：进入等待待签文件状态，下一步该用户上传的文件会被签名。
	if !opts.hasIdx && len(collectNonSigAttachments(ctx)) == 0 {
		putPendingSign(&pendingSign{
			ScopeID: scopeIDForCtx(ctx), UID: uid, KeyID: rec.KeyID, Mode: mode,
			HashAlg: cfg.HashAlg, Prehash: cfg.Prehash, TTLSeconds: cfg.TTLSeconds, External: external,
			SignerUID: signerUID, SignerName: signerName, GroupID: groupID, GroupName: groupName,
			ExcludeFileName: cfg.FileNameSigned == core.FileNameSignedExclude,
			ImageMode:       cfg.ImageMode,
		})
		alg, _ := core.Lookup(rec.Algorithm)
		algName := rec.Algorithm
		if alg != nil {
			algName = alg.Display
		}
		preLabel := prehashDisplay(cfg.Prehash)
		if external {
			preLabel = "不适用（外部兼容使用算法标准 pure / 标准哈希签名）"
		}
		reply(ctx, fmt.Sprintf("# 已进入文件签名流程\n\n> - 密钥编号：%s\n> - 算法：%s（%s）\n> - 签名模式：%s\n> - 摘要算法：%s\n> - Prehash：%s\n\n请上传需要签名的原文件/图片（可一次上传多个，最多 %d 个）。\n\n机器人确认待签文件后开始签名，完成后返回 .sig 文件（有效期 %d 分钟）。",
			rec.KeyID, algName, rec.Algorithm, modeDisplay(mode), hashDisplay(cfg.HashAlg), preLabel, maxBatchVerifyFiles, int(pendingSignTTL/time.Minute)))
		return
	}
	hint := "文件签名 " + rec.KeyID + " <序号>"
	if opts.mode == core.ModeFile {
		hint += " 整文件"
	}
	att, prompt, err := chooseAttachment(ctx, opts.index, opts.hasIdx, hint)
	if err != nil {
		replyError(ctx, "%v", err)
		return
	}
	if prompt != "" {
		reply(ctx, prompt)
		return
	}
	if err := checkContentAttachment(att); err != nil {
		replyError(ctx, "%v", err)
		return
	}
	limit := limitForMode(mode)
	if int64(att.Size) > limit {
		replyError(ctx, "%s文件过大：%d 字节（当前模式上限 %d MiB）。", modeDisplay(mode), att.Size, limit>>20)
		return
	}
	fileName := cleanFileName(att.Filename)
	mediaType := normalizeAttachmentMediaType(att)
	job := signJob{mode: mode, hashAlg: cfg.HashAlg, prehash: cfg.Prehash, ttlSecond: cfg.TTLSeconds, external: external,
		signerUID: signerUID, signerName: signerName, groupID: groupID, groupName: groupName,
		excludeFileName: cfg.FileNameSigned == core.FileNameSignedExclude, imageMode: cfg.ImageMode}
	alg, _ := core.Lookup(rec.Algorithm)
	algName := rec.Algorithm
	if alg != nil {
		algName = alg.Display
	}
	prehashLabel := prehashDisplay(job.prehash)
	if external {
		prehashLabel = "不适用（外部兼容使用算法标准 pure / 标准哈希签名）"
	}
	reply(ctx, fmt.Sprintf("已受理签名任务\n任务模式：%s\n摘要算法：%s\nPrehash：%s\n算法：%s（%s）\n密钥编号：%s\n文件：%s（%s）\n\n正在下载到临时缓存并在后台签名，完成后返回签名结果和 .sig 附件，并自动删除临时文件。",
		modeDisplay(mode), hashDisplay(job.hashAlg), prehashLabel, algName, rec.Algorithm, rec.KeyID, fileName, mediaType))
	started = true
	recCopy := *rec
	go func() {
		defer release()
		runSignJob(ctx, uid, &recCopy, job, att, fileName, mediaType)
	}()
}

func runSignJob(ctx *zero.Ctx, uid int64, rec *core.KeyRecord, job signJob, att nb.Attachment, fileName, mediaType string) {
	// 群消息事件不带群名：在异步签名阶段通过群信息接口反查（带缓存），
	// 写入签名溯源信息，验签结果里的「查看签名者信息」即可显示真实群名。
	if job.groupID != 0 && job.groupName == "" {
		job.groupName = resolveGroupName(ctx, job.groupID)
	}
	limit := limitForMode(job.mode)
	tmpPath, digest, size, err := downloadToTemp(att, limit, job.hashAlg)
	if err != nil {
		replyError(ctx, "后台签名失败：下载文件/图片失败：%v", err)
		return
	}
	defer os.Remove(tmpPath)

	now := time.Now().Unix()
	expiresAt := int64(0) // 0 = 永久有效（无限期）
	if job.ttlSecond > 0 {
		expiresAt = now + job.ttlSecond
	}
	nonce, err := core.RandomNonce()
	if err != nil {
		replyError(ctx, "后台签名失败：生成 nonce 失败：%v", err)
		return
	}
	params := core.SignParams{
		Key: rec, Mode: job.mode, Prehash: job.prehash, HashAlg: job.hashAlg,
		FileName: fileName, ContentType: mediaType, FileSize: size, Digest: digest,
		IssuedAt: now, ExpiresAt: expiresAt, Nonce: nonce,
		SignerUID: job.signerUID, SignerName: job.signerName, SignGroupID: job.groupID, SignGroupName: job.groupName,
		ExcludeFileName: job.excludeFileName,
	}
	var env *core.Envelope
	// 图片弱派生匹配/混合模式分支：仅在独立模式 + 流式哈希（hash）+ 图片附件时生效；
	// 非图片、整文件模式、外部兼容模式仍走原有强签名。
	weakImage := (job.imageMode == core.ImageModeWeak || job.imageMode == core.ImageModeHybrid) &&
		job.mode == core.ModeHash && !job.external && strings.HasPrefix(strings.ToLower(mediaType), "image/")
	if weakImage {
		const weakImageMaxBytes = 64 << 20
		if size > weakImageMaxBytes {
			replyError(ctx, "图片弱派生匹配签名失败：图片超过 %d MiB，无法解码生成视觉参考；请缩小图片或切换「图片签名 强签名」。", weakImageMaxBytes>>20)
			return
		}
		raw, rerr := os.ReadFile(tmpPath)
		if rerr != nil {
			replyError(ctx, "后台签名失败：读取图片失败：%v", rerr)
			return
		}
		valg, vdig, vdata, verr := core.BuildVisualReference(raw)
		if verr != nil {
			replyError(ctx, "图片弱派生匹配签名失败：%v（可切换「图片签名 强签名」使用强签名）", verr)
			return
		}
		params.ImageMatchMode = job.imageMode
		params.VisualAlg, params.VisualDigest, params.VisualData = valg, vdig, vdata
		env, err = core.SignArtifact(params)
		if err != nil {
			replyError(ctx, "后台签名失败：%v", err)
			return
		}
	} else if job.mode == core.ModeExternal {
		wholeFileSem <- struct{}{}
		func() {
			defer func() { <-wholeFileSem }()
			data, rerr := os.ReadFile(tmpPath)
			if rerr != nil {
				err = rerr
				return
			}
			env, err = core.SignExternal(rec, fileName, mediaType, job.hashAlg, data, now, expiresAt, nonce)
			if err == nil && env != nil {
				env.SignerUID, env.SignerName, env.SignGroupID, env.SignGroupName = params.SignerUID, params.SignerName, params.SignGroupID, params.SignGroupName
				if params.ExcludeFileName {
					f := false
					env.FileNameSigned = &f
				}
			}
		}()
		if err != nil {
			replyError(ctx, "后台签名失败：%v", err)
			return
		}
	} else if job.mode == core.ModeFile {
		wholeFileSem <- struct{}{}
		func() {
			defer func() { <-wholeFileSem }()
			data, rerr := os.ReadFile(tmpPath)
			if rerr != nil {
				err = rerr
				return
			}
			params.Data = data
			env, err = core.SignArtifact(params)
		}()
		if err != nil {
			replyError(ctx, "后台签名失败：%v", err)
			return
		}
	} else {
		env, err = core.SignArtifact(params)
		if err != nil {
			replyError(ctx, "后台签名失败：%v", err)
			return
		}
	}
	sigRec, err := getStore().SaveEnvelope(uid, env)
	if err != nil {
		replyError(ctx, "保存签名失败：%v", err)
		return
	}
	var sigData []byte
	if env.EffectiveMode() == core.ModeExternal {
		// 外部兼容：.sig 直接是标准原始二进制签名，不含插件 JSON 信封。
		sigData, err = base64.StdEncoding.DecodeString(env.Signature)
	} else {
		sigData, err = core.MarshalEnvelope(env)
	}
	if err != nil {
		replyError(ctx, "编码签名文件失败：%v", err)
		return
	}
	alg, _ := core.Lookup(env.Algorithm)
	algName := env.Algorithm
	if alg != nil {
		algName = alg.Display
	}
	if env.EffectiveMode() == core.ModeExternal {
		reply(ctx, fmt.Sprintf("签名成功（外部兼容）\n签名编号：%s\n签名模式：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s（%s）\n大小：%d 字节\n内部摘要（%s）：%s\n签发时间：%s\n过期时间：%s\nNonce：%s\n\n外部兼容输出：\n- 签名文件 %s：标准原始二进制 detached 签名（无插件 JSON 包装）。\n- 公钥文件 %s.pub（用「签名公钥 %s」导出）：标准 SPKI PEM 公钥（PUBLIC KEY）。\n- 验证：用外部工具按算法标准用「原文件 + .sig + .pub」验证。Ed25519/ML-DSA/SLH-DSA 为原始文件字节的 pure 签名；ECDSA/RSA-PSS 使用 %s 对原文件做标准哈希签名。\n- 外部验证器只验证原文件签名；把原文件 + .sig 发给本插件会自动检查元数据/有效期/信任/重放。\n- 临时缓存已删除。",
			sigRec.SigID, envelopeModeDisplay(env), algName, env.Algorithm, env.KeyID, env.KeyFingerprint, fileName, mediaType, env.FileSize, hashDisplay(env.HashAlg), env.Digest, fmtUnix(env.IssuedAt), fmtExpiry(env.ExpiresAt), env.Nonce, sigFileDisplayName(fileName), env.KeyID, env.KeyID, hashDisplay(env.HashAlg)))
	} else {
		signNote := "已签入元数据清单（文件名/媒体类型/大小/摘要/算法/指纹/时间/nonce）；临时缓存已删除。"
		verifyHint := "验签：把原文件和本 .sig 一起发送即可自动验签（无需指令）。"
		if env.VisualAlg != "" {
			if env.ImageMatchMode == core.ImageModeHybrid {
				signNote = "已签入强签名元数据清单与视觉参考（thumb-ncc-v1）；临时缓存已删除。"
				verifyHint = "验签：先按原字节做严格强签名校验；若图片经过裁切/压缩导致强签名不匹配，会回退到弱派生匹配并明确标注“非强证明”。"
			} else {
				signNote = "已签入视觉参考（thumb-ncc-v1）；临时缓存已删除。"
				verifyHint = "验签：该签名为图片弱派生匹配模式，按裁切/压缩后的视觉相似度判断（非原字节强证明）。"
			}
		}
		reply(ctx, fmt.Sprintf("签名成功\n签名编号：%s\n签名模式：%s\n摘要算法：%s\nPrehash：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s（%s）\n大小：%d 字节\n内容摘要：%s\n签发时间：%s\n过期时间：%s\nNonce：%s\n\n%s\n签名文件见下方附件（%s）。\n%s",
			sigRec.SigID, envelopeModeDisplay(env), hashDisplay(env.HashAlg), prehashDisplay(env.Prehash), algName, env.Algorithm, env.KeyID, env.KeyFingerprint, fileName, mediaType, env.FileSize, env.Digest, fmtUnix(env.IssuedAt), fmtExpiry(env.ExpiresAt), env.Nonce, signNote, sigFileDisplayName(fileName), verifyHint))
	}
	sendFile(ctx, sigFileDisplayName(fileName), sigData)
}

// ---------- 导入签名 ----------

func handleImport(ctx *zero.Ctx, rest string) {
	idx, hasIdx, err := parseOptionalIndex(rest, "签名导入 [附件序号]")
	if err != nil {
		replyError(ctx, "%v", err)
		return
	}
	uid := ctx.Event.UserID
	release, busy := tryStartJob(uid)
	if release == nil {
		replyError(ctx, "%s", busy)
		return
	}
	defer release()

	att, prompt, err := chooseAttachment(ctx, idx, hasIdx, "签名导入 <序号>")
	if err != nil {
		replyError(ctx, "%v", err)
		return
	}
	if prompt != "" {
		reply(ctx, prompt)
		return
	}
	if err := checkContentAttachment(att); err != nil {
		replyError(ctx, "%v", err)
		return
	}
	if int64(att.Size) > MaxSignatureFileBytes {
		replyError(ctx, "签名文件过大：%d 字节（上限 %d MiB）。", att.Size, MaxSignatureFileBytes>>20)
		return
	}
	data, err := downloadAttachmentLimit(att, MaxSignatureFileBytes)
	if err != nil {
		replyError(ctx, "下载签名文件失败：%v", err)
		return
	}
	rec, err := getStore().ImportEnvelope(uid, data)
	if err != nil {
		hint := ""
		if !strings.HasPrefix(strings.TrimSpace(string(data)), "{") {
			hint = "\n提示：外部兼容模式生成的 .sig 是标准原始二进制签名，不是插件 JSON 信封，无法用「签名导入」；请让发送方切换为「独立」模式重新签名，或直接用外部验证工具验证。"
		}
		replyError(ctx, "导入签名失败：%v%s", err, hint)
		return
	}
	alg, _ := core.Lookup(rec.Algorithm)
	algName := rec.Algorithm
	if alg != nil {
		algName = alg.Display
	}
	legacyNote := ""
	if rec.Envelope.Format == core.LegacyEnvelopeFormat {
		legacyNote = "\n注意：这是旧版 v1 信封，不含 v2 元数据/时间/nonce，无法做时间与重放保护。"
	}
	reply(ctx, fmt.Sprintf("签名导入成功\n签名编号：%s\n格式：%s\n签名模式：%s\n摘要算法：%s\nPrehash：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s（%s）\n大小：%d 字节\n内容摘要：%s\n签发时间：%s\n过期时间：%s\nNonce：%s%s\n\n下一步：把原文件和此 .sig 一起发送即可自动验签。外部公钥默认未信任，验签前请确认指纹并发送「签名设置 信任指纹 %s %s」。",
		rec.SigID, rec.Envelope.Format, envelopeModeDisplay(&rec.Envelope), hashDisplay(rec.Envelope.EffectiveHashAlg()), prehashDisplay(rec.Envelope.EffectivePrehash()), algName, rec.Algorithm, rec.KeyID, rec.Envelope.KeyFingerprint, orNone(rec.FileName), orNone(rec.Envelope.ContentType), rec.FileSize, rec.Envelope.ContentDigest(), fmtUnix(rec.Envelope.IssuedAt), fmtExpiry(rec.Envelope.ExpiresAt), orNone(rec.Envelope.Nonce), legacyNote, rec.Envelope.KeyFingerprint, rec.KeyID))
}

// ---------- 待验签原文件与 .sig 上传流程（支持先指令后文件 + 批量） ----------

const (
	pendingVerifyTTL    = 10 * time.Minute
	maxBatchVerifyFiles = 20
)

type pendingSource struct {
	TempPath  string
	FileName  string
	MediaType string
	Size      int64
}

type pendingVerify struct {
	Key           string
	ScopeID       int64
	UID           int64
	WaitingSource bool
	Sources       []pendingSource
	CreatedAt     time.Time
}

var (
	pendingMu       sync.Mutex
	pendingVerifies = map[string]*pendingVerify{}
)

func pendingKey(scope, uid int64) string { return fmt.Sprintf("%d:%d", scope, uid) }

func discardPendingLocked(p *pendingVerify) {
	if p == nil {
		return
	}
	for _, s := range p.Sources {
		if s.TempPath != "" {
			_ = os.Remove(s.TempPath)
		}
	}
}

func cleanupPendingLocked(now time.Time) {
	for k, p := range pendingVerifies {
		if now.Sub(p.CreatedAt) > pendingVerifyTTL {
			discardPendingLocked(p)
			delete(pendingVerifies, k)
		}
	}
}

func getPendingVerify(scope, uid int64) (*pendingVerify, bool) {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	cleanupPendingLocked(time.Now())
	p, ok := pendingVerifies[pendingKey(scope, uid)]
	if !ok {
		return nil, false
	}
	cp := *p
	cp.Sources = append([]pendingSource(nil), p.Sources...)
	return &cp, true
}

func putPendingVerify(p *pendingVerify) {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	now := time.Now()
	cleanupPendingLocked(now)
	k := pendingKey(p.ScopeID, p.UID)
	if old := pendingVerifies[k]; old != nil {
		discardPendingLocked(old)
	}
	p.Key = k
	p.CreatedAt = now
	pendingVerifies[k] = p
}

func combinedAttachments(ctx *zero.Ctx) []nb.Attachment {
	all := append([]nb.Attachment{}, nb.MessageAttachments(ctx)...)
	all = append(all, nb.QuotedAttachments(ctx)...)
	seen := map[string]bool{}
	out := make([]nb.Attachment, 0, len(all))
	for _, a := range all {
		if a.URL == "" || seen[a.URL] {
			continue
		}
		seen[a.URL] = true
		out = append(out, a)
	}
	return out
}

func isSigAttachment(a nb.Attachment) bool {
	return strings.HasSuffix(strings.ToLower(cleanFileName(a.Filename)), ".sig")
}

func isLegacySigID(tok string) bool {
	t := strings.ToUpper(strings.TrimSpace(tok))
	if len(t) != 13 || t[0] != 'S' {
		return false
	}
	for _, r := range t[1:] {
		if !((r >= '0' && r <= '9') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

// isEsignSourceUpload：用户先发「文件验签」进入等待源文件状态后，下一条带普通附件的
// 消息（无命令）即作为本批次待验签原文件。
func isEsignSourceUpload(ctx *zero.Ctx) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	if _, ok := parseCommand(ctx); ok {
		return false
	}
	plain := strings.TrimSpace(textutil.Plain(ctx))
	if strings.HasPrefix(plain, "/") {
		return false
	}
	scope := scopeIDForCtx(ctx)
	pending, ok := getPendingVerify(scope, ctx.Event.UserID)
	if !ok || !pending.WaitingSource {
		return false
	}
	for _, a := range combinedAttachments(ctx) {
		if !isSigAttachment(a) {
			return true
		}
	}
	return false
}

func handleSourceUpload(ctx *zero.Ctx) {
	sources := collectNonSigAttachments(ctx)
	if len(sources) == 0 {
		return
	}
	if len(sources) > maxBatchVerifyFiles {
		replyError(ctx, "一次最多确认 %d 个待验签原文件（本次 %d 个），请分批发送。", maxBatchVerifyFiles, len(sources))
		return
	}
	scope := scopeIDForCtx(ctx)
	uid := ctx.Event.UserID
	pending, ok := getPendingVerify(scope, uid)
	if !ok || !pending.WaitingSource {
		return
	}
	release, busy := tryStartJob(uid)
	if release == nil {
		replyError(ctx, "%s", busy)
		return
	}
	reply(ctx, fmt.Sprintf("已收到待验签原文件 %d 个\n\n正在下载并确认原文件，随后会提示上传对应的 .sig 签名文件（支持批量上传）。", len(sources)))
	go func() {
		defer release()
		downloadAndStorePendingSources(ctx, scope, uid, sources)
	}()
}

func collectNonSigAttachments(ctx *zero.Ctx) []nb.Attachment {
	atts := nb.MessageAttachments(ctx)
	if len(atts) == 0 {
		atts = nb.QuotedAttachments(ctx)
	}
	out := make([]nb.Attachment, 0, len(atts))
	for _, a := range atts {
		if a.URL != "" && !isSigAttachment(a) {
			out = append(out, a)
		}
	}
	return out
}

func downloadAndStorePendingSources(ctx *zero.Ctx, scope, uid int64, sources []nb.Attachment) {
	pending := &pendingVerify{ScopeID: scope, UID: uid}
	cleanup := func() {
		for _, s := range pending.Sources {
			_ = os.Remove(s.TempPath)
		}
	}
	for _, a := range sources {
		if err := checkContentAttachment(a); err != nil {
			cleanup()
			replyError(ctx, "%s：%v", cleanFileName(a.Filename), err)
			return
		}
		if int64(a.Size) > maxFileBytes {
			cleanup()
			replyError(ctx, "%s 文件过大：%d 字节（当前上限 %d MiB）。", cleanFileName(a.Filename), a.Size, maxFileBytes>>20)
			return
		}
		tmpPath, _, size, err := downloadToTemp(a, maxFileBytes, core.HashSHA256)
		if err != nil {
			cleanup()
			replyError(ctx, "文件验签失败：下载原文件 %s 失败：%v", cleanFileName(a.Filename), err)
			return
		}
		pending.Sources = append(pending.Sources, pendingSource{
			TempPath: tmpPath, FileName: cleanFileName(a.Filename), MediaType: normalizeAttachmentMediaType(a), Size: size,
		})
	}
	putPendingVerify(pending)
	var b strings.Builder
	b.WriteString("# 已确认待验签文件\n\n")
	fmt.Fprintf(&b, "共 %d 个：\n", len(pending.Sources))
	for i, s := range pending.Sources {
		fmt.Fprintf(&b, "> %d. %s（%s，%d 字节）\n", i+1, s.FileName, s.MediaType, s.Size)
	}
	fmt.Fprintf(&b, "\n请上传对应的 .sig 签名文件（可一次上传多个，支持批量校对）；请在 %d 分钟内上传。", int(pendingVerifyTTL/time.Minute))
	reply(ctx, b.String())
}

// isEsignAutoVerify 仅在消息带 .sig 附件且不是显式指令时触发：
// 用此前通过「文件验签」确认的原文件（可多个）对上传的 .sig（可多个）批量校对。
func isEsignAutoVerify(ctx *zero.Ctx) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	if _, ok := parseCommand(ctx); ok {
		return false
	}
	plain := strings.TrimSpace(textutil.Plain(ctx))
	if strings.HasPrefix(plain, "/") {
		return false
	}
	for _, a := range combinedAttachments(ctx) {
		if isSigAttachment(a) {
			return true
		}
	}
	return false
}

func handleAutoVerify(ctx *zero.Ctx) {
	atts := combinedAttachments(ctx)
	var sigs []nb.Attachment
	for _, a := range atts {
		if isSigAttachment(a) {
			sigs = append(sigs, a)
		}
	}
	if len(sigs) == 0 {
		return
	}
	if len(sigs) > maxBatchVerifyFiles {
		replyError(ctx, "一次最多上传 %d 个 .sig 文件（本次 %d 个），请分批上传。", maxBatchVerifyFiles, len(sigs))
		return
	}
	scope := scopeIDForCtx(ctx)
	uid := ctx.Event.UserID
	pending, ok := getPendingVerify(scope, uid)
	if !ok || pending.WaitingSource || len(pending.Sources) == 0 {
		if ok && pending.WaitingSource {
			reply(ctx, "# 请先上传待验签原文件\n\n当前处于等待原文件状态：请先上传需要验签的原文件/图片（可一次上传多个），机器人确认原文件后会提示你上传对应的 .sig 签名文件。")
			return
		}
		reply(ctx, "# 尚未确认待验签文件\n\n请按以下步骤操作：\n> 1. 发送「文件验签」进入验签流程（可先发送指令，再上传原文件；也可直接附带/引用原文件发送「文件验签」）。\n> 2. 按提示上传对应的 .sig 签名文件（支持一次上传多个批量校对）。\n\n检测到 .sig："+cleanFileName(sigs[0].Filename))
		return
	}
	release, busy := tryStartJob(uid)
	if release == nil {
		replyError(ctx, "%s", busy)
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "已收到签名文件 .sig\n本次上传：%d 个\n待确认原文件共 %d 个\n", len(sigs), len(pending.Sources))
	for _, s := range pending.Sources {
		fmt.Fprintf(&b, "待验签原文件：%s（%s，%d 字节）\n", s.FileName, s.MediaType, s.Size)
	}
	b.WriteString("\n正在批量校对原文件与签名文件，完成后返回验签结果。")
	reply(ctx, b.String())
	sigsCopy := append([]nb.Attachment(nil), sigs...)
	pendingCopy := *pending
	pendingCopy.Sources = append([]pendingSource(nil), pending.Sources...)
	go func() {
		defer release()
		runPendingBatchVerify(ctx, uid, pendingCopy, sigsCopy)
	}()
}

type batchVerifyResult struct {
	SigName  string
	FileName string
	OK       bool
	Note     string
}

func runPendingBatchVerify(ctx *zero.Ctx, uid int64, pending pendingVerify, sigs []nb.Attachment) {
	consumed := make([]bool, len(pending.Sources))
	results := make([]batchVerifyResult, 0, len(sigs))
	for _, sigAtt := range sigs {
		sigName := cleanFileName(sigAtt.Filename)
		res := batchVerifyResult{SigName: sigName}
		sigData, err := downloadAttachmentLimit(sigAtt, MaxSignatureFileBytes)
		if err != nil {
			replyError(ctx, "验签失败：%s：下载 .sig 失败：%v", sigName, err)
			res.Note = "下载失败"
			results = append(results, res)
			continue
		}
		var env *core.Envelope
		var sigID string
		trimmed := strings.TrimSpace(string(sigData))
		if strings.HasPrefix(trimmed, "{") {
			parsed, _, _, sigBytes, perr := core.ParseEnvelope(sigData)
			if perr != nil {
				replyError(ctx, "验签失败：%s：解析 .sig 失败：%v", sigName, perr)
				res.Note = "解析失败"
				results = append(results, res)
				continue
			}
			env = parsed
			sigID = core.SigIDFromSignature(sigBytes)
		} else {
			rec, ok, ferr := getStore().FindSignatureByRawSignature(sigData)
			if ferr != nil {
				replyError(ctx, "验签失败：%s：查找签名记录失败：%v", sigName, ferr)
				res.Note = "查找记录失败"
				results = append(results, res)
				continue
			}
			if !ok {
				replyError(ctx, "验签失败：%s：这是外部兼容模式生成的原始二进制 .sig，本机找不到对应签名记录，无法恢复公钥和算法。\n\n请使用外部验证工具配合公钥 .pub 验证原文件；或让签名方切换「独立」模式重新签名生成可自动校对的 .sig。", sigName)
				res.Note = "外部兼容原始签名（本机无记录）"
				results = append(results, res)
				continue
			}
			env = &rec.Envelope
			sigID = rec.SigID
		}
		// 配对：优先匹配尚未使用且文件名一致的源文件；否则取第一个剩余源文件以给出明确失败结果。
		idx := -1
		for i, src := range pending.Sources {
			if !consumed[i] && src.FileName == env.FileName {
				idx = i
				break
			}
		}
		if idx == -1 {
			for i := range pending.Sources {
				if !consumed[i] {
					idx = i
					break
				}
			}
		}
		if idx == -1 {
			reply(ctx, fmt.Sprintf("验签失败：%s：待验签原文件已全部校验完毕，没有可配对的原文件。", sigName))
			res.Note = "无剩余原文件可配对"
			results = append(results, res)
			continue
		}
		src := pending.Sources[idx]
		res.FileName = src.FileName
		info, statErr := os.Stat(src.TempPath)
		if statErr != nil || info.IsDir() {
			replyError(ctx, "验签失败：%s：待验签原文件缓存已失效，请重新发送原文件并发送「文件验签」确认。", sigName)
			res.Note = "原文件缓存失效"
			results = append(results, res)
			continue
		}
		if info.Size() > limitForMode(env.EffectiveMode()) {
			reply(ctx, fmt.Sprintf("验签失败：%s：原文件过大：%d 字节（%s 模式上限 %d MiB）。", src.FileName, info.Size(), envelopeModeDisplay(env), limitForMode(env.EffectiveMode())>>20))
			res.Note = "原文件过大"
			results = append(results, res)
			continue
		}
		actualHash, actualSize, herr := hashFile(src.TempPath, env.EffectiveHashAlg())
		if herr != nil {
			replyError(ctx, "验签失败：%s：计算原文件摘要失败：%v", src.FileName, herr)
			res.Note = "计算摘要失败"
			results = append(results, res)
			continue
		}
		cfg, serr := getStore().GetSettings(pending.ScopeID)
		if serr != nil {
			replyError(ctx, "读取签名设置失败：%v", serr)
			res.Note = "读取设置失败"
			results = append(results, res)
			continue
		}
		job := verifyJob{scopeID: pending.ScopeID, cfg: cfg, actualName: src.FileName, mediaType: src.MediaType}
		rec := &core.SignatureRecord{SigID: sigID, OwnerUID: uid, Envelope: *env}
		if verifyTemp(ctx, uid, rec, src.TempPath, actualHash, actualSize, job) {
			consumed[idx] = true
			res.OK = true
			res.Note = "验签通过"
		} else {
			res.Note = "验签失败"
		}
		results = append(results, res)
	}
	// 更新/消耗待验签缓存：成功的源文件删除；失败或尚未匹配的源文件保留用于重试。
	// 以 TempPath 作为源文件身份进行匹配，不依赖 CreatedAt，避免并发/替换后残留缓存。
	consumedPaths := map[string]bool{}
	for i, src := range pending.Sources {
		if i < len(consumed) && consumed[i] {
			consumedPaths[src.TempPath] = true
			_ = os.Remove(src.TempPath)
		}
	}
	pendingMu.Lock()
	if p := pendingVerifies[pendingKey(pending.ScopeID, pending.UID)]; p != nil {
		remaining := make([]pendingSource, 0, len(p.Sources))
		for _, src := range p.Sources {
			if consumedPaths[src.TempPath] {
				continue
			}
			remaining = append(remaining, src)
		}
		p.Sources = remaining
		if len(remaining) == 0 && !p.WaitingSource {
			delete(pendingVerifies, pendingKey(pending.ScopeID, pending.UID))
		}
	}
	pendingMu.Unlock()
	if len(sigs) > 1 {
		var b strings.Builder
		pass, fail := 0, 0
		for _, r := range results {
			if r.OK {
				pass++
			} else {
				fail++
			}
		}
		fmt.Fprintf(&b, "# 批量验签结果\n\n共 %d 个 .sig：通过 %d，失败 %d\n\n", len(results), pass, fail)
		for _, r := range results {
			mark := "✅"
			if !r.OK {
				mark = "❌"
			}
			if r.FileName != "" {
				fmt.Fprintf(&b, "> - %s %s（.sig：%s）\n", mark, r.FileName, r.SigName)
			} else {
				fmt.Fprintf(&b, "> - %s .sig：%s（%s）\n", mark, r.SigName, r.Note)
			}
		}
		reply(ctx, b.String())
	}
}

// hashFile 流式计算本地临时文件的摘要与大小。
func hashFile(path, hashAlg string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h, err := core.NewHash(hashAlg)
	if err != nil {
		return "", 0, err
	}
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// ---------- 验签 ----------

type verifyJob struct {
	scopeID    int64
	cfg        core.ScopeSettings
	actualName string
	mediaType  string
}

// handleVerify：新流程——先确认待验签原文件，再提示用户上传 .sig 后校对。
// 为兼容旧用法，若参数显式是旧签名编号 Sxxxxxxxxxxxx 仍转旧路径。
func handleVerify(ctx *zero.Ctx, rest string) {
	fields := strings.Fields(rest)
	if len(fields) > 0 && isLegacySigID(fields[0]) {
		handleLegacyVerify(ctx, rest)
		return
	}
	handlePendingVerify(ctx, rest)
}

func handlePendingVerify(ctx *zero.Ctx, rest string) {
	idx, hasIdx, err := parseOptionalIndex(rest, "文件验签 [序号]")
	if err != nil {
		replyError(ctx, "%v", err)
		return
	}
	scope := scopeIDForCtx(ctx)
	uid := ctx.Event.UserID
	clearPendingFlows(scope, uid)
	var sources []nb.Attachment
	if hasIdx {
		att, prompt, cerr := chooseAttachment(ctx, idx, true, "文件验签 <序号>")
		if cerr != nil {
			replyError(ctx, "%v", cerr)
			return
		}
		if prompt != "" {
			reply(ctx, prompt)
			return
		}
		if !isSigAttachment(att) {
			sources = []nb.Attachment{att}
		}
	} else {
		sources = collectNonSigAttachments(ctx)
	}
	if len(sources) == 0 {
		// 先发送「文件验签」指令（不带原文件）：进入等待原文件状态，下一步上传源文件。
		putPendingVerify(&pendingVerify{ScopeID: scope, UID: uid, WaitingSource: true})
		reply(ctx, fmt.Sprintf("# 已进入文件验签流程\n\n请上传需要验签的原文件/图片（可一次上传多个，最多 %d 个）。\n\n机器人确认原文件后，会提示你上传对应的 .sig 签名文件（也支持批量上传）。", maxBatchVerifyFiles))
		return
	}
	if len(sources) > maxBatchVerifyFiles {
		replyError(ctx, "一次最多确认 %d 个待验签原文件（本次 %d 个），请分批发送。", maxBatchVerifyFiles, len(sources))
		return
	}
	release, busy := tryStartJob(uid)
	if release == nil {
		replyError(ctx, "%s", busy)
		return
	}
	reply(ctx, fmt.Sprintf("已受理文件验签任务\n待验签原文件：%d 个\n\n正在下载并确认原文件，随后会提示你上传对应的 .sig 签名文件（支持批量上传）。", len(sources)))
	sourcesCopy := append([]nb.Attachment(nil), sources...)
	go func() {
		defer release()
		downloadAndStorePendingSources(ctx, scope, uid, sourcesCopy)
	}()
}

// handleLegacyVerify 是旧的「文件验签 <签名编号>」路径，保留用于兼容历史消息。
func handleLegacyVerify(ctx *zero.Ctx, rest string) {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		reply(ctx, "用法：文件验签 <签名编号> [附件序号]\n请把要校验的文件/图片和指令放在同一条消息，或引用刚发送的文件/图片消息发送指令。")
		return
	}
	sigID := core.NormalizeSigID(fields[0])
	var idx int
	hasIdx := false
	if len(fields) >= 2 {
		n, err := strconv.Atoi(fields[1])
		if err != nil || n < 1 || len(fields) > 2 {
			reply(ctx, "用法：文件验签 <签名编号> [附件序号]")
			return
		}
		idx, hasIdx = n, true
	}
	uid := ctx.Event.UserID
	release, busy := tryStartJob(uid)
	if release == nil {
		replyError(ctx, "%s", busy)
		return
	}
	started := false
	defer func() {
		if !started {
			release()
		}
	}()

	rec, ok, err := getStore().GetSignature(sigID)
	if err != nil {
		replyError(ctx, "读取签名失败：%v", err)
		return
	}
	if !ok {
		replyError(ctx, "找不到签名编号 %s。如果是别人发来的 .sig 文件，请先附带/引用该文件发送「签名导入」。", sigID)
		return
	}
	hint := "文件验签 " + sigID + " <序号>"
	att, prompt, err := chooseAttachment(ctx, idx, hasIdx, hint)
	if err != nil {
		replyError(ctx, "%v", err)
		return
	}
	if prompt != "" {
		reply(ctx, prompt)
		return
	}
	if err := checkContentAttachment(att); err != nil {
		replyError(ctx, "%v", err)
		return
	}
	mode := rec.Envelope.EffectiveMode()
	limit := limitForMode(mode)
	if int64(att.Size) > limit {
		replyError(ctx, "文件过大：%d 字节（%s 模式上限 %d MiB）。", att.Size, modeDisplay(mode), limit>>20)
		return
	}
	cfg, err := getStore().GetSettings(scopeIDForCtx(ctx))
	if err != nil {
		replyError(ctx, "读取签名设置失败：%v", err)
		return
	}
	fileName := cleanFileName(att.Filename)
	mediaType := normalizeAttachmentMediaType(att)
	preLabel := prehashDisplay(rec.Envelope.EffectivePrehash())
	if mode == core.ModeExternal {
		preLabel = "不适用（外部兼容使用算法标准 pure / 标准哈希签名）"
	}
	reply(ctx, fmt.Sprintf("已受理验签任务\n签名编号：%s\n签名模式：%s\n摘要算法：%s\nPrehash：%s\n签名算法：%s\n本次文件：%s（%s）\n\n正在下载到临时缓存并在后台按元数据/信任/时间/重放策略校验，完成后返回结果并自动删除临时文件。",
		rec.SigID, modeDisplay(mode), hashDisplay(rec.Envelope.EffectiveHashAlg()), preLabel, rec.Algorithm, fileName, mediaType))
	started = true
	recCopy := *rec
	job := verifyJob{scopeID: scopeIDForCtx(ctx), cfg: cfg, actualName: fileName, mediaType: mediaType}
	go func() {
		defer release()
		runVerifyJob(ctx, uid, &recCopy, att, job)
	}()
}

func runVerifyJob(ctx *zero.Ctx, uid int64, rec *core.SignatureRecord, att nb.Attachment, job verifyJob) {
	env := &rec.Envelope
	mode := env.EffectiveMode()
	hashAlg := env.EffectiveHashAlg()
	limit := limitForMode(mode)
	tmpPath, actualHash, actualSize, err := downloadToTemp(att, limit, hashAlg)
	if err != nil {
		replyError(ctx, "后台验签失败：下载文件/图片失败：%v", err)
		return
	}
	defer os.Remove(tmpPath)
	verifyTemp(ctx, uid, rec, tmpPath, actualHash, actualSize, job)
}

// verifyTemp 用已经落盘的待验签原文件 + 解析后的信封执行完整校验。
// 返回 true 表示验签全部通过（调用方据此消耗待验签缓存）。
func verifyTemp(ctx *zero.Ctx, uid int64, rec *core.SignatureRecord, tmpPath, actualHash string, actualSize int64, job verifyJob) bool {
	env := &rec.Envelope
	mode := env.EffectiveMode()
	hashAlg := env.EffectiveHashAlg()
	weakMatched := false
	weakScore, weakThreshold := 0.0, 0.0

	var res core.VerifyFlags
	var err error
	if mode == core.ModeFile || mode == core.ModeExternal {
		wholeFileSem <- struct{}{}
		func() {
			defer func() { <-wholeFileSem }()
			var data []byte
			data, err = os.ReadFile(tmpPath)
			if err != nil {
				return
			}
			res, err = core.VerifyArtifact(env, data, actualHash, actualSize, job.actualName, job.mediaType)
		}()
		if err != nil {
			replyError(ctx, "验签出错：%v", err)
			return false
		}
	} else {
		res, err = core.VerifyArtifact(env, nil, actualHash, actualSize, job.actualName, job.mediaType)
		if err != nil {
			replyError(ctx, "验签出错：%v", err)
			return false
		}
	}
	pub, _ := base64.StdEncoding.DecodeString(env.PublicKey)
	fp := core.Fingerprint(pub)
	alg, _ := core.Lookup(env.Algorithm)
	algName := env.Algorithm
	if alg != nil {
		algName = alg.Display
	}
	common := fmt.Sprintf("签名编号：%s\n签名模式：%s\n摘要算法：%s\nPrehash：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s",
		rec.SigID, envelopeModeDisplay(env), hashDisplay(hashAlg), prehashDisplay(env.EffectivePrehash()), algName, env.Algorithm, env.KeyID, fp)

	// 弱派生匹配 / 混合模式分支：
	//   weak  ：只做视觉参考匹配（裁切/压缩后可识别，结果为弱验证，不冒充强签名）；
	//   hybrid：先走上方强签名路径，只有强签名不通过（内容/元数据/签名任一失败）才回退弱匹配。
	weakMode := env.ImageMatchMode
	exactStrongOK := res.CryptoValid && res.ContentMatch && res.MetadataMatch
	if weakMode == core.ImageModeWeak || (weakMode == core.ImageModeHybrid && !exactStrongOK) {
		data, rerr := os.ReadFile(tmpPath)
		if rerr != nil {
			replyError(ctx, "验签出错：读取图片失败：%v", rerr)
			return false
		}
		chk, verr := core.VerifyVisualArtifact(env, data)
		if verr != nil {
			replyError(ctx, "验签出错：弱派生匹配计算失败：%v", verr)
			return false
		}
		if !chk.SignatureValid {
			reply(ctx, fmt.Sprintf("验签失败：签名无效（签名文件或视觉参考可能被篡改）。\n%s\n文件：%s（%s，%d 字节）\n临时缓存已删除。", common, job.actualName, job.mediaType, actualSize))
			return false
		}
		if !chk.VisualMatch {
			title := "验签失败：强签名未通过，且弱派生匹配相似度不足。"
			if weakMode == core.ImageModeWeak {
				title = "验签失败：弱派生匹配相似度不足。"
			}
			reply(ctx, fmt.Sprintf("%s\n%s\n原文件：%s（%s，%d 字节）\n本次图片：%s（%s，%d 字节）\n本次内容摘要：%s\n视觉相似度：%.1f%%（阈值 %.1f%%）\n\n说明：弱派生匹配只表示图片视觉局部相关性，未达到阈值则不通过；该结果不等同于原文件强签名。临时缓存已删除。",
				title, common, orNone(env.FileName), orNone(env.ContentType), env.FileSize, job.actualName, job.mediaType, actualSize, actualHash, chk.VisualScore*100, chk.Threshold*100))
			return false
		}
		weakMatched = true
		weakScore, weakThreshold = chk.VisualScore, chk.Threshold
		res = core.VerifyFlags{ContentMatch: false, MetadataMatch: true, CryptoValid: true, Legacy: false}
	}

	if !weakMatched && !res.ContentMatch {
		reply(ctx, fmt.Sprintf("验签失败：文件/图片内容与签名不一致。\n%s\n原文件：%s（%d 字节）\n签名时内容摘要：%s\n本次上传：%s（%d 字节）\n本次内容摘要：%s\n\n请确认上传的是与签名时完全相同的文件或图片。临时缓存已删除。",
			common, orNone(env.FileName), env.FileSize, env.ContentDigest(), job.actualName, actualSize, actualHash))
		return false
	}
	if !weakMatched && !res.MetadataMatch {
		signedMeta := fmt.Sprintf("签名时元数据：文件名=%s，媒体类型=%s", orNone(env.FileName), orNone(env.ContentType))
		extra := "内容摘要相同，但元数据不在签名保护范围内则拒绝通过。"
		if !env.IsFileNameSigned() {
			signedMeta = fmt.Sprintf("签名时元数据：文件名不纳入签名范围（原文件名=%s），媒体类型=%s", orNone(env.FileName), orNone(env.ContentType))
			extra = "本次媒体类型与签名不一致，拒绝通过（文件名已设置不纳入签名范围，不参与比对）。"
		}
		reply(ctx, fmt.Sprintf("验签失败：文件元数据（文件名/媒体类型）与签入的元数据不一致。\n%s\n%s\n本次上传：文件名=%s，媒体类型=%s\n\n%s临时缓存已删除。",
			common, signedMeta, job.actualName, job.mediaType, extra))
		return false
	}
	if !weakMatched && !res.CryptoValid {
		reply(ctx, fmt.Sprintf("验签失败：密码学签名无效（签名文件或元数据可能被篡改）。\n%s\n文件：%s（%s，%d 字节）\n内容摘要：%s\n临时缓存已删除。", common, job.actualName, job.mediaType, actualSize, actualHash))
		return false
	}

	// v2 时间与重放校验；旧版 v1 仅兼容验签，明确提示无法防重放/过期。
	now := time.Now().Unix()
	tofuAdded := false
	// 密钥信任策略（按验签用户个人信任列表 + 当前作用域策略）；旧版 v1 也必须过信任闸门。
	trusted, conflict, terr := getStore().IsTrusted(uid, fp, env.KeyID)
	if terr != nil {
		replyError(ctx, "读取信任列表失败：%v", terr)
		return false
	}
	if conflict {
		reply(ctx, fmt.Sprintf("验签失败：密钥信任冲突——密钥编号 %s 与已信任的公钥指纹不一致，疑似密钥替换。\n%s\n本次指纹：%s\n请发送「签名设置 信任列表」检查，并重新确认公钥来源。临时缓存已删除。", env.KeyID, common, fp))
		return false
	}
	if !trusted {
		switch job.cfg.KeyTrust {
		case core.KeyTrustStrict:
			reply(ctx, fmt.Sprintf("验签失败：签名公钥尚未被信任（严格策略）。\n%s\n\n你（验签人）可先通过其他可信渠道核对公钥指纹，然后发送：\n签名设置 信任指纹 %s %s\n再重新上传 .sig 验签。临时缓存已删除。", common, fp, env.KeyID))
			return false
		case core.KeyTrustTOFU:
			tofuAdded = true
		case core.KeyTrustOff:
			// 宽松策略：跳过信任检查
		}
	}
	if !res.Legacy {
		if env.IssuedAt > 0 && now+clockSkewSeconds < env.IssuedAt {
			reply(ctx, fmt.Sprintf("验签失败：签名尚未生效（签发时间晚于当前时间）。\n%s\n签发时间：%s\n当前时间：%s\n临时缓存已删除。", common, fmtUnix(env.IssuedAt), fmtUnix(now)))
			return false
		}
		if env.ExpiresAt > 0 && now-clockSkewSeconds > env.ExpiresAt {
			reply(ctx, fmt.Sprintf("验签失败：签名已过期。\n%s\n签发时间：%s\n过期时间：%s\n当前时间：%s\n请重新签名后再验签。临时缓存已删除。", common, fmtUnix(env.IssuedAt), fmtExpiry(env.ExpiresAt), fmtUnix(now)))
			return false
		}
		if job.cfg.Replay == core.ReplayStrict {
			used, uerr := getStore().IsSignatureUsed(job.scopeID, uid, rec.SigID)
			if uerr != nil {
				replyError(ctx, "读取重放记录失败：%v", uerr)
				return false
			}
			if used {
				reply(ctx, fmt.Sprintf("验签失败：签名已被使用过（重放保护，按用户计次）。\n%s\n你在当前作用域已经成功验证过该签名一次；同一作用域内其他用户仍可各自验证一次。如确需重复验证，管理员可发送「签名设置 重放保护 关闭」。临时缓存已删除。", common))
				return false
			}
		}
	}

	legacyNote := ""
	if res.Legacy {
		legacyNote = "\n注意：这是旧版 v1 信封，不含元数据/时间/nonce；本次仅做内容与签名校验，无法防过期/重放。"
	}
	if tofuAdded {
		if terr := getStore().TrustKey(uid, fp, env.KeyID, env.Algorithm); terr != nil {
			replyError(ctx, "首次信任记录失败：%v", terr)
			return false
		}
	}
	replayNote := ""
	if !res.Legacy && job.cfg.Replay == core.ReplayStrict {
		already, merr := getStore().MarkSignatureUsed(job.scopeID, uid, rec.SigID, env.ExpiresAt, now)
		if merr != nil {
			replyError(ctx, "记录签名使用状态失败：%v", merr)
			return false
		}
		if already {
			reply(ctx, fmt.Sprintf("验签失败：签名已被使用过（重放保护，按用户计次）。\n%s\n临时缓存已删除。", common))
			return false
		}
		replayNote = "\n重放保护：本次验签成功已记录；你在当前作用域对该签名的一次使用已消耗（其他用户仍可各自验证一次）。"
	}
	trustNote := ""
	if trustDesc := trustDisplay(job.cfg.KeyTrust); trustDesc != "" {
		trustNote = fmt.Sprintf("\n密钥信任策略：%s", trustDesc)
		if tofuAdded {
			trustNote += "（首次使用，已自动记录该公钥指纹）"
		}
	}
	// 保存/更新签名索引，供结果里的「查看签名者信息」按钮按签名编号读取。
	_, _ = getStore().SaveEnvelope(uid, env)
	if weakMatched {
		title := "弱派生匹配通过 ⚠️（非强签名）"
		if env.ImageMatchMode == core.ImageModeHybrid {
			title = "弱派生匹配通过（混合模式回退）⚠️"
		}
		replyWithSignerButton(ctx, fmt.Sprintf("%s\n%s\n原文件：%s（%s，%d 字节）\n原文件摘要：%s\n本次图片：%s（%s，%d 字节）\n本次内容摘要：%s\n视觉相似度：%.1f%%（弱匹配阈值 %.1f%%）\n签发时间：%s\n过期时间：%s\nNonce：%s\n%s%s%s\n\n说明：本次图片字节与原强签名不一致（可能经过裁切/压缩）。该结果属于弱派生匹配，仅表示与签名时的视觉参考高概率相似，不是原文件逐字节完整性或来源的密码学证明。临时缓存已删除。",
			title, common, orNone(env.FileName), orNone(env.ContentType), env.FileSize, env.ContentDigest(), job.actualName, job.mediaType, actualSize, actualHash, weakScore*100, weakThreshold*100, fmtUnix(env.IssuedAt), fmtExpiry(env.ExpiresAt), orNone(env.Nonce), trustNote, replayNote, legacyNote), uid, rec.SigID)
		return true
	}
	replyWithSignerButton(ctx, fmt.Sprintf("验签通过 ✅\n%s\n原文件：%s（%s）\n本次文件：%s（%s）\n大小：%d 字节\n内容摘要：%s\n签发时间：%s\n过期时间：%s\nNonce：%s\n%s%s%s\n\n说明：签名已同时验证元数据、内容摘要与密码学签名；请结合公钥指纹确认签名者身份。临时缓存已删除。",
		common, orNone(env.FileName), orNone(env.ContentType), job.actualName, job.mediaType, actualSize, actualHash, fmtUnix(env.IssuedAt), fmtExpiry(env.ExpiresAt), orNone(env.Nonce), trustNote, replayNote, legacyNote), uid, rec.SigID)
	return true
}

func handleDetail(ctx *zero.Ctx, rest string) {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		reply(ctx, "用法：签名详情 <签名编号>")
		return
	}
	sigID := core.NormalizeSigID(fields[0])
	rec, ok, err := getStore().GetSignature(sigID)
	if err != nil {
		replyError(ctx, "读取签名失败：%v", err)
		return
	}
	if !ok {
		replyError(ctx, "找不到签名编号 %s。", sigID)
		return
	}
	env := &rec.Envelope
	alg, _ := core.Lookup(env.Algorithm)
	algName := env.Algorithm
	if alg != nil {
		algName = alg.Display
	}
	sig, _ := base64.StdEncoding.DecodeString(env.Signature)
	pub, _ := base64.StdEncoding.DecodeString(env.PublicKey)
	legacy := ""
	if env.Format == core.LegacyEnvelopeFormat {
		legacy = "\n注意：旧版 v1 信封（无元数据/时间/nonce 保护）"
	}
	reply(ctx, fmt.Sprintf("签名详情\n签名编号：%s\n格式：%s\n签名模式：%s\n摘要算法：%s\nPrehash：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s（%s）\n大小：%d 字节\n内容摘要：%s\n签发时间：%s\n过期时间：%s\nNonce：%s\n签名长度：%d 字节\n公钥长度：%d 字节\n创建时间：%s%s",
		rec.SigID, env.Format, envelopeModeDisplay(env), hashDisplay(env.EffectiveHashAlg()), prehashDisplay(env.EffectivePrehash()), algName, env.Algorithm, env.KeyID, env.KeyFingerprint, orNone(env.FileName), orNone(env.ContentType), env.FileSize, env.ContentDigest(), fmtUnix(env.IssuedAt), fmtExpiry(env.ExpiresAt), orNone(env.Nonce), len(sig), len(pub), fmtUnix(rec.CreatedAt), legacy))
}

// ---------- 下载、临时缓存与清理 ----------

func downloadAttachmentLimit(a nb.Attachment, limit int64) ([]byte, error) {
	if a.URL == "" {
		return nil, errors.New("附件没有下载地址")
	}
	if int64(a.Size) > limit {
		return nil, fmt.Errorf("文件过大：%d 字节（上限 %d 字节）", a.Size, limit)
	}
	reqCtx, cancel := context.WithTimeout(context.Background(), downloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, a.URL, nil)
	if err != nil {
		return nil, fmt.Errorf("附件地址无效: %w", err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 nanobot-esign")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := httpCli.Do(req)
	if err != nil {
		return nil, humanizeDownloadErr(err, reqCtx)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return nil, fmt.Errorf("文件过大：%d 字节（上限 %d 字节）", resp.ContentLength, limit)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, humanizeDownloadErr(err, reqCtx)
	}
	if len(data) == 0 {
		return nil, errors.New("附件内容为空")
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("文件过大（上限 %d 字节）", limit)
	}
	if resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength {
		return nil, fmt.Errorf("下载不完整：Content-Length=%d 实际=%d", resp.ContentLength, len(data))
	}
	return data, nil
}

// downloadToTemp 将附件流式下载到临时缓存，同时用所选摘要算法计算内容摘要。
func downloadToTemp(a nb.Attachment, limit int64, hashAlg string) (path, digestHex string, size int64, err error) {
	if a.URL == "" {
		return "", "", 0, errors.New("附件没有下载地址")
	}
	if int64(a.Size) > limit {
		return "", "", 0, fmt.Errorf("文件过大：%d 字节（上限 %d 字节）", a.Size, limit)
	}
	h, err := core.NewHash(hashAlg)
	if err != nil {
		return "", "", 0, err
	}
	reqCtx, cancel := context.WithTimeout(context.Background(), downloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, a.URL, nil)
	if err != nil {
		return "", "", 0, fmt.Errorf("附件地址无效: %w", err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 nanobot-esign")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := httpCli.Do(req)
	if err != nil {
		return "", "", 0, humanizeDownloadErr(err, reqCtx)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return "", "", 0, fmt.Errorf("文件过大：%d 字节（上限 %d 字节）", resp.ContentLength, limit)
	}
	dir := tmpDirPath()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", 0, fmt.Errorf("创建临时目录失败: %w", err)
	}
	f, err := os.CreateTemp(dir, "sign-*.tmp")
	if err != nil {
		return "", "", 0, fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpPath := f.Name()
	_ = f.Chmod(0o600)
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, limit+1))
	if copyErr != nil {
		return "", "", 0, humanizeDownloadErr(copyErr, reqCtx)
	}
	if n == 0 {
		return "", "", 0, errors.New("附件内容为空")
	}
	if n > limit {
		return "", "", 0, fmt.Errorf("文件过大（上限 %d 字节）", limit)
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return "", "", 0, fmt.Errorf("下载不完整：Content-Length=%d 实际=%d", resp.ContentLength, n)
	}
	if err := f.Close(); err != nil {
		return "", "", 0, fmt.Errorf("写入临时缓存失败: %w", err)
	}
	ok = true
	return tmpPath, hex.EncodeToString(h.Sum(nil)), n, nil
}

func humanizeDownloadErr(err error, reqCtx context.Context) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("下载超时（超过 %s）", downloadTimeout)
	}
	if errors.Is(err, context.Canceled) {
		return errors.New("下载已取消")
	}
	return err
}

func cleanFileName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || strings.ContainsRune(`/\:*?"<>|`, r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	runes := []rune(name)
	if len(runes) > 120 {
		name = string(runes[:120])
	}
	if name == "" || name == "." || name == ".." {
		name = "file.bin"
	}
	return name
}

func sigFileDisplayName(original string) string {
	base := cleanFileName(original)
	if len([]rune(base)) > 72 {
		base = string([]rune(base)[:72])
	}
	return base + ".sig"
}
