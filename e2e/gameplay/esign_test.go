package gameplay_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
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

// esignFeed 投递一条 GROUP_MESSAGE_CREATE（可带顶层附件），不立即等待回复。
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

// esignDrain 收集一次指令产生的全部消息（文本 + 文件/媒体摘要），直到静默。
func esignDrain(t *testing.T, h *harness, quiet time.Duration) []string {
	t.Helper()
	var out []string
	got := false
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	for {
		wait := quiet
		if !got {
			wait = 10 * time.Second
		}
		select {
		case r := <-h.fp.Sent:
			got = true
			var body struct {
				MsgType  int             `json:"msg_type"`
				Content  string          `json:"content"`
				Media    json.RawMessage `json:"media"`
				Markdown struct {
					Content string `json:"content"`
				} `json:"markdown"`
			}
			_ = json.Unmarshal(r.Body, &body)
			switch {
			case body.Content != "":
				out = append(out, body.Content)
			case body.Markdown.Content != "":
				out = append(out, body.Markdown.Content)
			case len(body.Media) > 0:
				out = append(out, "[media]")
			}
		case <-time.After(wait):
			return out
		case <-timer.C:
			if len(out) == 0 {
				t.Fatalf("esign command produced no reply")
			}
			return out
		}
	}
}

func esignSay(t *testing.T, h *harness, group, user, text string, atts []esignAttachment) string {
	t.Helper()
	esignFeed(t, h, group, user, text, atts)
	return strings.Join(esignDrain(t, h, 250*time.Millisecond), "\n---\n")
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
	extEnv, err := core.SignData(extKey, "external.txt", external)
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
	got := esignSay(t, h, group, user, "签名算法", nil)
	for _, want := range []string{"ed25519", "ecdsa-p256", "rsa-pss-3072", "ml-dsa-65", "slh-dsa-sha2-128s"} {
		if !strings.Contains(strings.ToLower(got), want) {
			t.Fatalf("算法列表缺少 %s: %q", want, got)
		}
	}

	// 2) 生成 Ed25519 密钥（返回文字回执 + .pub 文件附件）
	got = esignSay(t, h, group, user, "签名密钥生成 ed25519 日常照片", nil)
	if !strings.Contains(got, "签名密钥已生成") || !strings.Contains(got, "[media]") {
		t.Fatalf("keygen reply unexpected: %q", got)
	}
	keyID := keyIDRE.FindString(got)
	if keyID == "" {
		t.Fatalf("keygen reply missing key id: %q", got)
	}

	// 3) 给图片签名
	got = esignSay(t, h, group, user, "文件签名 "+keyID, photoAtt)
	if !strings.Contains(got, "签名成功") || !strings.Contains(got, "[media]") {
		t.Fatalf("sign reply unexpected: %q", got)
	}
	sigID := sigIDRE.FindString(got)
	if sigID == "" {
		t.Fatalf("sign reply missing sig id: %q", got)
	}

	// 4) 原图验签通过
	got = esignSay(t, h, group, user, "文件验签 "+sigID, photoAtt)
	if !strings.Contains(got, "验签通过") {
		t.Fatalf("verify valid failed: %q", got)
	}
	if !strings.Contains(got, "ed25519") || !strings.Contains(got, sigID) {
		t.Fatalf("verify valid missing metadata: %q", got)
	}

	// 5) 同长度改一字节，验签必须失败
	got = esignSay(t, h, group, user, "文件验签 "+sigID, tamperedAtt)
	if !strings.Contains(got, "验签失败") || !strings.Contains(got, "不一致") {
		t.Fatalf("verify tampered should fail: %q", got)
	}
	// 不存在的签名编号
	got = esignSay(t, h, group, user, "文件验签 S000000000000", photoAtt)
	if !strings.Contains(got, "找不到签名编号") {
		t.Fatalf("missing sig id message unexpected: %q", got)
	}

	// 6) 后量子 ML-DSA-65：生成密钥 → 签名 → 验签通过
	got = esignSay(t, h, group, user, "签名密钥生成 ml-dsa-65 后量子", nil)
	if !strings.Contains(got, "签名密钥已生成") || !strings.Contains(got, "ML-DSA-65") {
		t.Fatalf("PQ keygen unexpected: %q", got)
	}
	// 第一把密钥是该用户唯一密钥时测试过省略编号；现在有两把，省略应提示选择。
	got = esignSay(t, h, group, user, "文件签名", photoAtt)
	if !strings.Contains(got, "多个签名密钥") {
		t.Fatalf("multiple keys without id should prompt: %q", got)
	}
	pqKeyID := ""
	for _, m := range keyIDRE.FindAllString(got, -1) {
		_ = m
	}
	// 从密钥列表解析最新的 ML-DSA 密钥编号
	listText := esignSay(t, h, group, user, "签名密钥列表", nil)
	for _, line := range strings.Split(listText, "\n") {
		if strings.Contains(line, "K") {
			if id := keyIDRE.FindString(line); id != "" && strings.Contains(listText, "ML-DSA-65") {
				// 列表按时间倒序，首项即刚生成的 PQ 密钥
				pqKeyID = id
				break
			}
		}
	}
	if pqKeyID == "" || pqKeyID == keyID {
		// 更稳妥：重新按行查找紧跟 ML-DSA-65 的密钥（列表每项两行）
		lines := strings.Split(listText, "\n")
		for i := 0; i < len(lines)-1; i++ {
			if id := keyIDRE.FindString(lines[i]); id != "" && strings.Contains(lines[i+1], "ML-DSA-65") {
				pqKeyID = id
				break
			}
		}
	}
	if pqKeyID == "" {
		t.Fatalf("cannot find ML-DSA key id in list: %q", listText)
	}
	got = esignSay(t, h, group, user, "文件签名 "+pqKeyID, photoAtt)
	if !strings.Contains(got, "签名成功") || !strings.Contains(got, "ML-DSA-65") {
		t.Fatalf("PQ sign failed: %q", got)
	}
	pqSigID := sigIDRE.FindString(got)
	if pqSigID == "" || pqSigID == sigID {
		t.Fatalf("PQ sig id missing/duplicated: %q", got)
	}
	got = esignSay(t, h, group, user, "文件验签 "+pqSigID, photoAtt)
	if !strings.Contains(got, "验签通过") || !strings.Contains(got, "ML-DSA-65") {
		t.Fatalf("PQ verify valid failed: %q", got)
	}

	// 7) 导入外部 .sig（ML-DSA-65）并验证原文件 / 篡改文件
	got = esignSay(t, h, group, user, "签名导入", sigAtt)
	if !strings.Contains(got, "签名导入成功") || !strings.Contains(got, extSigID) {
		t.Fatalf("import external signature failed: %q", got)
	}
	got = esignSay(t, h, group, user, "文件验签 "+extSigID, externalAtt)
	if !strings.Contains(got, "验签通过") || !strings.Contains(got, "ML-DSA-65") {
		t.Fatalf("verify imported valid failed: %q", got)
	}
	got = esignSay(t, h, group, user, "文件验签 "+extSigID, externalBadAtt)
	if !strings.Contains(got, "验签失败") || !strings.Contains(got, "不一致") {
		t.Fatalf("verify imported tampered should fail: %q", got)
	}
	// 8) 删除不存在/他人的密钥应失败；删除自己的密钥应成功
	got = esignSay(t, h, group, user, "签名密钥删除 "+keyID, nil)
	if !strings.Contains(got, "已删除签名密钥") {
		t.Fatalf("delete own key failed: %q", got)
	}
	got = esignSay(t, h, group, user, "文件签名 "+keyID, photoAtt)
	if !strings.Contains(got, "找不到属于你的签名密钥") {
		t.Fatalf("deleted key should be unusable: %q", got)
	}
	// 删除密钥后历史签名仍可验签（公钥在信封里）。
	got = esignSay(t, h, group, user, "文件验签 "+sigID, photoAtt)
	if !strings.Contains(got, "验签通过") {
		t.Fatalf("old signature should still verify after key deletion: %q", got)
	}
}
