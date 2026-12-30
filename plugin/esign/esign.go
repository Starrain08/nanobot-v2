// Package esign 文件/图片签名校验插件（经典非对称 + 后量子签名）。
//
// 两种签名模式：
//   - hash（流式哈希，默认）：边下载边写临时文件并更新 SHA-256，只对
//     「算法 ID + SHA-256 + 文件大小」规范化摘要消息签名，适合大文件；
//   - file（整文件）：下载到临时缓存后，把完整文件字节作为签名算法的消息，
//     适合需要标准 pure 模式互通或整文件直接签名的场景。
//
// 签名在后台任务中执行：先下载到 data/esign/tmp 临时缓存，处理完成后无论成功
// 失败都会删除临时文件，再返回签名结果和 .sig 分离式签名信封。默认限制与超时
// 可通过环境变量调整（见常量与 env 读取）。
package esign

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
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
	// MaxSignatureFileBytes 是导入的 .sig 文件大小上限。
	// 现有算法中最大的 SLH-DSA-SHA2-128f 签名约 17KB，16MiB 足够宽松。
	MaxSignatureFileBytes int64 = 16 << 20

	defaultMaxFileMB       = 512
	defaultWholeFileMaxMB  = 256
	defaultConcurrency     = 2
	defaultDownloadTimeout = 10 * time.Minute
)

var (
	engine = control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "文件/图片签名校验（经典 + 后量子）",
		Help: "- 签名算法：查看支持的经典非对称/后量子签名算法\n" +
			"- 签名帮助：完整用法\n" +
			"- 签名密钥生成 <算法> [标签]：生成签名密钥（私钥仅保存在机器人私有目录）\n" +
			"- 签名密钥列表 / 签名公钥 <密钥编号> / 签名密钥删除 <密钥编号>\n" +
			"- 文件签名 [密钥编号] [附件序号] [整文件]：流式哈希签名（默认）；追加「整文件」切换到整文件模式\n" +
			"- 整文件签名 [密钥编号] [附件序号]：整文件模式签名\n" +
			"- 签名导入 [附件序号] / 签名详情 <签名编号>\n" +
			"- 文件验签 <签名编号> [附件序号]：自动按签名信封模式验证\n" +
			"说明：签名在后台执行；签名文件先临时缓存，完成后自动删除。语音/视频暂不支持。\n",
		PrivateDataFolder: "esign",
	})

	storeOnce sync.Once
	sigStore  *core.Store

	maxFileBytes      = int64(envInt("NB_ESIGN_MAX_FILE_MB", defaultMaxFileMB)) << 20
	wholeFileMaxBytes = int64(envInt("NB_ESIGN_WHOLE_FILE_MAX_MB", defaultWholeFileMaxMB)) << 20
	downloadTimeout   = envDuration("NB_ESIGN_DOWNLOAD_TIMEOUT", defaultDownloadTimeout)
	jobSlots          = make(chan struct{}, envInt("NB_ESIGN_CONCURRENCY", defaultConcurrency))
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

	// 连接/响应头 30 秒超时；总下载超时由 downloadTimeout 控制（大文件需要更久）。
	httpCli = &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			ExpectContinueTimeout: 5 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConns:          32,
			DisableCompression:    true, // 附件按原始字节哈希/签名，禁止自动 gzip 解压
		},
	}

	engine.On("message", isEsignCommand).SetBlock(true).Handle(dispatch)
}

func getStore() *core.Store {
	storeOnce.Do(func() {
		sigStore = core.NewStore(engine.DataFolder())
		cleanupStaleTemps()
	})
	return sigStore
}

func tmpDirPath() string {
	return filepath.Join(engine.DataFolder(), "tmp")
}

// cleanupStaleTemps 清理进程异常退出可能遗留的临时文件（超过 1 小时）。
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

// tryStartJob 做全局并发槽 + 单用户互斥保护；不阻塞事件处理，忙时直接返回提示。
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

// parseCommand 严格解析签名插件指令：关键字后必须是结尾或空白，避免普通聊天误触发。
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
	for _, name := range []string{"签名密钥生成", "签名密钥删除", "签名公钥", "文件签名", "整文件签名", "文件验签", "签名导入", "签名详情"} {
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
	ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(text))
}

