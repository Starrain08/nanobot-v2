// Package esign 文件/图片签名校验插件（经典非对称 + 后量子签名）。
//
// 设计要点：
//   - 所有算法统一对「文件 SHA-256 + 文件大小 + 算法 ID」的规范化摘要消息签名，
//     大文件只需流式/一次性计算 SHA-256；
//   - 私钥只保存在机器人私有数据目录（data/esign/state.json，0600），不会发到聊天；
//   - 公钥随 .sig 分离式签名信封一起携带，导入外部签名后可用「文件验签 编号」校验文件；
//   - 算法选择：Ed25519、ECDSA P-256/P-384、RSA-PSS 2048/3072，
//     以及 ML-DSA-44/65/87（FIPS 204）和 SLH-DSA-SHA2-128s/128f（FIPS 205）。
package esign

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	// MaxDownloadBytes 是单个文件/图片下载上限（20 MiB）。
	MaxDownloadBytes int64 = 20 << 20
	// MaxSignatureFileBytes 是导入的 .sig 文件大小上限。
	MaxSignatureFileBytes int64 = 2 << 20
)

var (
	engine = control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "文件/图片签名校验（经典 + 后量子）",
		Help: "- 签名算法：查看支持的经典非对称/后量子签名算法\n" +
			"- 签名帮助：完整用法\n" +
			"- 签名密钥生成 <算法> [标签]：生成签名密钥（私钥保存在机器人私有目录）\n" +
			"- 签名密钥列表 / 签名公钥 <密钥编号> / 签名密钥删除 <密钥编号>\n" +
			"- 文件签名 [密钥编号]：同一条消息附带或引用文件/图片，生成 .sig 签名文件\n" +
			"- 签名导入：同一条消息附带或引用 .sig 签名文件，导入外部签名\n" +
			"- 文件验签 <签名编号>：同一条消息附带或引用原文件/图片\n" +
			"- 签名详情 <签名编号>\n",
		PrivateDataFolder: "esign",
	})

	storeOnce sync.Once
	sigStore  *core.Store
	httpCli   = &http.Client{Timeout: 30 * time.Second}
)

func getStore() *core.Store {
	storeOnce.Do(func() {
		sigStore = core.NewStore(engine.DataFolder())
	})
	return sigStore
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
	for _, name := range []string{"签名帮助", "签名算法", "签名密钥列表", "签名导入"} {
		if plain == name {
			return command{name: name}, true
		}
	}
	for _, name := range []string{"签名密钥生成", "签名密钥删除", "签名公钥", "文件签名", "文件验签", "签名详情"} {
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

func init() {
	engine.On("message", isEsignCommand).SetBlock(true).Handle(dispatch)
}

func reply(ctx *zero.Ctx, text string) {
	ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(text))
}

func replyError(ctx *zero.Ctx, format string, args ...interface{}) {
	reply(ctx, "【签名插件】"+fmt.Sprintf(format, args...))
}

func sendFile(ctx *zero.Ctx, name string, data []byte) {
	// 签名/公钥文件很小，直接 base64 上传，避免本地路径在官方上传组件里解析失败。
	ref := "base64://" + base64.StdEncoding.EncodeToString(data)
	ctx.SendChain(message.File(ref, name))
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
		handleSign(ctx, cmd.rest)
	case "签名导入":
		handleImport(ctx)
	case "文件验签":
		handleVerify(ctx, cmd.rest)
	case "签名详情":
		handleDetail(ctx, cmd.rest)
	default:
		reply(ctx, helpText())
	}
}

