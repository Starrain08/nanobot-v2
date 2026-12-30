package gameplay_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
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
	alg, _ := core.Lookup(algID)
	pub, priv, err := alg.KeyGen()
	if err != nil {
		t.Fatal(err)
	}
	key := &core.KeyRecord{
		KeyID: "KABCDEF012345", OwnerUID: 999999, Algorithm: alg.ID,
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
		IssuedAt: now, ExpiresAt: now + 3600, Nonce: nonce,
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
	got := esignSayWait(t, h, group, user, "签名算法", nil, "支持的签名算法")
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
	if !strings.Contains(got, "兼容") || !strings.Contains(got, "外部验证器") {
		t.Fatalf("compat setting reply unexpected: %q", got)
	}
	got = esignSayWait(t, h, group, admin, "签名设置", nil, "当前签名设置")
	if !strings.Contains(got, "外部兼容：兼容") {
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
	if !strings.Contains(got, "独立") || !strings.Contains(got, "仅本插件验签") {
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

// 签名帮助应返回原生 Markdown（msg_type=2）：标题/引用列表 + 可点击的
// <qqbot-cmd-input> 文本交互标签，并附带快捷指令按钮键盘。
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
		Keyboard json.RawMessage `json:"keyboard"`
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
	for _, want := range []string{"# 文件签名帮助", "## 常用指令", "## 设置指令", "## 说明", "> 1. <qqbot-cmd-input ", `reference="false"`} {
		if !strings.Contains(md, want) {
			t.Fatalf("签名帮助 markdown 缺少 %q:\n%s", want, md)
		}
	}
	// text/show 按官方要求 urlencode；解码后应是可点击的中文指令。
	tagRE := regexp.MustCompile(`<qqbot-cmd-input text="([^"]+)" show="([^"]+)" reference="false" />`)
	tags := tagRE.FindAllStringSubmatch(md, -1)
	if len(tags) < 20 {
		t.Fatalf("文本交互指令标签数量不足: %d\n%s", len(tags), md)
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
		if strings.Contains(show, "文件签名") {
			showSeen = true
		}
	}
	if !showSeen {
		t.Fatalf("未找到文件签名指令标签: %q", md)
	}
	if len(out.Keyboard) == 0 || string(out.Keyboard) == "null" {
		t.Fatal("群聊签名帮助应附带快捷按钮键盘")
	}
	kb := string(out.Keyboard)
	for _, label := range []string{"文件签名", "文件验签", "签名算法", "签名设置", "签名帮助"} {
		if !strings.Contains(kb, label) {
			t.Fatalf("键盘缺少按钮 %q: %s", label, kb)
		}
	}
	// 其他指令仍正常响应。
	esignFeed(t, h, group, user, "签名算法", nil)
	got := esignCollectUntil(t, h, "支持的签名算法", 10*time.Second)
	if !strings.Contains(got, "ed25519") {
		t.Fatalf("签名算法 reply unexpected: %q", got)
	}
}