func replyError(ctx *zero.Ctx, format string, args ...interface{}) {
	reply(ctx, "【签名插件】"+fmt.Sprintf(format, args...))
}

func sendFile(ctx *zero.Ctx, name string, data []byte) {
	ref := "base64://" + base64.StdEncoding.EncodeToString(data)
	ctx.SendChain(message.File(ref, name))
}

func modeDisplay(mode string) string {
	if mode == core.ModeFile {
		return "整文件签名（file）"
	}
	return "流式哈希签名（hash）"
}

func dispatch(ctx *zero.Ctx) {
	cmd, ok := parseCommand(ctx)
	if !ok {
		return
	}
	switch cmd.name {
	case "签名帮助":
		reply(ctx, helpText())
	case "签名算法":
		reply(ctx, algorithmText())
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
		reply(ctx, helpText())
	}
}

func helpText() string {
	return fmt.Sprintf("【文件/图片签名校验】\n"+
		"支持算法：签名算法\n"+
		"1) 生成密钥：签名密钥生成 <算法> [标签]\n"+
		"   例：签名密钥生成 ed25519 我的日常签名\n"+
		"   例：签名密钥生成 ml-dsa-65 后量子签名\n"+
		"   私钥只保存在机器人私有目录，不会发到聊天；公钥以 .pub 文件附回。\n"+
		"2) 文件签名：同一条消息附带或引用文件/图片，发送：\n"+
		"   文件签名 [密钥编号] [附件序号]\n"+
		"   只有一个密钥时可省略编号；只有一个附件时可省略序号。\n"+
		"   默认是流式哈希模式（对算法ID+SHA-256+大小签名，推荐大文件）。\n"+
		"   追加「整文件」或使用「整文件签名」切换到整文件模式：\n"+
		"   文件签名 <密钥编号> <附件序号> 整文件\n"+
		"   整文件签名 [密钥编号] [附件序号]\n"+
		"3) 文件验签：附带或引用文件/图片，发送：\n"+
		"   文件验签 <签名编号> [附件序号]\n"+
		"   验证时自动按 .sig 信封里的模式（hash 或 file）校验。\n"+
		"4) 导入外部 .sig：附带/引用签名文件发送：签名导入 [附件序号]\n"+
		"5) 管理：签名密钥列表 / 签名公钥 <密钥编号> / 签名密钥删除 <密钥编号> / 签名详情 <签名编号>\n"+
		"6) 多附件：检测到多个附件时机器人会列出清单，请按提示在指令最后加序号（如：文件签名 %s 2）。\n"+
		"7) 后台处理：签名任务先下载到 data/esign/tmp 临时缓存，再在后台执行；完成或失败都会删除临时文件并返回结果。\n"+
		"限制：单个文件/图片 ≤ %d MiB（流式哈希模式可配置 NB_ESIGN_MAX_FILE_MB）；整文件模式默认 ≤ %d MiB（NB_ESIGN_WHOLE_FILE_MAX_MB，需要整文件载入内存）；\n"+
		"      .sig 导入 ≤ %d MiB；并发默认 %d（NB_ESIGN_CONCURRENCY），下载总超时 %s（NB_ESIGN_DOWNLOAD_TIMEOUT）；语音/视频暂不参与签名。",
		"Kxxxxxxxxxxxx", maxFileBytes>>20, wholeFileMaxBytes>>20, MaxSignatureFileBytes>>20, cap(jobSlots), downloadTimeout)
}

