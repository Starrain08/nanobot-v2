package gameplay_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/FloatTech/NanoBot/v2/plugin/esign"
	"github.com/FloatTech/NanoBot/v2/plugin/esign/core"
)

type esignAttachment struct {
	ContentType string `json:"content_type"`
	Filename    string `json:"filename"`
	URL         string `json:"url"`
	Size        int    `json:"size"`
}

func esignFeedRole(t *testing.T, h *harness, group, user, role, text string, atts []esignAttachment) {
	t.Helper()
	h.n++
	d := map[string]interface{}{
		"id":           fmt.Sprintf("MSG_ES%d", h.n),
		"group_openid": group,
		"timestamp":    "2026-12-30T21:00:00+08:00",
		"message_type": 0,
		"content":      text,
		"author": map[string]interface{}{
			"id": user, "member_openid": user, "username": "签名测试用户", "member_role": role,
		},
	}
	if len(atts) > 0 {
		d["attachments"] = atts
		d["message_type"] = 7
	}
	raw, err := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_ES%d", h.n), "op": 0, "s": h.n,
		"t": "GROUP_MESSAGE_CREATE", "d": d,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bot.Feed(raw); err != nil {
		t.Fatalf("feed esign %q: %v", text, err)
	}
}

// esignFeed 投递一条 GROUP_MESSAGE_CREATE（默认成员角色）。
func esignFeed(t *testing.T, h *harness, group, user, text string, atts []esignAttachment) {
	t.Helper()
	esignFeedRole(t, h, group, user, "member", text, atts)
}

func esignBodyText(body []byte) string {
	var out struct {
		MsgType  int             `json:"msg_type"`
		Content  string          `json:"content"`
		Media    json.RawMessage `json:"media"`
		Markdown struct {
			Content string `json:"content"`
		} `json:"markdown"`
	}
	_ = json.Unmarshal(body, &out)
	switch {
	case out.Content != "":
		return out.Content
	case out.Markdown.Content != "":
		return out.Markdown.Content
	case len(out.Media) > 0:
		return "[media]"
	default:
		return ""
	}
}

func esignCollectUntil(t *testing.T, h *harness, want string, timeout time.Duration) string {
	t.Helper()
	var out []string
	matched := false
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		if matched {
			select {
			case r := <-h.fp.Sent:
				if s := esignBodyText(r.Body); s != "" {
					out = append(out, s)
				}
				continue
			case <-time.After(350 * time.Millisecond):
				return strings.Join(out, "\n---\n")
			}
		}
		select {
		case r := <-h.fp.Sent:
			s := esignBodyText(r.Body)
			if s == "" {
				continue
			}
			out = append(out, s)
			if strings.Contains(s, want) {
				matched = true
			}
		case <-deadline.C:
			t.Fatalf("等待包含 %q 的回复超时，已收到：\n%s", want, strings.Join(out, "\n---\n"))
		}
	}
}

func esignSayWait(t *testing.T, h *harness, group, user, text string, atts []esignAttachment, want string) string {
	t.Helper()
	esignFeed(t, h, group, user, text, atts)
	return esignCollectUntil(t, h, want, 30*time.Second)
}

func esignSayWaitRole(t *testing.T, h *harness, group, user, role, text string, atts []esignAttachment, want string) string {
	t.Helper()
	esignFeedRole(t, h, group, user, role, text, atts)
	return esignCollectUntil(t, h, want, 30*time.Second)
}

func waitTempClean(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		left, _ := filepath.Glob(filepath.Join("data", "esign", "tmp", "sign-*.tmp"))
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("临时缓存未清理：%v", left)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

var (
	keyIDRE = regexp.MustCompile(`K[0-9A-F]{12}`)
	sigIDRE = regexp.MustCompile(`S[0-9A-F]{12}`)
)

func mustExtSignature(t *testing.T, algID, fileName, mediaType string, data []byte, now int64) (*core.Envelope, string) {
	t.Helper()
	return mustExtSignatureRange(t, algID, "KABCDEF012345", fileName, mediaType, data, now, now+3600)
}

func mustExtSignatureRange(t *testing.T, algID, keyID, fileName, mediaType string, data []byte, issuedAt, expiresAt int64) (*core.Envelope, string) {
	t.Helper()
	alg, _ := core.Lookup(algID)
	pub, priv, err := alg.KeyGen()
	if err != nil {
		t.Fatal(err)
	}
	key := &core.KeyRecord{
		KeyID: keyID, OwnerUID: 999999, Algorithm: alg.ID,
		PublicKey: base64.StdEncoding.EncodeToString(pub), PrivateKey: base64.StdEncoding.EncodeToString(priv),
	}
	digest, size, err := core.HashBytesWithAlg(data, core.HashSHA256)
	if err != nil {
		t.Fatal(err)
	}
	nonce, _ := core.RandomNonce()
	env, err := core.SignArtifact(core.SignParams{
		Key: key, Mode: core.ModeHash, Prehash: core.PrehashLegacy, HashAlg: core.HashSHA256,
		FileName: fileName, ContentType: mediaType, FileSize: size, Digest: digest,
		IssuedAt: issuedAt, ExpiresAt: expiresAt, Nonce: nonce,
	})
	if err != nil {
		t.Fatal(err)
	}
	return env, core.Fingerprint(pub)
}

func TestEsignClassicalPQImportVerifyFlow(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_" + suffix
	user := "U_ESIGN_" + suffix

	photo := []byte("\x89PNG\r\n\x1a\nfake-image-payload-ed25519")
	tampered := append([]byte(nil), photo...)
	tampered[len(tampered)-1] ^= 0x01
	external := []byte("external file signed elsewhere: hello esign")
	externalBad := append([]byte(nil), external...)
	externalBad[0] ^= 0x20

	now := time.Now().Unix()
	extEnv, extFP := mustExtSignature(t, "ml-dsa-65", "external.txt", "file", external, now)
	extSigJSON, err := core.MarshalEnvelope(extEnv)
	if err != nil {
		t.Fatal(err)
	}
	extSigBytes, _ := base64.StdEncoding.DecodeString(extEnv.Signature)
	extSigID := core.SigIDFromSignature(extSigBytes)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/photo.png":
			_, _ = w.Write(photo)
		case "/tampered.png":
			_, _ = w.Write(tampered)
		case "/external.txt":
			_, _ = w.Write(external)
		case "/external-bad.txt":
			_, _ = w.Write(externalBad)
		case "/external.sig":
			_, _ = w.Write(extSigJSON)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	photoAtt := []esignAttachment{{ContentType: "image/png", Filename: "photo.png", URL: srv.URL + "/photo.png", Size: len(photo)}}
	tamperedAtt := []esignAttachment{{ContentType: "image/png", Filename: "photo.png", URL: srv.URL + "/tampered.png", Size: len(tampered)}}
	renamedAtt := []esignAttachment{{ContentType: "image/png", Filename: "renamed.png", URL: srv.URL + "/photo.png", Size: len(photo)}}
	externalAtt := []esignAttachment{{ContentType: "file", Filename: "external.txt", URL: srv.URL + "/external.txt", Size: len(external)}}
	externalBadAtt := []esignAttachment{{ContentType: "file", Filename: "external.txt", URL: srv.URL + "/external-bad.txt", Size: len(externalBad)}}
	sigAtt := []esignAttachment{{ContentType: "file", Filename: "external.sig", URL: srv.URL + "/external.sig", Size: len(extSigJSON)}}

	// 1) 算法列表与默认设置
	got := esignSayWait(t, h, group, user, "签名算法", nil, "## 签名算法")
	for _, want := range []string{"ed25519", "ecdsa-p256", "rsa-pss-3072", "ml-dsa-65", "slh-dsa-sha2-128s"} {
		if !strings.Contains(strings.ToLower(got), want) {
			t.Fatalf("算法列表缺少 %s: %q", want, got)
		}
	}
	got = esignSayWait(t, h, group, user, "签名设置", nil, "当前签名设置")
	if !strings.Contains(got, "SHA-256") || !strings.Contains(got, "legacy") || !strings.Contains(got, "严格") || !strings.Contains(got, "开启") || !strings.Contains(got, "86400") {
		t.Fatalf("default settings unexpected: %q", got)
	}

	// 2) 生成 Ed25519 密钥
	got = esignSayWait(t, h, group, user, "签名密钥生成 ed25519 日常照片", nil, "签名密钥已生成")
	if !strings.Contains(got, "[media]") {
		t.Fatalf("keygen reply missing public key file: %q", got)
	}
	keyID := keyIDRE.FindString(got)
	if keyID == "" {
		t.Fatalf("keygen reply missing key id: %q", got)
	}

	// 3) v2 流式哈希签名（后台任务，带元数据/时间/nonce）
	esignFeed(t, h, group, user, "文件签名 "+keyID, photoAtt)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	for _, want := range []string{"已受理签名任务", "流式哈希", "SHA-256", "元数据清单", "签名成功", "[media]", "签发时间", "过期时间", "Nonce"} {
		if !strings.Contains(got, want) {
			t.Fatalf("sign hash reply missing %q: %q", want, got)
		}
	}
	sigID := sigIDRE.FindString(got)
	if sigID == "" {
		t.Fatalf("sign reply missing sig id: %q", got)
	}

	// 4) 原图验签通过
	esignFeed(t, h, group, user, "文件验签 "+sigID, photoAtt)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	for _, want := range []string{"ed25519", sigID, "流式哈希", "SHA-256", "临时缓存已删除", "重放保护：本次验签成功已记录"} {
		if !strings.Contains(got, want) {
			t.Fatalf("verify valid missing %q: %q", want, got)
		}
	}
	// 同一签名第二次成功验签应被重放保护拒绝
	esignFeed(t, h, group, user, "文件验签 "+sigID, photoAtt)
	got = esignCollectUntil(t, h, "重放保护", 30*time.Second)
	if !strings.Contains(got, "已被使用过") {
		t.Fatalf("replay should be rejected: %q", got)
	}
	// 同长度改一字节，验签失败（内容不一致）
	esignFeed(t, h, group, user, "文件验签 "+sigID, tamperedAtt)
	got = esignCollectUntil(t, h, "验签失败", 30*time.Second)
	if !strings.Contains(got, "不一致") {
		t.Fatalf("verify tampered should report content mismatch: %q", got)
	}
	// 不存在的签名编号
	got = esignSayWait(t, h, group, user, "文件验签 S000000000000", photoAtt, "找不到签名编号")
	if !strings.Contains(got, "找不到签名编号") {
		t.Fatalf("missing sig id message unexpected: %q", got)
	}

	// 5) 后量子 ML-DSA-65：生成密钥 → 签名 → 验签；再测试改名元数据不匹配
	got = esignSayWait(t, h, group, user, "签名密钥生成 ml-dsa-65 后量子", nil, "签名密钥已生成")
	if !strings.Contains(got, "ML-DSA-65") {
		t.Fatalf("PQ keygen unexpected: %q", got)
	}
	got = esignSayWait(t, h, group, user, "文件签名", photoAtt, "多个签名密钥")
	if !strings.Contains(got, "多个签名密钥") {
		t.Fatalf("multiple keys without id should prompt: %q", got)
	}
	listText := esignSayWait(t, h, group, user, "签名密钥列表", nil, "你的签名密钥")
	pqKeyID := ""
	lines := strings.Split(listText, "\n")
	for i := 0; i < len(lines)-1; i++ {
		if id := keyIDRE.FindString(lines[i]); id != "" && strings.Contains(lines[i+1], "ML-DSA-65") {
			pqKeyID = id
			break
		}
	}
	if pqKeyID == "" {
		t.Fatalf("cannot find ML-DSA key id in list: %q", listText)
	}
	esignFeed(t, h, group, user, "文件签名 "+pqKeyID, photoAtt)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	if !strings.Contains(got, "ML-DSA-65") || !strings.Contains(got, "流式哈希") {
		t.Fatalf("PQ sign failed: %q", got)
	}
	pqSigID := sigIDRE.FindString(got)
	if pqSigID == "" || pqSigID == sigID {
		t.Fatalf("PQ sig id missing/duplicated: %q", got)
	}
	esignFeed(t, h, group, user, "文件验签 "+pqSigID, photoAtt)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "ML-DSA-65") {
		t.Fatalf("PQ verify valid failed: %q", got)
	}
	// 同内容但改名：元数据签名不匹配
	esignFeed(t, h, group, user, "文件验签 "+pqSigID, renamedAtt)
	got = esignCollectUntil(t, h, "元数据", 30*time.Second)
	if !strings.Contains(got, "文件名/媒体类型") || !strings.Contains(got, "photo.png") || !strings.Contains(got, "renamed.png") {
		t.Fatalf("metadata mismatch detail unexpected: %q", got)
	}

	// 6) 整文件模式（ML-DSA-65 pure + 元数据清单签名）
	esignFeed(t, h, group, user, "整文件签名 "+pqKeyID, photoAtt)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	if !strings.Contains(got, "签名模式：整文件签名（file）") || !strings.Contains(got, "ML-DSA-65") {
		t.Fatalf("whole-file sign failed: %q", got)
	}
	wholeSigID := sigIDRE.FindString(got)
	if wholeSigID == "" {
		t.Fatalf("whole-file sig id missing: %q", got)
	}
	esignFeed(t, h, group, user, "文件验签 "+wholeSigID, photoAtt)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "整文件签名（file）") {
		t.Fatalf("whole-file verify valid failed: %q", got)
	}
	esignFeed(t, h, group, user, "文件验签 "+wholeSigID, tamperedAtt)
	got = esignCollectUntil(t, h, "验签失败", 30*time.Second)
	if !strings.Contains(got, "不一致") || !strings.Contains(got, "整文件签名（file）") {
		t.Fatalf("whole-file verify tampered should fail: %q", got)
	}
	// 改信封里的文件名但保留签名：元数据签名无效
	esignFeed(t, h, group, user, "文件验签 "+wholeSigID, renamedAtt)
	got = esignCollectUntil(t, h, "验签失败", 30*time.Second)

	// 7) 导入外部 .sig（v2）并验证：默认严格信任策略下先失败，信任指纹后通过
	got = esignSayWait(t, h, group, user, "签名导入", sigAtt, "签名导入成功")
	if !strings.Contains(got, extSigID) || !strings.Contains(got, extFP) || !strings.Contains(got, "v2") {
		t.Fatalf("import external signature unexpected: %q", got)
	}
	esignFeed(t, h, group, user, "文件验签 "+extSigID, externalAtt)
	got = esignCollectUntil(t, h, "尚未被信任", 30*time.Second)
	if !strings.Contains(got, extFP) || !strings.Contains(got, "签名设置 信任指纹 "+extFP) {
		t.Fatalf("untrusted key guidance unexpected: %q", got)
	}
	got = esignSayWait(t, h, group, user, "签名设置 信任指纹 "+extFP+" KABCDEF012345", nil, "已信任公钥指纹")
	if !strings.Contains(got, extFP) {
		t.Fatalf("trust fingerprint failed: %q", got)
	}
	esignFeed(t, h, group, user, "文件验签 "+extSigID, externalAtt)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "ML-DSA-65") {
		t.Fatalf("verify imported valid failed: %q", got)
	}
	esignFeed(t, h, group, user, "文件验签 "+extSigID, externalBadAtt)
	got = esignCollectUntil(t, h, "验签失败", 30*time.Second)
	if !strings.Contains(got, "不一致") {
		t.Fatalf("verify imported tampered should fail: %q", got)
	}

	// 8) 删除密钥后旧签名无法“再次成功验签”（重放保护），但未使用过的新签名仍可验签
	esignFeed(t, h, group, user, "文件签名 "+keyID, photoAtt)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	sigID2 := sigIDRE.FindString(got)
	if sigID2 == "" || sigID2 == sigID {
		t.Fatalf("second signature id unexpected: %q", got)
	}
	got = esignSayWait(t, h, group, user, "签名密钥删除 "+keyID, nil, "已删除签名密钥")
	esignFeed(t, h, group, user, "文件签名 "+keyID, photoAtt)
	got = esignCollectUntil(t, h, "找不到属于你的签名密钥", 30*time.Second)
	esignFeed(t, h, group, user, "文件验签 "+sigID2, photoAtt)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "验签通过") {
		t.Fatalf("unused signature should still verify after key deletion: %q", got)
	}
	esignFeed(t, h, group, user, "文件验签 "+sigID, photoAtt)
	got = esignCollectUntil(t, h, "重放保护", 30*time.Second)
	if !strings.Contains(got, "已被使用过") {
		t.Fatalf("replayed old signature should fail: %q", got)
	}
}