func helpText() string {
	return "【文件/图片签名校验】\n" +
		"1) 查看算法：签名算法\n" +
		"2) 生成密钥：签名密钥生成 <算法> [标签]\n" +
		"   - 例：签名密钥生成 ed25519 我的日常签名\n" +
		"   - 例：签名密钥生成 ml-dsa-65 后量子签名\n" +
		"   - 私钥保存在机器人私有目录，不会发到聊天；公钥会作为 .pub 文件附回。\n" +
		"3) 文件签名：在同一条消息附带或引用文件/图片，发送：\n" +
		"   文件签名 <密钥编号>    （只有一个密钥时可省略编号）\n" +
		"   - 机器人返回「签名编号 S...」以及 .sig 分离式签名文件。\n" +
		"4) 文件验签：在同一条消息附带或引用文件/图片，发送：\n" +
		"   文件验签 <签名编号>\n" +
		"   - 签名文件自带公钥，可直接校验，不需要对方在机器人上注册公钥。\n" +
		"5) 导入别人的签名：附带或引用 .sig 文件，发送：签名导入\n" +
		"   - 导入后回复签名编号，再用原文件执行「文件验签 <签名编号>」。\n" +
		"6) 其他：签名密钥列表 / 签名公钥 <密钥编号> / 签名密钥删除 <密钥编号> / 签名详情 <签名编号>\n" +
		"限制：单个文件/图片 ≤ 20 MiB；一次只处理一个附件；签名的内容绑定文件字节、大小与 SHA-256。"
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
	b.WriteString("所有算法统一签名「算法 ID + 文件 SHA-256 + 文件大小」的规范化摘要。")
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
		// 保留标签中的空格；只去掉算法 ID 和其后的空白。
		label = strings.TrimSpace(rest[len(fields[0]):])
	}
	if utf8.RuneCountInString(label) > core.MaxLabelRunes {
		replyError(ctx, "标签最长 %d 个字符。", core.MaxLabelRunes)
		return
	}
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
	labelShow := rec.Label
	if labelShow == "" {
		labelShow = "（无）"
	}
	reply(ctx, fmt.Sprintf("签名密钥已生成\n密钥编号：%s\n算法：%s（%s）\n标签：%s\n公钥指纹：%s\n\n私钥仅保存在机器人私有目录，不会发送到聊天中；请保留密钥编号用于签名。\n公钥文件见下方附件（%s.pub）。",
		rec.KeyID, alg.Display, alg.ID, labelShow, pubFile.Fingerprint, rec.KeyID))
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
	fmt.Fprintf(&b, "你的签名密钥（%d/%d）：\n", len(keys), core.MaxKeysPerOwner)
	for i, k := range keys {
		alg, _ := core.Lookup(k.Algorithm)
		algName := k.Algorithm
		if alg != nil {
			algName = alg.Display
		}
		pub, _ := base64.StdEncoding.DecodeString(k.PublicKey)
		label := k.Label
		if label == "" {
			label = "（无标签）"
		}
		fmt.Fprintf(&b, "%d. %s\n   算法：%s（%s）\n   标签：%s\n   公钥指纹：%s\n   创建时间：%s\n",
			i+1, k.KeyID, algName, k.Algorithm, label, core.Fingerprint(pub), time.Unix(k.CreatedAt, 0).Format("2006-01-02 15:04:05"))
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
	id := core.NormalizeKeyID(fields[0])
	if err := getStore().DeleteKey(ctx.Event.UserID, id); err != nil {
		replyError(ctx, "%v", err)
		return
	}
	reply(ctx, fmt.Sprintf("已删除签名密钥 %s。\n注意：之前已经生成的 .sig 签名文件内含公钥，仍然可以继续验签；但该密钥不能再用于新签名。", id))
}