func algorithmText() string {
	var b strings.Builder
	b.WriteString("支持的签名算法（指令中填写算法 ID）：\n")
	lastFamily := ""
	for _, a := range core.ListAlgorithms() {
		if a.Family != lastFamily {
			b.WriteString("\n【" + a.Family + "】\n")
			lastFamily = a.Family
		}
		fmt.Fprintf(&b, "- %s（%s）：%s\n", a.ID, a.Display, a.Note)
	}
	b.WriteString("\n说明：后量子算法来自 Cloudflare CIRCL（ML-DSA 为 NIST FIPS 204，SLH-DSA 为 NIST FIPS 205）。\n")
	b.WriteString("hash 模式：签名「算法 ID + 文件 SHA-256 + 文件大小」规范化摘要；\n")
	b.WriteString("file 模式：直接把整个文件字节作为签名消息（RSA/ECDSA 内部仍按标准哈希）。")
	return b.String()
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
	data, err := json.MarshalIndent(pubFile, "", "  ")
	if err != nil {
		replyError(ctx, "编码公钥文件失败：%v", err)
		return
	}
	reply(ctx, fmt.Sprintf("签名密钥已生成\n密钥编号：%s\n算法：%s（%s）\n标签：%s\n公钥指纹：%s\n\n私钥仅保存在机器人私有目录，不会发送到聊天中；请保留密钥编号用于签名。\n公钥文件见下方附件（%s.pub）。",
		rec.KeyID, alg.Display, alg.ID, orNone(rec.Label), pubFile.Fingerprint, rec.KeyID))
	sendFile(ctx, rec.KeyID+".pub", append(data, '\n'))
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
			i+1, k.KeyID, algName, k.Algorithm, orNone(k.Label), core.Fingerprint(pub), time.Unix(k.CreatedAt, 0).Format("2006-01-02 15:04:05"))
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
	data, err := json.MarshalIndent(pubFile, "", "  ")
	if err != nil {
		replyError(ctx, "编码公钥文件失败：%v", err)
		return
	}
	alg, _ := core.Lookup(rec.Algorithm)
	name := rec.Algorithm
	if alg != nil {
		name = alg.Display
	}
	reply(ctx, fmt.Sprintf("公钥导出\n密钥编号：%s\n算法：%s（%s）\n标签：%s\n公钥指纹：%s\n\n公钥文件见下方附件；公钥可公开分享，私钥不会随公钥导出。",
		rec.KeyID, name, rec.Algorithm, orNone(rec.Label), pubFile.Fingerprint))
	sendFile(ctx, rec.KeyID+".pub", append(data, '\n'))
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

// ---------- 签名参数解析与多附件选择 ----------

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

// chooseAttachment 按序号选附件；多附件未指定序号或序号越界时返回提示文本。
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

func limitForMode(mode string) int64 {
	if mode == core.ModeFile && wholeFileMaxBytes > 0 && wholeFileMaxBytes < maxFileBytes {
		return wholeFileMaxBytes
	}
	return maxFileBytes
}

// ---------- 签名（后台任务 + 临时缓存） ----------

func handleSign(ctx *zero.Ctx, rest, defaultMode string) {
	uid := ctx.Event.UserID
	opts, err := parseSignArgs(rest, defaultMode)
	if err != nil {
		replyError(ctx, "%v\n用法：文件签名 [密钥编号] [附件序号] [整文件] / 整文件签名 [密钥编号] [附件序号]", err)
		return
	}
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
	limit := limitForMode(opts.mode)
	if int64(att.Size) > limit {
		replyError(ctx, "%s文件过大：%d 字节（当前模式上限 %d MiB）。", modeDisplay(opts.mode), att.Size, limit>>20)
		return
	}
	fileName := cleanFileName(att.Filename)
	mode := opts.mode
	alg, _ := core.Lookup(rec.Algorithm)
	algName := rec.Algorithm
	if alg != nil {
		algName = alg.Display
	}
	reply(ctx, fmt.Sprintf("已受理签名任务\n任务模式：%s\n算法：%s（%s）\n密钥编号：%s\n文件：%s\n\n正在下载到临时缓存并在后台签名，完成后会返回签名结果和 .sig 附件，并自动删除临时文件。",
		modeDisplay(mode), algName, rec.Algorithm, rec.KeyID, fileName))
	started = true
	recCopy := *rec
	go func() {
		defer release()
		runSignJob(ctx, uid, &recCopy, mode, att, fileName)
	}()
}