func TestEsignMultiAttachmentPromptAndTempCleanup(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_MULTI_" + suffix
	user := "U_ESIGN_MULTI_" + suffix

	aBytes := []byte("attachment-one: first file bytes")
	bBytes := []byte("attachment-two: second file bytes different")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a.txt":
			_, _ = w.Write(aBytes)
		case "/b.txt":
			_, _ = w.Write(bBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	atts := []esignAttachment{
		{ContentType: "file", Filename: "a.txt", URL: srv.URL + "/a.txt", Size: len(aBytes)},
		{ContentType: "image/png", Filename: "b.png", URL: srv.URL + "/b.txt", Size: len(bBytes)},
	}

	got := esignSayWait(t, h, group, user, "签名密钥生成 ed25519 多附件测试", nil, "签名密钥已生成")
	keyID := keyIDRE.FindString(got)
	if keyID == "" {
		t.Fatalf("no key id: %q", got)
	}
	got = esignSayWait(t, h, group, user, "文件签名 "+keyID, atts, "请指定附件序号")
	if !strings.Contains(got, "a.txt") || !strings.Contains(got, "b.png") || !strings.Contains(got, "文件签名 "+keyID+" <序号>") {
		t.Fatalf("multi-attachment prompt unexpected: %q", got)
	}
	got = esignSayWait(t, h, group, user, "文件签名 "+keyID+" 3", atts, "超出范围")
	if !strings.Contains(got, "a.txt") || !strings.Contains(got, "b.png") {
		t.Fatalf("out of range prompt unexpected: %q", got)
	}
	esignFeed(t, h, group, user, "文件签名 "+keyID+" 2", atts)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	sigID := sigIDRE.FindString(got)
	if sigID == "" {
		t.Fatalf("multi sign missing sig id: %q", got)
	}
	got = esignSayWait(t, h, group, user, "文件验签 "+sigID, atts, "请指定附件序号")
	if !strings.Contains(got, "a.txt") || !strings.Contains(got, "b.png") || !strings.Contains(got, "文件验签 "+sigID+" <序号>") {
		t.Fatalf("multi verify prompt unexpected: %q", got)
	}
	esignFeed(t, h, group, user, "文件验签 "+sigID+" 2", atts)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	waitTempClean(t)
	// 序号 1 对应另一文件 → 内容不一致失败（不占用该签名的重放记录）
	esignFeed(t, h, group, user, "文件验签 "+sigID+" 1", atts)
	got = esignCollectUntil(t, h, "验签失败", 30*time.Second)
	if !strings.Contains(got, "不一致") {
		t.Fatalf("wrong attachment should mismatch: %q", got)
	}
	waitTempClean(t)
	// 整文件签名 + 序号 + 模式参数
	esignFeed(t, h, group, user, "文件签名 "+keyID+" 1 整文件", atts)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	if !strings.Contains(got, "整文件签名（file）") {
		t.Fatalf("whole-file multi sign unexpected: %q", got)
	}
	waitTempClean(t)
	// 语音/视频拒绝签名
	voiceAtt := []esignAttachment{{ContentType: "voice", Filename: "v.amr", URL: srv.URL + "/a.txt", Size: len(aBytes)}}
	got = esignSayWait(t, h, group, user, "文件签名 "+keyID, voiceAtt, "语音/视频暂不进行签名处理")
	if !strings.Contains(got, "只支持文件或图片附件") {
		t.Fatalf("voice should be rejected: %q", got)
	}
}

func TestEsignConcurrencyProtection(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_SLOW_" + suffix
	user := "U_ESIGN_SLOW_" + suffix

	payload := []byte("slow attachment for concurrency test")
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow.png" {
			once.Do(func() { close(started) })
			<-release
			_, _ = w.Write(payload)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	slowAtt := []esignAttachment{{ContentType: "image/png", Filename: "slow.png", URL: srv.URL + "/slow.png", Size: len(payload)}}

	got := esignSayWait(t, h, group, user, "签名密钥生成 ed25519 并发测试", nil, "签名密钥已生成")
	keyID := keyIDRE.FindString(got)
	if keyID == "" {
		t.Fatalf("no key id: %q", got)
	}
	esignFeed(t, h, group, user, "文件签名 "+keyID, slowAtt)
	got = esignCollectUntil(t, h, "已受理签名任务", 10*time.Second)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("后台下载未开始")
	}
	got = esignSayWait(t, h, group, user, "文件签名 "+keyID, slowAtt, "已有签名/验签任务正在处理中")
	if !strings.Contains(got, "已有签名/验签任务正在处理中") {
		t.Fatalf("same-user concurrency should be rejected: %q", got)
	}
	close(release)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	waitTempClean(t)
}