func handleSign(ctx *zero.Ctx, rest string) {
	fields := strings.Fields(rest)
	var keyID string
	switch len(fields) {
	case 0:
		keys, err := getStore().ListKeys(ctx.Event.UserID)
		if err != nil {
			replyError(ctx, "读取密钥失败：%v", err)
			return
		}
		if len(keys) == 0 {
			reply(ctx, "你还没有签名密钥。请先发送：签名密钥生成 <算法> [标签]，例如：签名密钥生成 ed25519 日常签名")
			return
		}
		if len(keys) > 1 {
			reply(ctx, "你有多个签名密钥，请指定密钥编号：文件签名 <密钥编号>\n发送「签名密钥列表」查看你的密钥。")
			return
		}
		keyID = keys[0].KeyID
	case 1:
		keyID = core.NormalizeKeyID(fields[0])
	default:
		reply(ctx, "用法：文件签名 [密钥编号]\n请把文件/图片和指令放在同一条消息，或引用刚发送的文件/图片消息发送指令。")
		return
	}

	rec, ok, err := getStore().GetKey(keyID)
	if err != nil {
		replyError(ctx, "读取密钥失败：%v", err)
		return
	}
	if !ok || rec.OwnerUID != ctx.Event.UserID {
		replyError(ctx, "找不到属于你的签名密钥 %s。发送「签名密钥列表」查看自己的密钥。", keyID)
		return
	}
	att, err := pickSingleAttachment(ctx)
	if err != nil {
		replyError(ctx, "%v", err)
		return
	}
	if err := checkContentAttachment(att); err != nil {
		replyError(ctx, "%v", err)
		return
	}
	data, err := downloadAttachment(att)
	if err != nil {
		replyError(ctx, "下载文件/图片失败：%v", err)
		return
	}
	fileName := cleanFileName(att.Filename)
	env, err := core.SignData(rec, fileName, data)
	if err != nil {
		logrus.Warnf("[esign] 签名失败 uid=%d key=%s: %v", ctx.Event.UserID, keyID, err)
		replyError(ctx, "签名失败：%v", err)
		return
	}
	sigRec, err := getStore().SaveEnvelope(ctx.Event.UserID, env)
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
	reply(ctx, fmt.Sprintf("签名成功\n签名编号：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s\n大小：%d 字节\nSHA-256：%s\n\n签名文件见下方附件（%s）。\n验签：附带/引用原文件或图片发送「文件验签 %s」；别人收到的 .sig 可先「签名导入」。",
		sigRec.SigID, algName, env.Algorithm, env.KeyID, core.Fingerprint(pub), fileName, env.FileSize, env.SHA256, sigFileDisplayName(fileName), sigRec.SigID))
	sendFile(ctx, sigFileDisplayName(fileName), sigData)
}

func handleImport(ctx *zero.Ctx) {
	att, err := pickSingleAttachment(ctx)
	if err != nil {
		replyError(ctx, "%v", err)
		return
	}
	if int64(att.Size) > MaxSignatureFileBytes {
		replyError(ctx, "签名文件过大（上限 %d 字节）。", MaxSignatureFileBytes)
		return
	}
	data, err := downloadAttachmentLimit(att, MaxSignatureFileBytes)
	if err != nil {
		replyError(ctx, "下载签名文件失败：%v", err)
		return
	}
	rec, err := getStore().ImportEnvelope(ctx.Event.UserID, data)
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
	reply(ctx, fmt.Sprintf("签名导入成功\n签名编号：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s\n大小：%d 字节\nSHA-256：%s\n\n下一步：在消息中附带或引用要校验的文件/图片，发送「文件验签 %s」。",
		rec.SigID, algName, rec.Algorithm, rec.KeyID, core.Fingerprint(pub), orNone(rec.FileName), rec.FileSize, rec.SHA256, rec.SigID))
}