func runSignJob(ctx *zero.Ctx, uid int64, rec *core.KeyRecord, mode string, att nb.Attachment, fileName string) {
	limit := limitForMode(mode)
	tmpPath, hash, size, err := downloadToTemp(att, limit)
	if err != nil {
		replyError(ctx, "后台签名失败：下载文件/图片失败：%v", err)
		return
	}
	defer os.Remove(tmpPath) // 无论成功失败都清理临时缓存

	var env *core.Envelope
	if mode == core.ModeFile {
		// 整文件模式需要把完整文件交给签名算法；限制整文件并发避免内存峰值叠加。
		wholeFileSem <- struct{}{}
		func() {
			defer func() { <-wholeFileSem }()
			data, rerr := os.ReadFile(tmpPath)
			if rerr != nil {
				err = rerr
				return
			}
			env, err = core.SignWholeFile(rec, fileName, data)
		}()
		if err != nil {
			replyError(ctx, "后台签名失败：%v", err)
			return
		}
	} else {
		env, err = core.SignDigest(rec, fileName, hash, size)
		if err != nil {
			replyError(ctx, "后台签名失败：%v", err)
			return
		}
	}
	_ = hash
	_ = size
	sigRec, err := getStore().SaveEnvelope(uid, env)
	if err != nil {
		replyError(ctx, "保存签名失败：%v", err)
		return
	}
	sigData, err := core.MarshalEnvelope(env)
	if err != nil {
		replyError(ctx, "编码签名文件失败：%v", err)
		return
	}
	alg, _ := core.Lookup(env.Algorithm)
	algName := env.Algorithm
	if alg != nil {
		algName = alg.Display
	}
	pub, _ := base64.StdEncoding.DecodeString(env.PublicKey)
	reply(ctx, fmt.Sprintf("签名成功\n签名编号：%s\n签名模式：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s\n大小：%d 字节\nSHA-256：%s\n\n临时缓存已删除；签名文件见下方附件（%s）。\n验签：附带/引用原文件或图片发送「文件验签 %s」；别人收到的 .sig 可先「签名导入」。",
		sigRec.SigID, modeDisplay(env.EffectiveMode()), algName, env.Algorithm, env.KeyID, core.Fingerprint(pub), fileName, env.FileSize, env.SHA256, sigFileDisplayName(fileName), sigRec.SigID))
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
		replyError(ctx, "导入签名失败：%v", err)
		return
	}
	alg, _ := core.Lookup(rec.Algorithm)
	algName := rec.Algorithm
	if alg != nil {
		algName = alg.Display
	}
	pub, _ := base64.StdEncoding.DecodeString(rec.PublicKey)
	reply(ctx, fmt.Sprintf("签名导入成功\n签名编号：%s\n签名模式：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s\n大小：%d 字节\nSHA-256：%s\n\n下一步：在消息中附带或引用要校验的文件/图片，发送「文件验签 %s」。",
		rec.SigID, modeDisplay(rec.Envelope.EffectiveMode()), algName, rec.Algorithm, rec.KeyID, core.Fingerprint(pub), orNone(rec.FileName), rec.FileSize, rec.SHA256, rec.SigID))
}

// ---------- 验签（后台任务 + 临时缓存） ----------

func handleVerify(ctx *zero.Ctx, rest string) {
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
	fileName := cleanFileName(att.Filename)
	reply(ctx, fmt.Sprintf("已受理验签任务\n签名编号：%s\n签名模式：%s\n签名算法：%s\n本次文件：%s\n\n正在下载到临时缓存并在后台校验，完成后返回结果并自动删除临时文件。",
		rec.SigID, modeDisplay(mode), rec.Algorithm, fileName))
	started = true
	recCopy := *rec
	go func() {
		defer release()
		runVerifyJob(ctx, &recCopy, att, fileName)
	}()
}