// 设置命令、SHA-384/512、标准 prehash（HashML-DSA/HashSLH-DSA）、TOFU 信任、过期签名。
func TestEsignSettingsTrustReplayAndPrehash(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_SET_" + suffix
	admin := "U_ESIGN_ADMIN_" + suffix
	member := "U_ESIGN_MEMBER_" + suffix

	data := []byte("settings test payload for hash512/prehash/expiry")
	var extSigData, expiredSigData []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/data.bin":
			_, _ = w.Write(data)
		case "/ext.sig":
			_, _ = w.Write(extSigData)
		case "/expired.sig":
			_, _ = w.Write(expiredSigData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	att := []esignAttachment{{ContentType: "file", Filename: "data.bin", URL: srv.URL + "/data.bin", Size: len(data)}}

	// 普通成员无权修改作用域安全设置
	got := esignSayWait(t, h, group, member, "签名设置 哈希算法 SHA-512", nil, "只有群管理员")
	// 管理员设置摘要算法与标准 prehash
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 哈希算法 SHA-512", nil, "签名设置已更新")
	if !strings.Contains(got, "SHA-512") {
		t.Fatalf("hash setting reply unexpected: %q", got)
	}
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 prehash 标准", nil, "签名设置已更新")
	if !strings.Contains(got, "standard") || !strings.Contains(got, "标准") {
		t.Fatalf("prehash setting reply unexpected: %q", got)
	}
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 有效期 30m", nil, "签名设置已更新")
	if !strings.Contains(got, "1800") {
		t.Fatalf("ttl setting reply unexpected: %q", got)
	}

	// 生成 ML-DSA-65 密钥并在标准 prehash + SHA-512 下签名/验签
	got = esignSayWait(t, h, group, admin, "签名密钥生成 ml-dsa-65 标准prehash", nil, "签名密钥已生成")
	keyID := keyIDRE.FindString(got)
	if keyID == "" {
		t.Fatalf("no key id: %q", got)
	}
	esignFeedRole(t, h, group, admin, "admin", "文件签名 "+keyID, att)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	for _, want := range []string{"SHA-512", "标准 prehash", "HashML-DSA", "ML-DSA-65"} {
		if !strings.Contains(got, want) {
			t.Fatalf("standard prehash sign missing %q: %q", want, got)
		}
	}
	stdSigID := sigIDRE.FindString(got)
	if stdSigID == "" {
		t.Fatalf("standard prehash sign missing sig id: %q", got)
	}
	esignFeedRole(t, h, group, admin, "admin", "文件验签 "+stdSigID, att)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "标准 prehash") || !strings.Contains(got, "SHA-512") {
		t.Fatalf("standard prehash verify reply unexpected: %q", got)
	}
	// 同一签名再次验签：重放保护
	esignFeedRole(t, h, group, admin, "admin", "文件验签 "+stdSigID, att)
	got = esignCollectUntil(t, h, "重放保护", 30*time.Second)
	// 管理员关闭重放保护后同一签名可再次验签
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 重放保护 关闭", nil, "签名设置已更新")
	if !strings.Contains(got, "关闭") {
		t.Fatalf("replay off reply unexpected: %q", got)
	}
	esignFeedRole(t, h, group, admin, "admin", "文件验签 "+stdSigID, att)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)

	// SHA-384 + 标准 HashSLH-DSA
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 哈希算法 SHA-384", nil, "签名设置已更新")
	got = esignSayWait(t, h, group, admin, "签名密钥生成 slh-dsa-sha2-128f 哈希签名", nil, "签名密钥已生成")
	slhKeyID := keyIDRE.FindString(got)
	if slhKeyID == "" {
		t.Fatalf("slh keygen missing key id: %q", got)
	}
	esignFeedRole(t, h, group, admin, "admin", "文件签名 "+slhKeyID, att)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	for _, want := range []string{"SHA-384", "标准 prehash", "HashSLH-DSA", "SLH-DSA-SHA2-128f"} {
		if !strings.Contains(got, want) {
			t.Fatalf("HashSLH-DSA sign missing %q: %q", want, got)
		}
	}
	slhSigID := sigIDRE.FindString(got)
	esignFeedRole(t, h, group, admin, "admin", "文件验签 "+slhSigID, att)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "HashSLH-DSA") || !strings.Contains(got, "SHA-384") {
		t.Fatalf("HashSLH-DSA verify reply unexpected: %q", got)
	}

	// 密钥信任策略：成员设置 TOFU 后，外部密钥首次验签自动信任
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 密钥信任 首次信任", nil, "签名设置已更新")
	if !strings.Contains(got, "首次信任") {
		t.Fatalf("tofu setting unexpected: %q", got)
	}
	now := time.Now().Unix()
	extEnv, extFP := mustExtSignature(t, "ed25519", "data.bin", "file", data, now)
	extSigData, _ = core.MarshalEnvelope(extEnv)
	extSigBytes, _ := base64.StdEncoding.DecodeString(extEnv.Signature)
	extID := core.SigIDFromSignature(extSigBytes)
	extAtt := []esignAttachment{{ContentType: "file", Filename: "ext.sig", URL: srv.URL + "/ext.sig", Size: len(extSigData)}}
	// 成员（非管理员）也可以导入外部签名并维护自己的信任列表
	got = esignSayWait(t, h, group, member, "签名导入", extAtt, "签名导入成功")
	if !strings.Contains(got, extID) || !strings.Contains(got, extFP) {
		t.Fatalf("member import external signature unexpected: %q", got)
	}
	esignFeed(t, h, group, member, "文件验签 "+extID, att)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "首次使用，已自动记录该公钥指纹") || !strings.Contains(got, "首次信任") {
		t.Fatalf("TOFU first verification should record trust: %q", got)
	}
	// 再次验签（当前 replay 已关闭）应已信任，无需再次 TOFU
	esignFeed(t, h, group, member, "文件验签 "+extID, att)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if strings.Contains(got, "首次使用，已自动记录") {
		t.Fatalf("trusted key should not be TOFU again: %q", got)
	}
	got = esignSayWait(t, h, group, member, "签名设置 信任列表", nil, "你的个人信任公钥")
	if !strings.Contains(got, extFP) {
		t.Fatalf("TOFU fingerprint not found in trust list: %q", got)
	}

	// 已过期签名：宽松信任策略下也必须因过期被拒绝
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 密钥信任 宽松", nil, "签名设置已更新")
	alg, _ := core.Lookup("ed25519")
	pub, priv, err := alg.KeyGen()
	if err != nil {
		t.Fatal(err)
	}
	expKey := &core.KeyRecord{KeyID: "K111111111111", OwnerUID: 999, Algorithm: "ed25519",
		PublicKey: base64.StdEncoding.EncodeToString(pub), PrivateKey: base64.StdEncoding.EncodeToString(priv)}
	digest, size, _ := core.HashBytesWithAlg(data, core.HashSHA256)
	expEnv, err := core.SignArtifact(core.SignParams{
		Key: expKey, Mode: core.ModeHash, Prehash: core.PrehashLegacy, HashAlg: core.HashSHA256,
		FileName: "data.bin", ContentType: "file", FileSize: size, Digest: digest,
		IssuedAt: now - 7200, ExpiresAt: now - 3600, Nonce: "0123456789abcdef0123456789abcdef",
	})
	if err != nil {
		t.Fatalf("build expired envelope: %v", err)
	}
	expiredSigData, _ = core.MarshalEnvelope(expEnv)
	expBytes, _ := base64.StdEncoding.DecodeString(expEnv.Signature)
	expID := core.SigIDFromSignature(expBytes)
	expAtt := []esignAttachment{{ContentType: "file", Filename: "expired.sig", URL: srv.URL + "/expired.sig", Size: len(expiredSigData)}}
	got = esignSayWait(t, h, group, member, "签名导入", expAtt, "签名导入成功")
	if !strings.Contains(got, expID) {
		t.Fatalf("expired sig import unexpected: %q", got)
	}
	esignFeed(t, h, group, member, "文件验签 "+expID, att)
	got = esignCollectUntil(t, h, "已过期", 30*time.Second)
	if !strings.Contains(got, "已过期") {
		t.Fatalf("expired signature should be rejected: %q", got)
	}
}

// 外部兼容设置：兼容模式下公钥为标准 SPKI PEM、.sig 为标准原始二进制签名；
// 独立模式恢复插件 JSON 信封/JSON 公钥。
func TestEsignExternalCompatibleSetting(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_EXT_" + suffix
	admin := "U_ESIGN_EXT_" + suffix
	data := []byte("external compatible e2e payload")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/doc.bin" {
			_, _ = w.Write(data)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	att := []esignAttachment{{ContentType: "file", Filename: "doc.bin", URL: srv.URL + "/doc.bin", Size: len(data)}}

	// 成员不能修改
	got := esignSayWaitRole(t, h, group, admin, "member", "签名设置 外部兼容 兼容", nil, "只有群管理员")
	// 管理员切到兼容
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 外部兼容 兼容", nil, "签名设置已更新")
	if !strings.Contains(got, "兼容") || !strings.Contains(got, "外部兼容") {
		t.Fatalf("compat setting reply unexpected: %q", got)
	}
	got = esignSayWait(t, h, group, admin, "签名设置", nil, "当前签名设置")
	if !strings.Contains(got, "外部兼容") || !strings.Contains(got, "兼容（compatible）") {
		t.Fatalf("settings view missing compat: %q", got)
	}
	// 生成密钥：公钥附件应为 SPKI PEM
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名密钥生成 ed25519 外部兼容", nil, "签名密钥已生成")
	if !strings.Contains(got, "标准 SPKI PEM 公钥") || !strings.Contains(got, "[media]") {
		t.Fatalf("compatible keygen should mention PEM and attach pub: %q", got)
	}
	keyID := keyIDRE.FindString(got)
	if keyID == "" {
		t.Fatalf("no key id: %q", got)
	}
	// 兼容模式签名：.sig 为原始二进制签名
	esignFeedRole(t, h, group, admin, "admin", "文件签名 "+keyID, att)
	got = esignCollectUntil(t, h, "签名成功（外部兼容）", 30*time.Second)
	for _, want := range []string{"外部兼容签名（external）", "标准原始二进制 detached 签名", "SPKI PEM", "[media]", "Ed25519/ML-DSA/SLH-DSA 为原始文件字节的 pure 签名"} {
		if !strings.Contains(got, want) {
			t.Fatalf("compatible sign reply missing %q: %q", want, got)
		}
	}
	sigID := sigIDRE.FindString(got)
	if sigID == "" {
		t.Fatalf("compat sign missing sig id: %q", got)
	}
	// 插件仍可按签名编号验签（服务端保存的元数据/信任/时间/重放检查继续生效）
	esignFeedRole(t, h, group, admin, "admin", "文件验签 "+sigID, att)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "外部兼容签名（external）") {
		t.Fatalf("plugin verify external envelope unexpected: %q", got)
	}
	// 导出公钥：兼容模式下为 PEM
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名公钥 "+keyID, nil, "公钥导出")
	if !strings.Contains(got, "标准 SPKI PEM 公钥") {
		t.Fatalf("compatible public key export should be PEM: %q", got)
	}
	// 切回独立模式：公钥导出回到插件 JSON 格式
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 外部兼容 独立", nil, "签名设置已更新")
	if !strings.Contains(got, "独立") || !strings.Contains(got, "外部兼容") {
		t.Fatalf("independent setting reply unexpected: %q", got)
	}
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名公钥 "+keyID, nil, "公钥导出")
	if !strings.Contains(got, "插件独立格式公钥 JSON") {
		t.Fatalf("independent public key export should be JSON: %q", got)
	}
	// 独立模式签名：.sig 恢复插件 JSON 信封
	esignFeedRole(t, h, group, admin, "admin", "文件签名 "+keyID, att)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	if !strings.Contains(got, "流式哈希签名（hash）") || strings.Contains(got, "签名成功（外部兼容）") {
		t.Fatalf("independent sign after switch unexpected: %q", got)
	}
}