func handleVerify(ctx *zero.Ctx, rest string) {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		reply(ctx, "用法：文件验签 <签名编号>\n请把要校验的文件/图片和指令放在同一条消息，或引用刚发送的文件/图片消息发送指令。")
		return
	}
	sigID := core.NormalizeSigID(fields[0])
	rec, ok, err := getStore().GetSignature(sigID)
	if err != nil {
		replyError(ctx, "读取签名失败：%v", err)
		return
	}
	if !ok {
		replyError(ctx, "找不到签名编号 %s。如果是别人发来的 .sig 文件，请先附带/引用该文件发送「签名导入」。", sigID)
		return
	}
	att, err := pickSingleAttachment(ctx)
	if err != nil {
		replyError(ctx, "%v", err)
		return
	}
	if err := checkContentAttachment(att); err != nil {
		replyError(ctx, "%v", err)
		return
	}
	data, err := downloadAttachment(att)
	if err != nil {
		replyError(ctx, "下载文件/图片失败：%v", err)
		return
	}
	actualHash, actualSize := core.HashBytes(data)
	verified, contentMatch, err := core.VerifyData(&rec.Envelope, actualHash, actualSize)
	if err != nil {
		replyError(ctx, "验签出错：%v", err)
		return
	}
	alg, _ := core.Lookup(rec.Algorithm)
	algName := rec.Algorithm
	if alg != nil {
		algName = alg.Display
	}
	pub, _ := base64.StdEncoding.DecodeString(rec.PublicKey)
	actualName := cleanFileName(att.Filename)
	if !contentMatch {
		reply(ctx, fmt.Sprintf("验签失败：文件/图片内容与签名不一致。\n签名编号：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s（%d 字节）\n签名时 SHA-256：%s\n本次上传：%s（%d 字节）\n本次 SHA-256：%s\n\n请确认上传的是与签名时完全相同的文件或图片。",
			rec.SigID, algName, rec.Algorithm, rec.KeyID, core.Fingerprint(pub), orNone(rec.FileName), rec.FileSize, rec.SHA256, actualName, actualSize, actualHash))
		return
	}
	if !verified {
		reply(ctx, fmt.Sprintf("验签失败：文件摘要一致，但密码学签名无效（签名文件可能被篡改）。\n签名编号：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n文件：%s\n大小：%d 字节\nSHA-256：%s",
			rec.SigID, algName, rec.Algorithm, rec.KeyID, core.Fingerprint(pub), actualName, actualSize, actualHash))
		return
	}
	reply(ctx, fmt.Sprintf("验签通过 ✅\n签名编号：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s\n本次文件：%s\n大小：%d 字节\nSHA-256：%s\n\n说明：以上签名由随签名信封携带的公钥验证通过；请结合公钥指纹确认签名者身份。",
		rec.SigID, algName, rec.Algorithm, rec.KeyID, core.Fingerprint(pub), orNone(rec.FileName), actualName, actualSize, actualHash))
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
	reply(ctx, fmt.Sprintf("签名详情\n签名编号：%s\n算法：%s（%s）\n密钥编号：%s\n公钥指纹：%s\n原文件：%s\n大小：%d 字节\nSHA-256：%s\n签名长度：%d 字节\n公钥长度：%d 字节\n创建时间：%s",
		rec.SigID, algName, rec.Algorithm, rec.KeyID, core.Fingerprint(pub), orNone(rec.FileName), rec.FileSize, rec.SHA256, len(sig), len(pub), time.Unix(rec.CreatedAt, 0).Format("2006-01-02 15:04:05")))
}

// ---------- 附件与下载 ----------

func pickSingleAttachment(ctx *zero.Ctx) (nb.Attachment, error) {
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
		return nb.Attachment{}, errors.New("没有找到文件/图片附件。请在同一条消息上传文件或图片，或引用包含文件/图片的消息发送指令")
	}
	if len(valid) > 1 {
		return nb.Attachment{}, fmt.Errorf("一次只能处理一个文件/图片（检测到 %d 个附件）", len(valid))
	}
	return valid[0], nil
}

func checkContentAttachment(a nb.Attachment) error {
	ct := strings.ToLower(strings.TrimSpace(a.ContentType))
	if strings.HasPrefix(ct, "voice") || strings.HasPrefix(ct, "audio") || strings.HasPrefix(ct, "video") {
		return errors.New("只支持文件或图片附件（不支持语音/视频）")
	}
	return nil
}

func downloadAttachment(a nb.Attachment) ([]byte, error) {
	return downloadAttachmentLimit(a, MaxDownloadBytes)
}

func downloadAttachmentLimit(a nb.Attachment, limit int64) ([]byte, error) {
	if a.URL == "" {
		return nil, errors.New("附件没有下载地址")
	}
	if int64(a.Size) > limit {
		return nil, fmt.Errorf("文件过大：%d 字节（上限 %d 字节）", a.Size, limit)
	}
	req, err := http.NewRequest(http.MethodGet, a.URL, nil)
	if err != nil {
		return nil, fmt.Errorf("附件地址无效: %w", err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 nanobot-esign")
	resp, err := httpCli.Do(req)
	if err != nil {
		return nil, err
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
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("附件内容为空")
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("文件过大（上限 %d 字节）", limit)
	}
	return data, nil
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
	if len(runes) > 80 {
		name = string(runes[:80])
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