func runVerifyJob(ctx *zero.Ctx, rec *core.SignatureRecord, att nb.Attachment, actualName string) {
	mode := rec.Envelope.EffectiveMode()
	limit := limitForMode(mode)
	tmpPath, actualHash, actualSize, err := downloadToTemp(att, limit)
	if err != nil {
		replyError(ctx, "后台验签失败：下载文件/图片失败：%v", err)
		return
	}
	defer os.Remove(tmpPath) // 无论成功失败都清理临时缓存

	var verified, contentMatch bool
	if mode == core.ModeFile {
		wholeFileSem <- struct{}{}
		func() {
			defer func() { <-wholeFileSem }()
			data, rerr := os.ReadFile(tmpPath)
			if rerr != nil {
				err = rerr
				return
			}
			verified, contentMatch, err = core.VerifyWholeFile(&rec.Envelope, data, actualHash, actualSize)
		}()
		if err != nil {
			replyError(ctx, "验签出错：%v", err)
			return
		}
	} else {
		verified, contentMatch, err = core.VerifyHash(&rec.Envelope, actualHash, actualSize)
		if err != nil {
			replyError(ctx, "验签出错：%v", err)
			return
		}
	}
	alg, _ := core.Lookup(rec.Algorithm)
	algName := rec.Algorithm
	if alg != nil {
		algName = alg.Display
	}
	pub, _ := base64.StdEncoding.DecodeString(rec.PublicKey)
	if !contentMatch {
		reply(ctx, fmt.Sprintf("验签失败：文件/图片内容与签名不一致。\n签名编号：%s\n签名模式：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s（%d 字节）\n签名时 SHA-256：%s\n本次上传：%s（%d 字节）\n本次 SHA-256：%s\n\n请确认上传的是与签名时完全相同的文件或图片。临时缓存已删除。",
			rec.SigID, modeDisplay(mode), algName, rec.Algorithm, rec.KeyID, core.Fingerprint(pub), orNone(rec.FileName), rec.FileSize, rec.SHA256, actualName, actualSize, actualHash))
		return
	}
	if !verified {
		reply(ctx, fmt.Sprintf("验签失败：文件摘要一致，但密码学签名无效（签名文件可能被篡改）。\n签名编号：%s\n签名模式：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n文件：%s\n大小：%d 字节\nSHA-256：%s\n临时缓存已删除。",
			rec.SigID, modeDisplay(mode), algName, rec.Algorithm, rec.KeyID, core.Fingerprint(pub), actualName, actualSize, actualHash))
		return
	}
	reply(ctx, fmt.Sprintf("验签通过 ✅\n签名编号：%s\n签名模式：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s\n本次文件：%s\n大小：%d 字节\nSHA-256：%s\n\n说明：以上签名由随签名信封携带的公钥验证通过；请结合公钥指纹确认签名者身份。临时缓存已删除。",
		rec.SigID, modeDisplay(mode), algName, rec.Algorithm, rec.KeyID, core.Fingerprint(pub), orNone(rec.FileName), actualName, actualSize, actualHash))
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
	alg, _ := core.Lookup(rec.Algorithm)
	algName := rec.Algorithm
	if alg != nil {
		algName = alg.Display
	}
	pub, _ := base64.StdEncoding.DecodeString(rec.PublicKey)
	sig, _ := base64.StdEncoding.DecodeString(rec.Signature)
	reply(ctx, fmt.Sprintf("签名详情\n签名编号：%s\n签名模式：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s\n大小：%d 字节\nSHA-256：%s\n签名长度：%d 字节\n公钥长度：%d 字节\n创建时间：%s",
		rec.SigID, modeDisplay(rec.Envelope.EffectiveMode()), algName, rec.Algorithm, rec.KeyID, core.Fingerprint(pub), orNone(rec.FileName), rec.FileSize, rec.SHA256, len(sig), len(pub), time.Unix(rec.CreatedAt, 0).Format("2006-01-02 15:04:05")))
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

// downloadToTemp 把附件流式下载到 data/esign/tmp 临时文件，同时计算 SHA-256 和大小。
// 失败路径由内部负责删除半截临时文件；成功路径由调用方 defer os.Remove 清理。
func downloadToTemp(a nb.Attachment, limit int64) (path, sha256Hex string, size int64, err error) {
	if a.URL == "" {
		return "", "", 0, errors.New("附件没有下载地址")
	}
	if int64(a.Size) > limit {
		return "", "", 0, fmt.Errorf("文件过大：%d 字节（上限 %d 字节）", a.Size, limit)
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
	h := sha256.New()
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