// 签名帮助应返回精简的原生 Markdown（msg_type=2）：常用指令 + 说明，
// 设置指令移到回调按钮；按钮必须是 action.type=1 的回调按钮。
func TestEsignHelpUsesMarkdownCommandInputs(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_HELP_" + suffix
	user := "U_ESIGN_HELP_" + suffix
	esignFeed(t, h, group, user, "签名帮助", nil)
	var rBody []byte
	select {
	case r := <-h.fp.Sent:
		rBody = r.Body
	case <-time.After(10 * time.Second):
		t.Fatal("签名帮助没有回复")
	}
	var out struct {
		MsgType  int    `json:"msg_type"`
		Content  string `json:"content"`
		Markdown struct {
			Content string `json:"content"`
		} `json:"markdown"`
		Keyboard struct {
			Content struct {
				Rows []struct {
					Buttons []struct {
						RenderData struct {
							Label string `json:"label"`
						} `json:"render_data"`
						Action struct {
							Type       int    `json:"type"`
							Data       string `json:"data"`
							Permission struct {
								Type           int      `json:"type"`
								SpecifyUserIDs []string `json:"specify_user_ids"`
							} `json:"permission"`
						} `json:"action"`
					} `json:"buttons"`
				} `json:"rows"`
			} `json:"content"`
		} `json:"keyboard"`
	}
	if err := json.Unmarshal(rBody, &out); err != nil {
		t.Fatal(err)
	}
	if out.MsgType != 2 {
		t.Fatalf("签名帮助应以 markdown 消息(msg_type=2)发送，实际 msg_type=%d body=%s", out.MsgType, string(rBody))
	}
	if out.Content != "" {
		t.Fatalf("markdown 消息的 content 必须为空: %q", out.Content)
	}
	md := out.Markdown.Content
	for _, want := range []string{"# 文件签名帮助", "## 常用指令", "## 说明", "> 1. <qqbot-cmd-input ", `reference="false"`, "签名设置"} {
		if !strings.Contains(md, want) {
			t.Fatalf("签名帮助 markdown 缺少 %q:\n%s", want, md)
		}
	}
	// 设置指令列表不再塞在帮助正文里，避免回复过长。
	if strings.Contains(md, "## 设置指令") || strings.Contains(md, "签名设置 哈希算法 SHA-256") || strings.Contains(md, "签名设置 外部兼容 ") {
		t.Fatalf("帮助正文不应再包含设置指令块: %q", md)
	}
	tagRE := regexp.MustCompile(`<qqbot-cmd-input text="([^"]+)" show="([^"]+)" reference="false" />`)
	tags := tagRE.FindAllStringSubmatch(md, -1)
	if len(tags) < 9 || len(tags) > 16 {
		t.Fatalf("签名帮助应精简为常用指令标签（9~16 个），实际 %d\n%s", len(tags), md)
	}
	showSeen := false
	for _, m := range tags {
		text, err1 := url.QueryUnescape(m[1])
		show, err2 := url.QueryUnescape(m[2])
		if err1 != nil || err2 != nil || text == "" || show == "" {
			t.Fatalf("指令标签 urlencode 非法: %v %v %q", err1, err2, m)
		}
		if len([]rune(text)) > 100 || len([]rune(show)) > 100 {
			t.Fatalf("指令标签超出平台 100 字符限制: text=%q show=%q", text, show)
		}
		if strings.Contains(show, "签名设置 哈希算法") {
			t.Fatalf("帮助正文不应含设置指令标签: %q", show)
		}
		if strings.Contains(show, "文件签名") {
			showSeen = true
		}
	}
	if !showSeen {
		t.Fatalf("未找到文件签名指令标签: %q", md)
	}
	if len(out.Keyboard.Content.Rows) == 0 {
		t.Fatal("群聊签名帮助应附带快捷按钮键盘")
	}
	labels := map[string]bool{}
	for _, row := range out.Keyboard.Content.Rows {
		for _, btn := range row.Buttons {
			labels[btn.RenderData.Label] = true
			if btn.Action.Type != 1 {
				t.Fatalf("按钮 %q 应为回调按钮 action.type=1，实际 %d", btn.RenderData.Label, btn.Action.Type)
			}
			if !strings.HasPrefix(btn.Action.Data, "esign:") || !strings.HasSuffix(btn.Action.Data, ":"+fmt.Sprint(h.uid(user))) {
				t.Fatalf("按钮 %q 回调数据应以 esign: 开头并绑定触发者 UID: %q", btn.RenderData.Label, btn.Action.Data)
			}
			if btn.Action.Permission.Type != 0 || len(btn.Action.Permission.SpecifyUserIDs) != 1 || btn.Action.Permission.SpecifyUserIDs[0] != user {
				t.Fatalf("按钮 %q 应仅允许触发者 %q 点击，实际 permission=%+v", btn.RenderData.Label, user, btn.Action.Permission)
			}
		}
	}
	for _, label := range []string{"签名设置", "签名算法", "签名帮助"} {
		if !labels[label] {
			t.Fatalf("键盘缺少回调按钮 %q（已有 %v）", label, labels)
		}
	}
	if len(labels) != 3 {
		t.Fatalf("帮助按钮应只保留 3 个只读信息按钮，实际 %v", labels)
	}
	// 其他指令仍正常响应。
	esignFeed(t, h, group, user, "签名算法", nil)
	got := esignCollectUntil(t, h, "## 签名算法", 10*time.Second)
	if !strings.Contains(got, "> - <qqbot-cmd-input ") || !strings.Contains(got, "Edwards25519 曲线签名") || strings.Contains(got, "```") {
		t.Fatalf("签名算法 reply unexpected: %q", got)
	}
}

