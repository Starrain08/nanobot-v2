package gameplay_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

// esignFeed 投递一条 GROUP_MESSAGE_CREATE（可带顶层附件），不等待回复。
func esignFeed(t *testing.T, h *harness, group, user, text string, atts []esignAttachment) {
	t.Helper()
	h.n++
	d := map[string]interface{}{
		"id":           fmt.Sprintf("MSG_ES%d", h.n),
		"group_openid": group,
		"timestamp":    "2026-12-30T21:00:00+08:00",
		"message_type": 0,
		"content":      text,
		"author": map[string]interface{}{
			"id": user, "member_openid": user, "username": "签名测试用户", "member_role": "member",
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

// esignCollectUntil 持续收集回复，直到某条消息包含 want，再额外收 350ms 的附件/后续消息。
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

var (
	keyIDRE = regexp.MustCompile(`K[0-9A-F]{12}`)
	sigIDRE = regexp.MustCompile(`S[0-9A-F]{12}`)
)

func TestEsignClassicalPQImportVerifyFlow(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_ESIGN_" + suffix
	user := "U_ESIGN_" + suffix

	photo := []byte("\x89PNG\r\n\x1a\nfake-image-payload-ed25519")
	tampered := append([]byte(nil), photo...)
	tampered[len(tampered)-1] ^= 0x01 // 同长度改一字节
	external := []byte("external file signed elsewhere: hello esign")
	externalBad := append([]byte(nil), external...)
	externalBad[0] ^= 0x20

	// 动态生成一份外部签名文件（模拟别人用同算法签好后发来的 .sig）。
	extAlg, _ := core.Lookup("ml-dsa-65")
	extPub, extPriv, err := extAlg.KeyGen()
	if err != nil {
		t.Fatalf("external keygen: %v", err)
	}
	extKey := &core.KeyRecord{
		KeyID:      "KABCDEF012345",
		OwnerUID:   999999,
		Algorithm:  extAlg.ID,
		PublicKey:  base64.StdEncoding.EncodeToString(extPub),
		PrivateKey: base64.StdEncoding.EncodeToString(extPriv),
	}
	extEnv, err := core.SignData(extKey, "external.txt", external) // 旧式 hash 信封（带 mode=hash）
	if err != nil {
		t.Fatalf("external sign: %v", err)
	}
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
	externalAtt := []esignAttachment{{ContentType: "file", Filename: "external.txt", URL: srv.URL + "/external.txt", Size: len(external)}}
	externalBadAtt := []esignAttachment{{ContentType: "file", Filename: "external.txt", URL: srv.URL + "/external-bad.txt", Size: len(externalBad)}}
	sigAtt := []esignAttachment{{ContentType: "file", Filename: "external.sig", URL: srv.URL + "/external.sig", Size: len(extSigJSON)}}

	// 1) 算法列表
	got := esignSayWait(t, h, group, user, "签名算法", nil, "支持的签名算法")
	for _, want := range []string{"ed25519", "ecdsa-p256", "rsa-pss-3072", "ml-dsa-65", "slh-dsa-sha2-128s"} {
		if !strings.Contains(strings.ToLower(got), want) {
			t.Fatalf("算法列表缺少 %s: %q", want, got)
		}
	}

	// 2) 生成 Ed25519 密钥（返回文字回执 + .pub 文件附件）
	got = esignSayWait(t, h, group, user, "签名密钥生成 ed25519 日常照片", nil, "签名密钥已生成")
	if !strings.Contains(got, "[media]") {
		t.Fatalf("keygen reply missing public key file: %q", got)
	}
	keyID := keyIDRE.FindString(got)
	if keyID == "" {
		t.Fatalf("keygen reply missing key id: %q", got)
	}

	// 3) 流式哈希模式给图片签名（后台任务，先回执再结果）
	esignFeed(t, h, group, user, "文件签名 "+keyID, photoAtt)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	if !strings.Contains(got, "已受理签名任务") || !strings.Contains(got, "流式哈希") || !strings.Contains(got, "签名成功") || !strings.Contains(got, "[media]") {
		t.Fatalf("sign hash reply unexpected: %q", got)
	}
	sigID := sigIDRE.FindString(got)
	if sigID == "" {
		t.Fatalf("sign reply missing sig id: %q", got)
	}

	// 4) 原图验签通过
	esignFeed(t, h, group, user, "文件验签 "+sigID, photoAtt)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "ed25519") || !strings.Contains(got, sigID) || !strings.Contains(got, "流式哈希") || !strings.Contains(got, "临时缓存已删除") {
		t.Fatalf("verify valid missing metadata: %q", got)
	}

	// 5) 同长度改一字节，验签必须失败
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

	// 6) 后量子 ML-DSA-65：生成密钥 → 流式哈希签名 → 验签，然后整文件模式签名 → 验签
	got = esignSayWait(t, h, group, user, "签名密钥生成 ml-dsa-65 后量子", nil, "签名密钥已生成")
	if !strings.Contains(got, "ML-DSA-65") {
		t.Fatalf("PQ keygen unexpected: %q", got)
	}
	// 两把密钥时省略编号应提示选择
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
	if !strings.Contains(got, "ML-DSA-65") || !strings.Contains(got, "流式哈希") {
		t.Fatalf("PQ verify valid failed: %q", got)
	}

	// 整文件模式（ML-DSA-65 pure）：整文件签名命令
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

	// 7) 导入外部 .sig（ML-DSA-65）并验证原文件 / 篡改文件
	got = esignSayWait(t, h, group, user, "签名导入", sigAtt, "签名导入成功")
	if !strings.Contains(got, extSigID) {
		t.Fatalf("import external signature failed: %q", got)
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
	// 8) 删除自己的密钥应成功；删除后旧签名仍可验签（公钥在信封里）
	got = esignSayWait(t, h, group, user, "签名密钥删除 "+keyID, nil, "已删除签名密钥")
	esignFeed(t, h, group, user, "文件签名 "+keyID, photoAtt)
	got = esignCollectUntil(t, h, "找不到属于你的签名密钥", 30*time.Second)
	esignFeed(t, h, group, user, "文件验签 "+sigID, photoAtt)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	if !strings.Contains(got, "验签通过") {
		t.Fatalf("old signature should still verify after key deletion: %q", got)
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
	onlyB := atts[1:2]

	got := esignSayWait(t, h, group, user, "签名密钥生成 ed25519 多附件测试", nil, "签名密钥已生成")
	keyID := keyIDRE.FindString(got)
	if keyID == "" {
		t.Fatalf("no key id: %q", got)
	}
	// 多附件未指定序号：不能直接签名，应列出清单并提示序号
	got = esignSayWait(t, h, group, user, "文件签名 "+keyID, atts, "请指定附件序号")
	if !strings.Contains(got, "a.txt") || !strings.Contains(got, "b.png") || !strings.Contains(got, "文件签名 "+keyID+" <序号>") {
		t.Fatalf("multi-attachment prompt unexpected: %q", got)
	}
	// 越界序号提示
	got = esignSayWait(t, h, group, user, "文件签名 "+keyID+" 3", atts, "超出范围")
	if !strings.Contains(got, "a.txt") || !strings.Contains(got, "b.png") {
		t.Fatalf("out of range prompt unexpected: %q", got)
	}
	// 选第 2 个附件签名
	esignFeed(t, h, group, user, "文件签名 "+keyID+" 2", atts)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	sigID := sigIDRE.FindString(got)
	if sigID == "" {
		t.Fatalf("multi sign missing sig id: %q", got)
	}
	// 多附件验签未指定序号：提示清单
	got = esignSayWait(t, h, group, user, "文件验签 "+sigID, atts, "请指定附件序号")
	if !strings.Contains(got, "a.txt") || !strings.Contains(got, "b.png") || !strings.Contains(got, "文件验签 "+sigID+" <序号>") {
		t.Fatalf("multi verify prompt unexpected: %q", got)
	}
	// 序号 2 对应签名时文件 → 通过
	esignFeed(t, h, group, user, "文件验签 "+sigID+" 2", atts)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	// 序号 1 对应另一文件 → 内容不一致失败
	esignFeed(t, h, group, user, "文件验签 "+sigID+" 1", atts)
	got = esignCollectUntil(t, h, "验签失败", 30*time.Second)
	if !strings.Contains(got, "不一致") {
		t.Fatalf("wrong attachment should mismatch: %q", got)
	}
	// 整文件签名 + 序号
	esignFeed(t, h, group, user, "文件签名 "+keyID+" 1 整文件", atts)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	if !strings.Contains(got, "整文件签名（file）") {
		t.Fatalf("whole-file multi sign unexpected: %q", got)
	}
	// 等后台任务和 defer 清理都结束，临时缓存目录不能残留 sign-*.tmp
	deadline := time.Now().Add(2 * time.Second)
	for {
		left, _ := filepath.Glob(filepath.Join("data", "esign", "tmp", "sign-*.tmp"))
		if len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("临时缓存未清理：%v", left)
		}
		time.Sleep(30 * time.Millisecond)
	}
	// 校验通过后也清理临时文件（再做一次单附件验签）
	esignFeed(t, h, group, user, "文件验签 "+sigID+" 1", onlyB)
	got = esignCollectUntil(t, h, "验签通过", 30*time.Second)
	left, _ := filepath.Glob(filepath.Join("data", "esign", "tmp", "sign-*.tmp"))
	if len(left) != 0 {
		t.Fatalf("临时缓存未清理：%v", left)
	}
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
	// 第一笔任务进入后台下载并阻塞
	esignFeed(t, h, group, user, "文件签名 "+keyID, slowAtt)
	got = esignCollectUntil(t, h, "已受理签名任务", 10*time.Second)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("后台下载未开始")
	}
	// 同一用户第二笔任务应被单用户互斥直接拒绝，而不是继续排队/并发下载
	got = esignSayWait(t, h, group, user, "文件签名 "+keyID, slowAtt, "已有签名/验签任务正在处理中")
	if !strings.Contains(got, "已有签名/验签任务正在处理中") {
		t.Fatalf("same-user concurrency should be rejected: %q", got)
	}
	close(release)
	got = esignCollectUntil(t, h, "签名成功", 30*time.Second)
	if !strings.Contains(got, "签名成功") {
		t.Fatalf("first task should complete after release: %q", got)
	}
	// 任务结束后临时文件应已删除
	deadline := time.Now().Add(2 * time.Second)
	for {
		left, _ := filepath.Glob(filepath.Join("data", "esign", "tmp", "sign-*.tmp"))
		if len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("临时缓存未清理：%v", left)
		}
		time.Sleep(30 * time.Millisecond)
	}
}