func esignClickButton(t *testing.T, h *harness, group, user, data, want string) string {
	t.Helper()
	// 新按钮 data 形如 esign:<action>:<ownerUID>；旧测试传入 action 时自动补上点击者 UID。
	if strings.HasPrefix(data, "esign:") && strings.Count(data, ":") == 1 {
		data = fmt.Sprintf("%s:%d", data, h.uid(user))
	}
	h.n++
	raw, err := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_ESCB%d", h.n), "op": 0, "s": h.n, "t": "INTERACTION_CREATE",
		"d": map[string]interface{}{
			"id": fmt.Sprintf("INT_ESCB%d", h.n), "type": 11, "scene": "group", "chat_type": 1,
			"group_openid": group, "group_member_openid": user,
			"timestamp": "2026-12-30T21:00:00+08:00",
			"data": map[string]interface{}{
				"type": 11,
				"resolved": map[string]interface{}{
					"button_data": data, "button_id": data,
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bot.Feed(raw); err != nil {
		t.Fatalf("feed interaction %s: %v", data, err)
	}
	// 回调必须被回应 code=0，否则客户端会一直转圈。
	select {
	case rec := <-h.fp.Acked:
		var ack struct {
			Code int `json:"code"`
		}
		_ = json.Unmarshal(rec.Body, &ack)
		if ack.Code != 0 {
			t.Fatalf("interaction ack code=%d want 0 body=%s", ack.Code, string(rec.Body))
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("按钮回调 %s 未收到 interaction ACK", data)
	}
	return esignCollectUntil(t, h, want, 10*time.Second)
}

// 帮助/算法/设置：按钮回调直接返回精简 Markdown；算法与设置使用与「常用指令」
// 相同的块引用列表 + qqbot-cmd-input 形式，不再使用 fenced text 代码块。
func TestEsignHelpCallbackButtonsAndCodeBlocks(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_CB_" + suffix
	user := "U_ESIGN_CB_" + suffix

	got := esignClickButton(t, h, group, user, "esign:settings", "## 签名设置")
	for _, want := range []string{"## 签名设置", "### 当前签名设置", "> - 哈希算法：SHA-256（sha256）", "> - Prehash：兼容（legacy）", "> - 密钥信任：严格（strict）", "> - 重放保护：开启（strict）", "> - 有效期：86400 秒", "> - 外部兼容：独立（independent）", "### 修改设置", "### 个人信任列表", "> 1. <qqbot-cmd-input "} {
		if !strings.Contains(got, want) {
			t.Fatalf("设置回复缺少 %q: %q", want, got)
		}
	}
	if strings.Contains(got, "```") {
		t.Fatalf("设置回复不应再使用 fenced text 代码块: %q", got)
	}
	setTags := decodeCmdTags(t, got)
	for _, wantShow := range []string{"签名设置 哈希算法 SHA-256|SHA-384|SHA-512", "签名设置 prehash 兼容|标准", "签名设置 密钥信任 严格|首次信任|宽松", "签名设置 重放保护 开启|关闭", "签名设置 外部兼容 独立|兼容", "签名设置 有效期 24h|无限", "签名设置 信任指纹 <指纹> [密钥编号]", "签名设置 信任密钥 <本地密钥编号>", "签名设置 取消信任 <指纹|密钥编号>", "签名设置 信任列表"} {
		if !setTags[wantShow] {
			t.Fatalf("设置回复缺少可点击指令 %q（已有 %v）", wantShow, setTags)
		}
	}
	got = esignClickButton(t, h, group, user, "esign:algorithms", "## 签名算法")
	for _, want := range []string{"## 签名算法", "### 经典非对称", "### 后量子", "（Ed25519）：Edwards25519 曲线签名（RFC 8032）", "（ECDSA P-256）：NIST P-256 椭圆曲线 + SHA-256（ASN.1 DER 签名）", "（RSA-PSS 2048）：RSA-PSS（SHA-256，2048 位模数）", "（ML-DSA-44）：格密码签名（NIST FIPS 204，安全级别 2）", "（SLH-DSA-SHA2-128s）：哈希签名（NIST FIPS 205，签名小但较慢）", "（SLH-DSA-SHA2-128f）：哈希签名（NIST FIPS 205，签名快但较大）", "> - <qqbot-cmd-input "} {
		if !strings.Contains(got, want) {
			t.Fatalf("算法回复缺少 %q: %q", want, got)
		}
	}
	if strings.Contains(got, "```") {
		t.Fatalf("算法回复不应再使用 fenced text 代码块: %q", got)
	}
	algTags := decodeCmdTags(t, got)
	for _, id := range []string{"ed25519", "ecdsa-p256", "ecdsa-p384", "rsa-pss-2048", "rsa-pss-3072", "ml-dsa-44", "ml-dsa-65", "ml-dsa-87", "slh-dsa-sha2-128s", "slh-dsa-sha2-128f"} {
		if !algTags[id] {
			t.Fatalf("算法回复缺少可点击算法 %q（已有 %v）", id, algTags)
		}
	}
	if strings.Count(got, "> - <qqbot-cmd-input ") != 10 {
		t.Fatalf("算法列表应有 10 条块引用列表项: %q", got)
	}
	got = esignClickButton(t, h, group, user, "esign:help", "# 文件签名帮助")
	if !strings.Contains(got, "## 常用指令") || !strings.Contains(got, "> 1. <qqbot-cmd-input ") {
		t.Fatalf("帮助按钮回复不是帮助 markdown: %q", got)
	}
	// 直接发送「签名设置」与「签名算法」也返回同款块引用列表 Markdown。
	got = esignSayWait(t, h, group, user, "签名设置", nil, "## 签名设置")
	if strings.Contains(got, "```") || !strings.Contains(got, "### 当前签名设置") || !strings.Contains(got, "### 修改设置") {
		t.Fatalf("签名设置直接回复列表 unexpected: %q", got)
	}
	got = esignSayWait(t, h, group, user, "签名算法", nil, "## 签名算法")
	if strings.Contains(got, "```") || !strings.Contains(got, "（SLH-DSA-SHA2-128f）：哈希签名（NIST FIPS 205，签名快但较大）") {
		t.Fatalf("签名算法直接回复列表 unexpected: %q", got)
	}
}

// decodeCmdTags 解码 Markdown 中的 qqbot-cmd-input 标签，返回 show 文案集合；
// 同时校验 text/show 经 urlencode 后不超过官方 100 字符限制。
func decodeCmdTags(t *testing.T, md string) map[string]bool {
	t.Helper()
	re := regexp.MustCompile(`<qqbot-cmd-input text="([^"]+)" show="([^"]+)" reference="false" />`)
	out := map[string]bool{}
	matches := re.FindAllStringSubmatch(md, -1)
	if len(matches) == 0 {
		t.Fatalf("markdown 中没有 qqbot-cmd-input 标签: %q", md)
	}
	for _, m := range matches {
		text, err1 := url.QueryUnescape(m[1])
		show, err2 := url.QueryUnescape(m[2])
		if err1 != nil || err2 != nil || text == "" || show == "" || len([]rune(text)) > 100 || len([]rune(show)) > 100 {
			t.Fatalf("指令标签 urlencode 或长度非法: %v %v text=%q show=%q", err1, err2, text, show)
		}
		out[show] = true
	}
	return out
}

// esignFeedQuoted 模拟：用户先发了带附件的消息，然后引用该消息发送指令。
func esignFeedQuoted(t *testing.T, h *harness, group, user, role, text string, quoted []esignAttachment) {
	t.Helper()
	h.n++
	d := map[string]interface{}{
		"id":           fmt.Sprintf("MSG_ESQ%d", h.n),
		"group_openid": group,
		"timestamp":    "2026-12-31T11:00:00+08:00",
		"message_type": 103,
		"content":      text,
		"author": map[string]interface{}{
			"id": user, "member_openid": user, "username": "签名测试用户", "member_role": role,
		},
		"message_scene": map[string]interface{}{
			"source": "default", "ext": []string{"ref_msg_idx=REF_ES"},
		},
		"msg_elements": []map[string]interface{}{{
			"msg_idx": "REF_ES", "message_type": 103, "content": "", "attachments": quoted,
		}},
	}
	raw, err := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_ESQ%d", h.n), "op": 0, "s": h.n,
		"t": "GROUP_MESSAGE_CREATE", "d": d,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bot.Feed(raw); err != nil {
		t.Fatalf("feed quoted esign %q: %v", text, err)
	}
}

// 新验签流程：用户发送原文件/引用原文件发送「文件验签」确认 → 机器人提示上传 .sig →
// 用户上传 .sig 后自动与待验签原文件校对验签。同时验证旧「文件验签 <签名编号>」兼容。
func TestEsignTwoStepSigUploadFlow(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_FLOW_" + suffix
	user := "U_ESIGN_FLOW_" + suffix
	data := []byte("two-step verification payload for .sig upload")
	now := time.Now().Unix()
	env, fp := mustExtSignature(t, "ed25519", "doc.txt", "file", data, now)
	sigJSON, err := core.MarshalEnvelope(env)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/doc.txt":
			_, _ = w.Write(data)
		case "/doc.sig":
			_, _ = w.Write(sigJSON)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dataAtt := []esignAttachment{{ContentType: "file", Filename: "doc.txt", URL: srv.URL + "/doc.txt", Size: len(data)}}
	sigAtt := []esignAttachment{{ContentType: "file", Filename: "doc.sig", URL: srv.URL + "/doc.sig", Size: len(sigJSON)}}

	// 未确认原文件就直接上传 .sig：提示按两步流程先确认原文件。
	esignFeed(t, h, group, user, "", sigAtt)
	got := esignCollectUntil(t, h, "尚未确认待验签文件", 10*time.Second)
	if !strings.Contains(got, "文件验签") {
		t.Fatalf("sig without pending should guide to 文件验签: %q", got)
	}

	// 先信任外部公钥指纹（个人操作，普通成员可做）。
	got = esignSayWait(t, h, group, user, "签名设置 信任指纹 "+fp+" KABCDEF012345", nil, "已信任公钥指纹")
	// 第一步：附带原文件发送「文件验签」确认待验签文件。
	esignFeed(t, h, group, user, "文件验签", dataAtt)
	got = esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
	for _, want := range []string{"已受理文件验签任务", "已确认待验签文件", "doc.txt", "请上传对应的 .sig"} {
		if !strings.Contains(got, want) {
			t.Fatalf("step1 confirm source missing %q: %q", want, got)
		}
	}
	// 第二步：上传 .sig，无需任何指令，自动与待验签原文件校对。
	esignFeed(t, h, group, user, "", sigAtt)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	for _, want := range []string{"已收到签名文件 .sig", "待验签原文件：doc.txt", "验签通过", "doc.txt", "重放保护：本次验签成功已记录"} {
		if !strings.Contains(got, want) {
			t.Fatalf("step2 uploaded sig reply missing %q: %q", want, got)
		}
	}
	waitTempClean(t)
	// 成功后待验签原文件缓存已消耗；再次上传 .sig 会提示先确认原文件。
	esignFeed(t, h, group, user, "", sigAtt)
	got = esignCollectUntil(t, h, "尚未确认待验签文件", 10*time.Second)
	if !strings.Contains(got, "文件验签") {
		t.Fatalf("pending should be consumed after success: %q", got)
	}

	// 引用先前原文件消息发送「文件验签」也应走同样两步流程（关闭重放以便复用同一 .sig）。
	got = esignSayWaitRole(t, h, group, user, "admin", "签名设置 重放保护 关闭", nil, "签名设置已更新")
	esignFeedQuoted(t, h, group, user, "member", "文件验签", dataAtt)
	got = esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
	if !strings.Contains(got, "已确认待验签文件") || !strings.Contains(got, "doc.txt") {
		t.Fatalf("quoted source confirm unexpected: %q", got)
	}
	esignFeed(t, h, group, user, "", sigAtt)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "验签通过") || !strings.Contains(got, "ed25519") {
		t.Fatalf("quoted source verify unexpected: %q", got)
	}
	waitTempClean(t)
}

// 无限有效期与自定义有效期设置；永久签名验签通过且显示永久有效。
func TestEsignInfiniteAndCustomValidity(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_TTL_" + suffix
	admin := "U_ESIGN_TTL_" + suffix
	data := []byte("infinite validity payload")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(data)
	}))
	defer srv.Close()
	att := []esignAttachment{{ContentType: "file", Filename: "data.bin", URL: srv.URL + "/data.bin", Size: len(data)}}

	// 自定义有效期：7d / 2h30m
	got := esignSayWaitRole(t, h, group, admin, "admin", "签名设置 有效期 7d", nil, "签名设置已更新")
	if !strings.Contains(got, "604800 秒") {
		t.Fatalf("custom 7d TTL not applied: %q", got)
	}
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 有效期 2h30m", nil, "签名设置已更新")
	if !strings.Contains(got, "9000 秒") {
		t.Fatalf("custom 2h30m TTL not applied: %q", got)
	}
	// 无限期
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 有效期 无限", nil, "签名设置已更新")
	if !strings.Contains(got, "永久有效（无限期）") {
		t.Fatalf("infinite TTL setting not applied: %q", got)
	}
	got = esignSayWait(t, h, group, admin, "签名设置", nil, "## 签名设置")
	if !strings.Contains(got, "有效期：永久有效（无限期）") {
		t.Fatalf("settings view should show infinite TTL: %q", got)
	}
	// 用永久有效期签名
	got = esignSayWait(t, h, group, admin, "签名密钥生成 ed25519 永久签名", nil, "签名密钥已生成")
	keyID := keyIDRE.FindString(got)
	if keyID == "" {
		t.Fatalf("keygen missing key id: %q", got)
	}
	esignFeed(t, h, group, admin, "文件签名 "+keyID, att)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	if !strings.Contains(got, "过期时间：永久有效（无限期）") {
		t.Fatalf("infinite TTL sign should display 永久有效: %q", got)
	}
	waitTempClean(t)

	// 手工构造永久有效外部 .sig（ExpiresAt=0），两步流程验签应通过。
	now := time.Now().Unix()
	env, fp := mustExtSignatureRange(t, "ed25519", "K111111111111", "data.bin", "file", data, now, 0)
	sigJSON, _ := core.MarshalEnvelope(env)
	sigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/data.bin":
			_, _ = w.Write(data)
		case "/forever.sig":
			_, _ = w.Write(sigJSON)
		default:
			http.NotFound(w, r)
		}
	}))
	defer sigSrv.Close()
	attr := []esignAttachment{{ContentType: "file", Filename: "data.bin", URL: sigSrv.URL + "/data.bin", Size: len(data)}}
	sigAttr := []esignAttachment{{ContentType: "file", Filename: "forever.sig", URL: sigSrv.URL + "/forever.sig", Size: len(sigJSON)}}
	got = esignSayWait(t, h, group, admin, "签名设置 信任指纹 "+fp+" K111111111111", nil, "已信任公钥指纹")
	esignFeed(t, h, group, admin, "文件验签", attr)
	got = esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
	esignFeed(t, h, group, admin, "", sigAttr)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "过期时间：永久有效（无限期）") {
		t.Fatalf("infinite signature verify should display 永久有效: %q", got)
	}
	waitTempClean(t)
}

// 普通回复也使用 Markdown 消息（msg_type=2），不再是 message.Text。
func TestEsignRepliesAreMarkdown(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_MD_" + suffix
	user := "U_ESIGN_MD_" + suffix
	esignFeed(t, h, group, user, "签名密钥列表", nil)
	var body []byte
	select {
	case r := <-h.fp.Sent:
		body = r.Body
	case <-time.After(10 * time.Second):
		t.Fatal("no reply")
	}
	var out struct {
		MsgType  int    `json:"msg_type"`
		Content  string `json:"content"`
		Markdown struct {
			Content string `json:"content"`
		} `json:"markdown"`
	}
	_ = json.Unmarshal(body, &out)
	if out.MsgType != 2 || out.Content != "" || !strings.HasPrefix(out.Markdown.Content, "### ") {
		t.Fatalf("普通回复应为 markdown 消息: msg_type=%d content=%q body=%s", out.MsgType, out.Content, string(body))
	}
	if !strings.Contains(out.Markdown.Content, "你还没有签名密钥") {
		t.Fatalf("markdown reply missing expected text: %q", out.Markdown.Content)
	}
}

// 新增流程：先发送「文件验签」指令 → 再上传一批源文件 → 提示上传 .sig →
// 一次上传多个 .sig，按文件名与已确认源文件配对并批量校对，返回总体结果。
func TestEsignCommandFirstAndBatchVerify(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_BATCH_" + suffix
	user := "U_ESIGN_BATCH_" + suffix
	now := time.Now().Unix()

	aData := []byte("batch verify file A: plain text payload")
	bData := []byte("\x89PNG\r\n\x1a\nbatch verify image B payload with different bytes")
	envA, fpA := mustExtSignatureRange(t, "ed25519", "K111111111111", "a.txt", "file", aData, now, now+3600)
	envB, fpB := mustExtSignatureRange(t, "ml-dsa-65", "K222222222222", "b.png", "image/png", bData, now, now+3600)
	sigA, _ := core.MarshalEnvelope(envA)
	sigB, _ := core.MarshalEnvelope(envB)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a.txt":
			_, _ = w.Write(aData)
		case "/b.png":
			_, _ = w.Write(bData)
		case "/a.sig":
			_, _ = w.Write(sigA)
		case "/b.sig":
			_, _ = w.Write(sigB)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	sourceAtts := []esignAttachment{
		{ContentType: "file", Filename: "a.txt", URL: srv.URL + "/a.txt", Size: len(aData)},
		{ContentType: "image/png", Filename: "b.png", URL: srv.URL + "/b.png", Size: len(bData)},
	}
	sigAtts := []esignAttachment{
		{ContentType: "file", Filename: "a.sig", URL: srv.URL + "/a.sig", Size: len(sigA)},
		{ContentType: "file", Filename: "b.sig", URL: srv.URL + "/b.sig", Size: len(sigB)},
	}

	// 先信任两个外部公钥（个人操作）。
	esignSayWait(t, h, group, user, "签名设置 信任指纹 "+fpA+" K111111111111", nil, "已信任公钥指纹")
	esignSayWait(t, h, group, user, "签名设置 信任指纹 "+fpB+" K222222222222", nil, "已信任公钥指纹")

	// 1) 先发送指令（不带附件）→ 进入等待原文件状态。
	esignFeed(t, h, group, user, "文件验签", nil)
	got := esignCollectUntil(t, h, "已进入文件验签流程", 10*time.Second)
	for _, want := range []string{"请上传需要验签的原文件", "最多 20 个", ".sig", "批量上传"} {
		if !strings.Contains(got, want) {
			t.Fatalf("command-first prompt missing %q: %q", want, got)
		}
	}

	// 2) 后发送源文件（一次两个，不带指令）→ 自动作为本批次待验签原文件。
	esignFeed(t, h, group, user, "", sourceAtts)
	got = esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
	for _, want := range []string{"已确认待验签文件", "共 2 个", "a.txt", "b.png", "可一次上传多个", "批量校对"} {
		if !strings.Contains(got, want) {
			t.Fatalf("batch source confirm missing %q: %q", want, got)
		}
	}

	// 3) 一次上传两个 .sig（无指令）→ 按文件名配对批量验签。
	esignFeed(t, h, group, user, "", sigAtts)
	got = esignCollectUntil(t, h, "批量验签结果", 30*time.Second)
	for _, want := range []string{"已收到签名文件 .sig", "本次上传：2 个", "待确认原文件共 2 个", "待验签原文件：a.txt", "待验签原文件：b.png", "验签通过", "# 批量验签结果", "共 2 个 .sig：通过 2，失败 0", "✅ a.txt（.sig：a.sig）", "✅ b.png（.sig：b.sig）"} {
		if !strings.Contains(got, want) {
			t.Fatalf("batch verify missing %q: %q", want, got)
		}
	}
	waitTempClean(t)

	// 批量全部成功后待验签缓存已消耗；再次直接上传 .sig 会提示先确认原文件。
	esignFeed(t, h, group, user, "", sigAtts[:1])
	got = esignCollectUntil(t, h, "尚未确认待验签文件", 10*time.Second)
	if !strings.Contains(got, "文件验签") {
		t.Fatalf("pending sources should be consumed after batch success: %q", got)
	}

	// 4) 分两批上传 .sig（单批单个）也应复用同一批已确认的源文件：先确认 2 个源文件，
	//    再分别上传 a.sig、b.sig；每个成功后只消耗对应源文件。
	//    第一轮已成功验过同一批签名，这里关闭重放保护以便复用同一批 .sig 测分批上传。
	esignSayWaitRole(t, h, group, user, "admin", "签名设置 重放保护 关闭", nil, "签名设置已更新")
	esignFeed(t, h, group, user, "文件验签", sourceAtts)
	got = esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
	if !strings.Contains(got, "已确认待验签文件") {
		t.Fatalf("direct command with multiple attachments should confirm batch: %q", got)
	}
	esignFeed(t, h, group, user, "", sigAtts[:1])
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "a.txt") {
		t.Fatalf("first sig should match a.txt: %q", got)
	}
	// b.sig 仍可对剩余 b.png 校对
	esignFeed(t, h, group, user, "", sigAtts[1:])
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "b.png") {
		t.Fatalf("second sig should match remaining b.png: %q", got)
	}
	waitTempClean(t)
}

// esignCollectRawUntil 与 esignCollectUntil 相同，但同时返回每条原始发送消息，便于断言按钮/键盘。
func esignCollectRawUntil(t *testing.T, h *harness, want string, timeout time.Duration) (string, [][]byte) {
	t.Helper()
	var out []string
	var raws [][]byte
	matched := false
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		if matched {
			select {
			case r := <-h.fp.Sent:
				raws = append(raws, append([]byte(nil), r.Body...))
				if s := esignBodyText(r.Body); s != "" {
					out = append(out, s)
				}
				continue
			case <-time.After(350 * time.Millisecond):
				return strings.Join(out, "\n---\n"), raws
			}
		}
		select {
		case r := <-h.fp.Sent:
			raws = append(raws, append([]byte(nil), r.Body...))
			s := esignBodyText(r.Body)
			if s == "" {
				continue
			}
			out = append(out, s)
			if strings.Contains(s, want) {
				matched = true
			}
		case <-deadline.C:
			t.Fatalf("等待包含 %q 的回复超时，已收到：\n%s", want, strings.Join(out, "\n---\n"))
		}
	}
}

// 命令优先的签名流程、仅触发者文件生效、按钮仅触发者点击、验签结果签名者信息按钮
// （群聊签名显示群信息；私聊签名只显示签名者信息不显示群聊信息）。
func TestEsignCommandFirstSignAndSignerInfo(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_SIGNINFO_" + suffix
	userA := "U_ESIGN_SA_" + suffix
	userB := "U_ESIGN_SB_" + suffix
	now := time.Now().Unix()

	aData := []byte("command-first sign source A")
	cData := []byte("command-first sign source C (second file)")
	pData := []byte("private signing provenance payload")
	uidA := h.uid(userA)

	makeProvEnv := func(keyID, algID, fileName, mediaType string, data []byte, groupID int64, groupName string) (*core.Envelope, string, string) {
		alg, _ := core.Lookup(algID)
		pub, priv, err := alg.KeyGen()
		if err != nil {
			t.Fatal(err)
		}
		key := &core.KeyRecord{KeyID: keyID, OwnerUID: 999, Algorithm: alg.ID,
			PublicKey: base64.StdEncoding.EncodeToString(pub), PrivateKey: base64.StdEncoding.EncodeToString(priv)}
		digest, size, _ := core.HashBytesWithAlg(data, core.HashSHA256)
		nonce, _ := core.RandomNonce()
		env, err := core.SignArtifact(core.SignParams{
			Key: key, Mode: core.ModeHash, Prehash: core.PrehashLegacy, HashAlg: core.HashSHA256,
			FileName: fileName, ContentType: mediaType, FileSize: size, Digest: digest,
			IssuedAt: now, ExpiresAt: now + 3600, Nonce: nonce,
			SignerUID: uidA, SignerName: "签名者甲", SignGroupID: groupID, SignGroupName: groupName,
		})
		if err != nil {
			t.Fatal(err)
		}
		sigBytes, _ := base64.StdEncoding.DecodeString(env.Signature)
		return env, core.Fingerprint(pub), core.SigIDFromSignature(sigBytes)
	}
	envA, fpA, sigIDA := makeProvEnv("K333333333333", "ed25519", "a.txt", "file", aData, 123456789, "签名测试群")
	envP, fpP, sigIDP := makeProvEnv("K444444444444", "ed25519", "p.txt", "file", pData, 0, "")
	sigA, _ := core.MarshalEnvelope(envA)
	sigP, _ := core.MarshalEnvelope(envP)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a.txt":
			_, _ = w.Write(aData)
		case "/c.txt":
			_, _ = w.Write(cData)
		case "/p.txt":
			_, _ = w.Write(pData)
		case "/a.sig":
			_, _ = w.Write(sigA)
		case "/p.sig":
			_, _ = w.Write(sigP)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	attA := esignAttachment{ContentType: "file", Filename: "a.txt", URL: srv.URL + "/a.txt", Size: len(aData)}
	attC := esignAttachment{ContentType: "file", Filename: "c.txt", URL: srv.URL + "/c.txt", Size: len(cData)}
	attP := esignAttachment{ContentType: "file", Filename: "p.txt", URL: srv.URL + "/p.txt", Size: len(pData)}
	sigAttA := esignAttachment{ContentType: "file", Filename: "a.sig", URL: srv.URL + "/a.sig", Size: len(sigA)}
	sigAttP := esignAttachment{ContentType: "file", Filename: "p.sig", URL: srv.URL + "/p.sig", Size: len(sigP)}

	// 准备密钥并生成信任外部公钥。
	got := esignSayWait(t, h, group, userA, "签名密钥生成 ed25519 命令优先签名", nil, "签名密钥已生成")
	ownKeyID := keyIDRE.FindString(got)
	if ownKeyID == "" {
		t.Fatalf("no own key id: %q", got)
	}
	esignSayWait(t, h, group, userA, "签名设置 信任指纹 "+fpA+" K333333333333", nil, "已信任公钥指纹")
	esignSayWait(t, h, group, userA, "签名设置 信任指纹 "+fpP+" K444444444444", nil, "已信任公钥指纹")

	// 1) 先发送「文件签名 <密钥编号>」（不带附件）→ 进入等待待签文件状态。
	esignFeed(t, h, group, userA, "文件签名 "+ownKeyID, nil)
	got = esignCollectUntil(t, h, "已进入文件签名流程", 10*time.Second)
	for _, want := range []string{ownKeyID, "请上传需要签名的原文件", "最多 20 个", ".sig"} {
		if !strings.Contains(got, want) {
			t.Fatalf("command-first sign prompt missing %q: %q", want, got)
		}
	}

	// 2) 非触发者 userB 上传文件：不得被当作 A 的待签文件。
	esignFeed(t, h, group, userB, "", []esignAttachment{attC})
	select {
	case r := <-h.fp.Sent:
		t.Fatalf("非触发者上传的文件不应触发签名流程: %s", string(r.Body))
	case <-time.After(500 * time.Millisecond):
	}

	// 3) 触发者 userA 上传两个文件（无指令）→ 确认并批量签名。
	esignFeed(t, h, group, userA, "", []esignAttachment{attA, attC})
	got = esignCollectUntil(t, h, "c.txt", 30*time.Second)
	for _, want := range []string{"已确认待签文件 2 个", "a.txt", "c.txt", "签名成功", "[media]"} {
		if !strings.Contains(got, want) {
			t.Fatalf("command-first sign result missing %q: %q", want, got)
		}
	}
	if strings.Count(got, "签名成功") != 2 {
		t.Fatalf("应返回两个签名成功结果: %q", got)
	}
	waitTempClean(t)

	// 4) 验签等待期间，非触发者 B 上传源文件也不得被当作 A 的待验签文件。
	esignFeed(t, h, group, userA, "文件验签", nil)
	got = esignCollectUntil(t, h, "已进入文件验签流程", 10*time.Second)
	esignFeed(t, h, group, userB, "", []esignAttachment{attC})
	select {
	case r := <-h.fp.Sent:
		t.Fatalf("非触发者上传的文件不应进入验签等待流程: %s", string(r.Body))
	case <-time.After(500 * time.Millisecond):
	}
	esignFeed(t, h, group, userA, "", []esignAttachment{attA})
	got = esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
	if !strings.Contains(got, "已确认待验签文件") || !strings.Contains(got, "a.txt") {
		t.Fatalf("trigger user source should be confirmed: %q", got)
	}

	// 5) 上传 .sig，验签结果带「查看签名者信息」按钮；按钮仅触发者可点。
	esignFeed(t, h, group, userA, "", []esignAttachment{sigAttA})
	got, raws := esignCollectRawUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "验签通过") {
		t.Fatalf("verify result missing pass: %q", got)
	}
	btnData := fmt.Sprintf("esign:signer:%d:%s", uidA, sigIDA)
	foundBtn := false
	for _, raw := range raws {
		s := string(raw)
		if strings.Contains(s, "查看签名者信息") && strings.Contains(s, btnData) && strings.Contains(s, `"specify_user_ids":["`+userA+`"]`) {
			foundBtn = true
		}
	}
	if !foundBtn {
		t.Fatalf("验签结果应附带仅触发者可点的签名者信息按钮 data=%s，raws=%s", btnData, raws)
	}
	// 非触发者 B 点击：服务端拒绝（平台侧还有 permission.type=0 限制）。
	got = esignClickButton(t, h, group, userB, btnData, "无权操作")
	if !strings.Contains(got, "无权操作") || strings.Contains(got, "签名者：") {
		t.Fatalf("non-owner should be denied signer info: %q", got)
	}
	// 触发者 A 点击：显示签名者信息与签名所在群聊信息。
	got = esignClickButton(t, h, group, userA, btnData, "签名者信息")
	for _, want := range []string{"# 签名者信息", "签名者：签名者甲", "签名者 UID", "K333333333333", "a.txt", "签名所在群聊：签名测试群（群 ID：123456789）"} {
		if !strings.Contains(got, want) {
			t.Fatalf("signer info missing %q: %q", want, got)
		}
	}

	// 6) 私聊来源的签名（SignGroupID=0）：只显示签名者信息，不显示群聊信息。
	esignFeed(t, h, group, userA, "文件验签", nil)
	esignCollectUntil(t, h, "已进入文件验签流程", 10*time.Second)
	esignFeed(t, h, group, userA, "", []esignAttachment{attP})
	esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
	esignFeed(t, h, group, userA, "", []esignAttachment{sigAttP})
	_, _ = esignCollectRawUntil(t, h, "验签通过", 30*time.Second)
	btnDataP := fmt.Sprintf("esign:signer:%d:%s", uidA, sigIDP)
	got = esignClickButton(t, h, group, userA, btnDataP, "签名者信息")
	if !strings.Contains(got, "签名者：签名者甲") || !strings.Contains(got, "K444444444444") || !strings.Contains(got, "p.txt") {
		t.Fatalf("private provenance signer info missing fields: %q", got)
	}
	for _, forbidden := range []string{"签名所在群聊", "群 ID", "群聊："} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("私聊签名不应显示群聊信息 %q: %q", forbidden, got)
		}
	}
	waitTempClean(t)
}

// 设置项「文件名签名 纳入|不纳入」：不纳入后同一内容改名仍验签通过；纳入时改名被拒。
func TestEsignFileNameScopeSetting(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_FNAME_" + suffix
	admin := "U_ESIGN_FNAME_" + suffix
	now := time.Now().Unix()
	data := []byte("filename scope setting payload with identical bytes")
	var sigExclude, sigInclude []byte
	var fpEx, fpInc string
	{
		alg, _ := core.Lookup("ed25519")
		pub, priv, err := alg.KeyGen()
		if err != nil {
			t.Fatal(err)
		}
		key := &core.KeyRecord{KeyID: "K555555555555", OwnerUID: 888, Algorithm: alg.ID,
			PublicKey: base64.StdEncoding.EncodeToString(pub), PrivateKey: base64.StdEncoding.EncodeToString(priv)}
		digest, size, _ := core.HashBytesWithAlg(data, core.HashSHA256)
		nonce, _ := core.RandomNonce()
		env, err := core.SignArtifact(core.SignParams{
			Key: key, Mode: core.ModeHash, Prehash: core.PrehashLegacy, HashAlg: core.HashSHA256,
			FileName: "orig.txt", ContentType: "file", FileSize: size, Digest: digest,
			IssuedAt: now, ExpiresAt: now + 3600, Nonce: nonce, ExcludeFileName: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		sigExclude, _ = core.MarshalEnvelope(env)
		fpEx = core.Fingerprint(pub)
	}
	{
		alg, _ := core.Lookup("ed25519")
		pub, priv, err := alg.KeyGen()
		if err != nil {
			t.Fatal(err)
		}
		key := &core.KeyRecord{KeyID: "K666666666666", OwnerUID: 889, Algorithm: alg.ID,
			PublicKey: base64.StdEncoding.EncodeToString(pub), PrivateKey: base64.StdEncoding.EncodeToString(priv)}
		digest, size, _ := core.HashBytesWithAlg(data, core.HashSHA256)
		nonce, _ := core.RandomNonce()
		env, err := core.SignArtifact(core.SignParams{
			Key: key, Mode: core.ModeHash, Prehash: core.PrehashLegacy, HashAlg: core.HashSHA256,
			FileName: "orig.txt", ContentType: "file", FileSize: size, Digest: digest,
			IssuedAt: now, ExpiresAt: now + 3600, Nonce: nonce, ExcludeFileName: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		sigInclude, _ = core.MarshalEnvelope(env)
		fpInc = core.Fingerprint(pub)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/renamed.txt":
			_, _ = w.Write(data)
		case "/exclude.sig":
			_, _ = w.Write(sigExclude)
		case "/include.sig":
			_, _ = w.Write(sigInclude)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srcAtt := []esignAttachment{{ContentType: "file", Filename: "renamed.txt", URL: srv.URL + "/renamed.txt", Size: len(data)}}
	exSigAtt := []esignAttachment{{ContentType: "file", Filename: "exclude.sig", URL: srv.URL + "/exclude.sig", Size: len(sigExclude)}}
	incSigAtt := []esignAttachment{{ContentType: "file", Filename: "include.sig", URL: srv.URL + "/include.sig", Size: len(sigInclude)}}

	esignSayWait(t, h, group, admin, "签名设置 信任指纹 "+fpEx+" K555555555555", nil, "已信任公钥指纹")
	esignSayWait(t, h, group, admin, "签名设置 信任指纹 "+fpInc+" K666666666666", nil, "已信任公钥指纹")

	// 默认：纳入文件名（include）
	got := esignSayWait(t, h, group, admin, "签名设置", nil, "## 签名设置")
	if !strings.Contains(got, "文件名签名：纳入（include）") {
		t.Fatalf("default filename setting should be include: %q", got)
	}
	// 管理员切到不纳入
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 文件名签名 不纳入", nil, "签名设置已更新")
	if !strings.Contains(got, "文件名签名：不纳入（exclude）") {
		t.Fatalf("exclude filename setting not applied: %q", got)
	}
	got = esignSayWait(t, h, group, admin, "签名设置", nil, "## 签名设置")
	if !strings.Contains(got, "文件名签名：不纳入（exclude）") || !strings.Contains(got, "签名设置 文件名签名 纳入|不纳入") && !strings.Contains(got, "文件名签名") {
		t.Fatalf("settings view missing filename option: %q", got)
	}
	// 不纳入的文件名签名：用改名后的源文件上传，应验签通过
	esignFeed(t, h, group, admin, "文件验签", nil)
	esignCollectUntil(t, h, "已进入文件验签流程", 10*time.Second)
	esignFeed(t, h, group, admin, "文件验签", srcAtt)
	got = esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
	if !strings.Contains(got, "renamed.txt") {
		t.Fatalf("source not confirmed: %q", got)
	}
	esignFeed(t, h, group, admin, "", exSigAtt)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "验签通过") {
		t.Fatalf("excluded filename should verify after rename: %q", got)
	}
	waitTempClean(t)

	// 切回纳入：改名后的源文件应报元数据不一致
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 文件名签名 纳入", nil, "签名设置已更新")
	if !strings.Contains(got, "文件名签名：纳入（include）") {
		t.Fatalf("include filename setting not applied: %q", got)
	}
	esignFeed(t, h, group, admin, "文件验签", srcAtt)
	got = esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
	esignFeed(t, h, group, admin, "", incSigAtt)
	got = esignCollectUntil(t, h, "验签失败", 30*time.Second)
	if !strings.Contains(got, "文件名/媒体类型") || !strings.Contains(got, "renamed.txt") || !strings.Contains(got, "orig.txt") {
		t.Fatalf("included filename should reject rename: %q", got)
	}
	// 失败后待验签源文件缓存按设计保留供重试；发送新「文件验签」指令清理旧流程后再校验临时目录。
	esignFeed(t, h, group, admin, "文件验签", nil)
	esignCollectUntil(t, h, "已进入文件验签流程", 10*time.Second)
	waitTempClean(t)
}

func makeE2EImage(w, h int, seed int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				uint8((x*255/w + seed*37) % 256),
				uint8((y*255/h + seed*71) % 256),
				uint8(((x+y)*255/(w+h) + seed*113) % 256), 255,
			})
		}
	}
	for y := 24; y < h-20; y += 5 {
		for x := 24; x < w-20; x++ {
			if (x/18+y/14+seed)%5 == 0 {
				img.SetRGBA(x, y, color.RGBA{uint8(240 - seed*17), uint8(40 + seed*23), 80, 255})
			}
		}
	}
	for i := 0; i < 6; i++ {
		cx := 60 + (i*53+seed*11)%(w-160)
		cy := 55 + (i*37+seed*7)%(h-120)
		for dy := -20; dy <= 20; dy++ {
			for dx := -20; dx <= 20; dx++ {
				if dx*dx+dy*dy <= 20*20 {
					img.SetRGBA(cx+dx, cy+dy, color.RGBA{uint8(30 + i*35), 220, uint8(200 - i*25), 255})
				}
			}
		}
	}
	return img
}

func encodeE2EPNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// cropAndCompressE2E 裁切中间区域并重编码为低质量 JPEG，模拟平台裁切/压缩后的图片。
func cropAndCompressE2E(t *testing.T, img image.Image, quality int) []byte {
	t.Helper()
	b := img.Bounds()
	crop := image.Rect(b.Min.X+b.Dx()/5, b.Min.Y+b.Dy()/5, b.Max.X-b.Dx()/5, b.Max.Y-b.Dy()/5)
	out := image.NewRGBA(image.Rect(0, 0, crop.Dx(), crop.Dy()))
	for y := 0; y < crop.Dy(); y++ {
		for x := 0; x < crop.Dx(); x++ {
			out.Set(x, y, img.At(crop.Min.X+x, crop.Min.Y+y))
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// esignExtractLastSig 从假平台捕获的文件上传请求中解出机器人刚上传的 .sig 内容。
func esignExtractLastSig(t *testing.T, h *harness) []byte {
	t.Helper()
	reqs := h.fp.Requests()
	for i := len(reqs) - 1; i >= 0; i-- {
		if !strings.HasSuffix(reqs[i].Path, "/files") {
			continue
		}
		var body struct {
			FileName string `json:"file_name"`
			FileData string `json:"file_data"`
		}
		_ = json.Unmarshal(reqs[i].Body, &body)
		if strings.HasSuffix(body.FileName, ".sig") && body.FileData != "" {
			data, err := base64.StdEncoding.DecodeString(body.FileData)
			if err == nil && len(data) > 0 {
				return data
			}
		}
	}
	t.Fatal("未从上传请求中找到机器人生成的 .sig 文件")
	return nil
}

// 图片签名三种模式：强签名 / 弱派生匹配 / 混合；通过设置指令切换。
func TestEsignImageSignModes(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_IMG_" + suffix
	admin := "U_ESIGN_IMG_" + suffix

	origImg := makeE2EImage(420, 300, 7)
	origBytes := encodeE2EPNG(t, origImg)
	cropBytes := cropAndCompressE2E(t, origImg, 35)
	var weakSig, hybridSig, strongSig []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orig.png":
			_, _ = w.Write(origBytes)
		case "/crop.jpg":
			_, _ = w.Write(cropBytes)
		case "/weak.sig":
			_, _ = w.Write(weakSig)
		case "/hybrid.sig":
			_, _ = w.Write(hybridSig)
		case "/strong.sig":
			_, _ = w.Write(strongSig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	origAtt := []esignAttachment{{ContentType: "image/png", Filename: "orig.png", URL: srv.URL + "/orig.png", Size: len(origBytes)}}
	cropAtt := []esignAttachment{{ContentType: "image/jpeg", Filename: "crop.jpg", URL: srv.URL + "/crop.jpg", Size: len(cropBytes)}}

	// 生成密钥并关闭重放保护，便于同一混合签名反复验证强/弱两条路径。
	got := esignSayWait(t, h, group, admin, "签名密钥生成 ed25519 图片模式测试", nil, "签名密钥已生成")
	keyID := keyIDRE.FindString(got)
	if keyID == "" {
		t.Fatalf("no key id: %q", got)
	}
	esignSayWaitRole(t, h, group, admin, "admin", "签名设置 重放保护 关闭", nil, "签名设置已更新")

	// 设置指令切换三种模式并显示在签名设置中。
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 图片签名 弱派生匹配", nil, "签名设置已更新")
	if !strings.Contains(got, "图片签名：弱派生匹配（weak）") {
		t.Fatalf("weak image setting not applied: %q", got)
	}
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 图片签名 混合", nil, "签名设置已更新")
	if !strings.Contains(got, "图片签名：混合（hybrid）") {
		t.Fatalf("hybrid image setting not applied: %q", got)
	}
	got = esignSayWait(t, h, group, admin, "签名设置", nil, "## 签名设置")
	if !strings.Contains(got, "图片签名：混合（hybrid）") || !decodeCmdTags(t, got)["签名设置 图片签名 强签名|弱派生匹配|混合"] {
		t.Fatalf("settings view missing image mode: %q", got)
	}

	// ---- 弱派生匹配模式：签名图片，裁切+压缩后的 JPEG 仍应弱派生匹配通过。
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 图片签名 弱派生匹配", nil, "签名设置已更新")
	esignFeed(t, h, group, admin, "文件签名 "+keyID, origAtt)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	if !strings.Contains(got, "弱派生匹配签名（weak）") || !strings.Contains(got, "视觉参考") {
		t.Fatalf("weak sign reply unexpected: %q", got)
	}
	weakSig = esignExtractLastSig(t, h)
	weakEnv, _, _, _, err := core.ParseEnvelope(weakSig)
	if err != nil {
		t.Fatalf("parse weak sig: %v", err)
	}
	if weakEnv.ImageMatchMode != core.ImageModeWeak || weakEnv.VisualAlg != core.VisualAlgThumbNCC || weakEnv.VisualData == "" {
		t.Fatalf("weak sig envelope missing visual fields: mode=%q alg=%q", weakEnv.ImageMatchMode, weakEnv.VisualAlg)
	}
	weakSigAtt := []esignAttachment{{ContentType: "file", Filename: "weak.sig", URL: srv.URL + "/weak.sig", Size: len(weakSig)}}
	// 弱验证源文件用裁切压缩后的 crop.jpg（filename/content/size 均与签名时不同），仍应弱匹配通过。
	esignFeed(t, h, group, admin, "文件验签", nil)
	esignCollectUntil(t, h, "已进入文件验签流程", 10*time.Second)
	esignFeed(t, h, group, admin, "", cropAtt)
	got = esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
	if !strings.Contains(got, "crop.jpg") {
		t.Fatalf("weak source confirm unexpected: %q", got)
	}
	esignFeed(t, h, group, admin, "", weakSigAtt)
	got = esignCollectUntil(t, h, "弱派生匹配通过", 30*time.Second)
	for _, want := range []string{"弱派生匹配通过", "非强签名", "弱派生匹配签名（weak）", "视觉相似度", "阈值", "不是原文件逐字节完整性"} {
		if !strings.Contains(got, want) {
			t.Fatalf("weak verify reply missing %q: %q", want, got)
		}
	}
	// 签名时通过基座群信息接口读取群名并写入溯源信息，点击签名者信息应显示真实群名。
	weakSigBytes, _ := base64.StdEncoding.DecodeString(weakEnv.Signature)
	weakSigID := core.SigIDFromSignature(weakSigBytes)
	got = esignClickButton(t, h, group, admin, fmt.Sprintf("esign:signer:%d:%s", h.uid(admin), weakSigID), "签名者信息")
	if !strings.Contains(got, "签名所在群聊：测试群（群 ID：") {
		t.Fatalf("signer info should display real group name resolved via GroupInfo: %q", got)
	}
	waitTempClean(t)

	// ---- 强签名模式：生成纯强签名信封（不含视觉参考），裁切+压缩后的图片必须失败。
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 图片签名 强签名", nil, "签名设置已更新")
	if !strings.Contains(got, "图片签名：强签名（strong）") {
		t.Fatalf("strong image setting not applied: %q", got)
	}
	esignFeed(t, h, group, admin, "文件签名 "+keyID, origAtt)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	if !strings.Contains(got, "签名模式：流式哈希签名（hash）") {
		t.Fatalf("strong sign reply unexpected: %q", got)
	}
	strongSig = esignExtractLastSig(t, h)
	strongEnv, _, _, _, err := core.ParseEnvelope(strongSig)
	if err != nil || strongEnv.VisualAlg != "" || strongEnv.ImageMatchMode != "" {
		t.Fatalf("strong sig should not contain visual fields: %+v err=%v", strongEnv, err)
	}
	strongSigAtt := []esignAttachment{{ContentType: "file", Filename: "strong.sig", URL: srv.URL + "/strong.sig", Size: len(strongSig)}}
	esignFeed(t, h, group, admin, "文件验签", nil)
	esignCollectUntil(t, h, "已进入文件验签流程", 10*time.Second)
	esignFeed(t, h, group, admin, "", cropAtt)
	esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
	esignFeed(t, h, group, admin, "", strongSigAtt)
	got = esignCollectUntil(t, h, "验签失败", 30*time.Second)
	if !strings.Contains(got, "内容与签名不一致") {
		t.Fatalf("strong mode should reject cropped image with content mismatch: %q", got)
	}
	// 失败后待验签源文件缓存保留；发送新指令清理旧流程。
	esignFeed(t, h, group, admin, "文件验签", nil)
	esignCollectUntil(t, h, "已进入文件验签流程", 10*time.Second)
	waitTempClean(t)

	// ---- 混合模式：同一信封先强签名后弱回退。
	got = esignSayWaitRole(t, h, group, admin, "admin", "签名设置 图片签名 混合", nil, "签名设置已更新")
	esignFeed(t, h, group, admin, "文件签名 "+keyID, origAtt)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	if !strings.Contains(got, "混合图片签名（hybrid）") || !strings.Contains(got, "回退到弱派生匹配") {
		t.Fatalf("hybrid sign reply unexpected: %q", got)
	}
	hybridSig = esignExtractLastSig(t, h)
	hybridEnv, _, _, _, err := core.ParseEnvelope(hybridSig)
	if err != nil || hybridEnv.ImageMatchMode != core.ImageModeHybrid || hybridEnv.VisualData == "" {
		t.Fatalf("hybrid sig envelope unexpected: %+v err=%v", hybridEnv, err)
	}
	hybridSigAtt := []esignAttachment{{ContentType: "file", Filename: "hybrid.sig", URL: srv.URL + "/hybrid.sig", Size: len(hybridSig)}}

	// 混合模式 + 原图字节：强签名路径通过。
	esignFeed(t, h, group, admin, "文件验签", nil)
	esignCollectUntil(t, h, "已进入文件验签流程", 10*time.Second)
	esignFeed(t, h, group, admin, "", origAtt)
	esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
	esignFeed(t, h, group, admin, "", hybridSigAtt)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "验签通过") || strings.Contains(got, "弱派生匹配通过") {
		t.Fatalf("hybrid original should use strong path: %q", got)
	}
	waitTempClean(t)

	// 混合模式 + 裁切压缩图：强签名失败，回退弱派生匹配并明确标注。
	esignFeed(t, h, group, admin, "文件验签", nil)
	esignCollectUntil(t, h, "已进入文件验签流程", 10*time.Second)
	esignFeed(t, h, group, admin, "", cropAtt)
	esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
	esignFeed(t, h, group, admin, "", hybridSigAtt)
	got = esignCollectUntil(t, h, "弱派生匹配通过", 30*time.Second)
	for _, want := range []string{"弱派生匹配通过（混合模式回退）", "混合图片签名（hybrid）", "视觉相似度", "不是原文件逐字节完整性"} {
		if !strings.Contains(got, want) {
			t.Fatalf("hybrid fallback reply missing %q: %q", want, got)
		}
	}
	waitTempClean(t)
}

// 重放保护按「作用域 + 验签用户 + 签名编号」计次：
// 同一群内每个用户都能各自成功验证同一个 .sig 一次；同一用户第二次被拒绝；
// 同一用户在另一个群/作用域又可以有新的一次配额。
func TestEsignReplayPerUserPerScope(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_REPLAY_" + suffix
	group2 := "G_ESIGN_REPLAY2_" + suffix
	userA := "U_ESIGN_RA_" + suffix
	userB := "U_ESIGN_RB_" + suffix
	data := []byte("per-user per-scope replay protection payload")
	env, fp := mustExtSignatureRange(t, "ed25519", "K777777777777", "doc.txt", "file", data, time.Now().Unix(), time.Now().Unix()+3600)
	sigJSON, _ := core.MarshalEnvelope(env)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/doc.txt":
			_, _ = w.Write(data)
		case "/doc.sig":
			_, _ = w.Write(sigJSON)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srcAtt := []esignAttachment{{ContentType: "file", Filename: "doc.txt", URL: srv.URL + "/doc.txt", Size: len(data)}}
	sigAtt := []esignAttachment{{ContentType: "file", Filename: "doc.sig", URL: srv.URL + "/doc.sig", Size: len(sigJSON)}}

	// 每个验签用户维护各自个人信任列表。
	esignSayWait(t, h, group, userA, "签名设置 信任指纹 "+fp+" K777777777777", nil, "已信任公钥指纹")
	esignSayWait(t, h, group, userB, "签名设置 信任指纹 "+fp+" K777777777777", nil, "已信任公钥指纹")

	runFlow := func(grp, usr, want string) string {
		esignFeed(t, h, grp, usr, "文件验签", nil)
		esignCollectUntil(t, h, "已进入文件验签流程", 10*time.Second)
		esignFeed(t, h, grp, usr, "", srcAtt)
		esignCollectUntil(t, h, "请上传对应的 .sig", 30*time.Second)
		esignFeed(t, h, grp, usr, "", sigAtt)
		return esignCollectUntil(t, h, want, 30*time.Second)
	}
	clearFlow := func(grp, usr string) {
		esignFeed(t, h, grp, usr, "文件验签", nil)
		esignCollectUntil(t, h, "已进入文件验签流程", 10*time.Second)
	}

	// 用户 A 第一次成功。
	got := runFlow(group, userA, "验签通过")
	if !strings.Contains(got, "验签通过") || !strings.Contains(got, "已在当前作用域") && !strings.Contains(got, "其他用户仍可各自验证一次") {
		t.Fatalf("userA first verify unexpected: %q", got)
	}
	// 用户 A 第二次：重放拒绝；说明按用户计次。
	got = runFlow(group, userA, "重放保护")
	if !strings.Contains(got, "已被使用过") || !strings.Contains(got, "按用户计次") || !strings.Contains(got, "其他用户仍可各自验证一次") {
		t.Fatalf("userA second verify should be replay with per-user explanation: %q", got)
	}
	clearFlow(group, userA)

	// 同一作用域下用户 B 仍可成功验证同一个 .sig 一次。
	got = runFlow(group, userB, "验签通过")
	if !strings.Contains(got, "验签通过") {
		t.Fatalf("userB first verify in same scope should pass: %q", got)
	}
	got = runFlow(group, userB, "重放保护")
	if !strings.Contains(got, "已被使用过") {
		t.Fatalf("userB second verify should be replay: %q", got)
	}
	clearFlow(group, userB)

	// 用户 A 在另一个作用域（另一个群）可以再验证同一个 .sig 一次。
	got = runFlow(group2, userA, "验签通过")
	if !strings.Contains(got, "验签通过") {
		t.Fatalf("userA in another scope should get a fresh replay quota: %q", got)
	}
	clearFlow(group2, userA)
	waitTempClean(t)
}
