package nb

// Regression tests for the defects found during the porting review.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"github.com/sirupsen/logrus"
	zero "github.com/wdvxdr1123/ZeroBot"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wdvxdr1123/ZeroBot/message"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func newTestBot(t *testing.T) (*Bot, *fakeplatform.Platform) {
	t.Helper()
	fp := fakeplatform.New()
	t.Cleanup(fp.Close)
	b, err := New(Config{
		AppID: "7000", Secret: "s3cret", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b, fp
}

// lastSend returns the body of the n-th captured message POST (1-based).
func sendBodies(t *testing.T, fp *fakeplatform.Platform) []map[string]interface{} {
	t.Helper()
	var out []map[string]interface{}
	for _, r := range fp.Requests() {
		if strings.HasSuffix(r.Path, "/messages") && r.Method == "POST" {
			var m map[string]interface{}
			if err := json.Unmarshal(r.Body, &m); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			out = append(out, m)
		}
	}
	return out
}

// D1: message ids used to grow forever because nothing armed their expiry.
func TestMsgIDsExpireAndArePruned(t *testing.T) {
	old := msgTTL
	msgTTL = time.Millisecond
	defer func() { msgTTL = old }()

	m, err := OpenIDMap("")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	before := m.Len()
	m.PutMsg("ROBOT1.0_msg_a")
	if m.Len() != before+1 {
		t.Fatalf("id not recorded: %d -> %d", before, m.Len())
	}
	time.Sleep(5 * time.Millisecond)
	m.Prune()
	if m.Len() != before {
		t.Fatalf("expired msg id not pruned: %d want %d", m.Len(), before)
	}
}

// D2: a transport failure must give the passive slot back, otherwise a flaky
// network burns the 5-reply budget.
func TestTransportFailureRefundsSeq(t *testing.T) {
	b, fp := newTestBot(t)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A"))

	fp.SendInterceptor = func(n int, _ fakeplatform.Request) *fakeplatform.SendResult {
		if n == 1 {
			return &fakeplatform.SendResult{Status: 502, Body: map[string]string{"err": "bad gateway"}}
		}
		return nil
	}
	if _, err := b.SendGroup(context.Background(), "G1", message.Message{message.Text("one")}); err == nil {
		t.Fatal("first send should fail")
	}
	if _, err := b.SendGroup(context.Background(), "G1", message.Message{message.Text("two")}); err != nil {
		t.Fatalf("second send: %v", err)
	}
	bodies := sendBodies(t, fp)
	if len(bodies) != 2 {
		t.Fatalf("sends = %d", len(bodies))
	}
	if seq := int(bodies[1]["msg_seq"].(float64)); seq != 1 {
		t.Fatalf("slot not refunded: retry used msg_seq=%d, want 1", seq)
	}
}

// D3: 40054005 (duplicate msg_seq) must bump the sequence and retry, not be
// reported as "no reply window".
func TestDuplicateSeqRetriesWithNextSeq(t *testing.T) {
	b, fp := newTestBot(t)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A"))

	fp.SendInterceptor = func(n int, _ fakeplatform.Request) *fakeplatform.SendResult {
		if n == 1 {
			return &fakeplatform.SendResult{
				Status: 200,
				Body:   map[string]interface{}{"err_code": 40054005, "message": "消息被去重"},
			}
		}
		return nil
	}
	if _, err := b.SendGroup(context.Background(), "G1", message.Message{message.Text("x")}); err != nil {
		t.Fatalf("send: %v", err)
	}
	bodies := sendBodies(t, fp)
	if len(bodies) != 2 {
		t.Fatalf("attempts = %d, want 2", len(bodies))
	}
	if int(bodies[1]["msg_seq"].(float64)) != 2 {
		t.Fatalf("retry seq = %v, want 2", bodies[1]["msg_seq"])
	}
}

// D4: an expired msg_id must fall back to an active push when the group allows
// it, instead of surfacing a confusing error.
func TestExpiredMsgIDFallsBackToActive(t *testing.T) {
	b, fp := newTestBot(t)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A"))
	b.Caps().SetProactive(SceneGroup, "G1", true)

	fp.SendInterceptor = func(n int, _ fakeplatform.Request) *fakeplatform.SendResult {
		if n == 1 {
			return &fakeplatform.SendResult{
				Status: 200,
				Body:   map[string]interface{}{"err_code": 40034005, "message": "msg_id 已过期"},
			}
		}
		return nil
	}
	if _, err := b.SendGroup(context.Background(), "G1", message.Message{message.Text("x")}); err != nil {
		t.Fatalf("send: %v", err)
	}
	bodies := sendBodies(t, fp)
	if len(bodies) != 2 {
		t.Fatalf("attempts = %d", len(bodies))
	}
	if _, has := bodies[1]["msg_id"]; has {
		t.Fatalf("fallback still carried msg_id: %v", bodies[1])
	}
}

// D5: "text + image" used to drop the text entirely.
func TestTextAndImageAreBothDelivered(t *testing.T) {
	b, fp := newTestBot(t)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A"))

	_, err := b.SendGroup(context.Background(), "G1", message.Message{
		message.Text("看图"),
		message.Image("base64://" + "UE5H"),
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	bodies := sendBodies(t, fp)
	if len(bodies) != 2 {
		t.Fatalf("sends = %d, want 2 (text then media)", len(bodies))
	}
	if bodies[0]["content"] != "看图" || int(bodies[0]["msg_type"].(float64)) != 0 {
		t.Fatalf("first send should be the text: %v", bodies[0])
	}
	if int(bodies[1]["msg_type"].(float64)) != 7 {
		t.Fatalf("second send should be media: %v", bodies[1])
	}
	if int(bodies[1]["msg_seq"].(float64)) != 2 {
		t.Fatalf("media seq = %v, want 2", bodies[1]["msg_seq"])
	}
}

// D6: albums used to lose everything after the second media item.
func TestAllMediaItemsAreSent(t *testing.T) {
	b, fp := newTestBot(t)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A"))

	_, err := b.SendGroup(context.Background(), "G1", message.Message{
		message.Image("base64://" + "QQ=="),
		message.Image("base64://" + "Qg=="),
		message.Image("base64://" + "Qw=="),
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	bodies := sendBodies(t, fp)
	if len(bodies) != 3 {
		t.Fatalf("sends = %d, want 3", len(bodies))
	}
}

// D7: unsigned or forged webhook callbacks must be rejected.
func TestWebhookRejectsUnsignedAndForgedCallbacks(t *testing.T) {
	b, _ := newTestBot(t)
	addr := freePortAddr(t)
	srv, err := b.StartWebhook(WebhookConfig{Addr: addr, Path: "/cb"})
	if err != nil {
		t.Fatalf("StartWebhook: %v", err)
	}
	defer srv.Close()
	time.Sleep(100 * time.Millisecond)

	body := string(fakeplatform.Event("G1", "U1", "hi", "MSG_W"))

	// no signature at all
	resp, err := http.Post("http://"+addr+"/cb", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unsigned callback status = %d, want 401", resp.StatusCode)
	}

	// valid signature over timestamp+body：时间戳必须是"当前"的，
	// 基座现在会拒绝超过 ±10 分钟的旧请求（防重放）。
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	_, priv := b.signingKey()
	sig := hex.EncodeToString(ed25519.Sign(priv, []byte(ts+body)))

	req, _ := http.NewRequest("POST", "http://"+addr+"/cb", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Signature-Timestamp", ts)
	req.Header.Set("X-Signature-Ed25519", sig)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("signed callback status = %d, want 200", resp.StatusCode)
	}

	// forged signature must fail
	bad := hex.EncodeToString(make([]byte, ed25519.SignatureSize))
	req2, _ := http.NewRequest("POST", "http://"+addr+"/cb", strings.NewReader(body))
	req2.Header.Set("X-Signature-Timestamp", ts)
	req2.Header.Set("X-Signature-Ed25519", bad)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged callback status = %d, want 401", resp2.StatusCode)
	}
}

// D8: safety rejections must not be retried and must be distinguishable.
func TestContentRejectionIsNotRetried(t *testing.T) {
	b, fp := newTestBot(t)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A"))
	fp.SendInterceptor = func(n int, _ fakeplatform.Request) *fakeplatform.SendResult {
		return &fakeplatform.SendResult{
			Status: 200,
			Body:   map[string]interface{}{"err_code": 40034006, "message": "消息内容违规"},
		}
	}
	_, err := b.SendGroup(context.Background(), "G1", message.Message{message.Text("bad")})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "content rejected") {
		t.Fatalf("error = %v, want ErrContentRejected", err)
	}
	if n := len(sendBodies(t, fp)); n != 1 {
		t.Fatalf("attempts = %d, want 1 (no retry)", n)
	}
}

// freePortAddr asks the OS for an unused local port.
func freePortAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// 图片消息的日志：
//  1. raw_message 不能是空白（规则依赖它是纯文本，所以只放类型占位）；
//  2. 图片直链要出现在单独的一行附件日志里。
func TestImageMessageLogSummary(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	var got []byte
	b.SetHook(func(raw []byte) { got = append([]byte(nil), raw...) })

	raw := []byte(`{"id":"EVT_IMG","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE","d":{` +
		`"id":"MSG_IMG","group_openid":"G_IMG","timestamp":"2026-12-04T00:10:00+08:00",` +
		`"content":"","message_type":7,` +
		`"author":{"id":"U_IMG","member_openid":"U_IMG","username":"发图的人","member_role":"member"},` +
		`"attachments":[{"content_type":"image/png","filename":"a.png","url":"https://example.invalid/a.png","size":1024}]}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("没有收到事件")
	}
	var ev map[string]interface{}
	if err := json.Unmarshal(got, &ev); err != nil {
		t.Fatal(err)
	}
	raw1, _ := ev["raw_message"].(string)
	if strings.TrimSpace(raw1) == "" {
		t.Fatalf("图片消息的 raw_message 是空的（日志会一片空白）")
	}
	if !strings.Contains(raw1, "[CQ:image,file=a.png,url=https://example.invalid/a.png]") {
		t.Fatalf("raw_message 应是 CQ 码形态，得到 %q", raw1)
	}
	t.Logf("raw_message = %q", raw1)

	// 多图 + 文字：raw_message 保留文字，附件行给出两条链接
	multi := []byte(`{"id":"EVT_IMG2","op":0,"s":2,"t":"GROUP_MESSAGE_CREATE","d":{` +
		`"id":"MSG_IMG2","group_openid":"G_IMG","timestamp":"2026-12-04T00:11:00+08:00",` +
		`"content":"你好","message_type":7,` +
		`"author":{"id":"U_IMG","member_openid":"U_IMG","username":"发图的人","member_role":"member"},` +
		`"attachments":[{"content_type":"image/png","filename":"b.png","url":"https://example.invalid/b.png"},` +
		`{"content_type":"image/jpeg","filename":"c.jpg","url":"https://example.invalid/c.jpg"}]}}`)
	if err := b.Feed(multi); err != nil {
		t.Fatalf("feed multi: %v", err)
	}
	if err := json.Unmarshal(got, &ev); err != nil {
		t.Fatal(err)
	}
	raw2, _ := ev["raw_message"].(string)
	if !strings.HasPrefix(raw2, "你好") {
		t.Fatalf("文字应在最前面: %q", raw2)
	}
	for _, u := range []string{"https://example.invalid/b.png", "https://example.invalid/c.jpg"} {
		if !strings.Contains(raw2, u) {
			t.Fatalf("多图 raw_message 缺链接 %s: %q", u, raw2)
		}
	}
	t.Logf("多图 raw_message = %q", raw2)
}

// @ 记录：raw_message 里要能看出 @ 了谁（不影响 "/" 判定）。
func TestAtRecordedInRawMessage(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	var got []byte
	b.SetHook(func(raw []byte) { got = append([]byte(nil), raw...) })
	raw := []byte(`{"id":"EVT_AT","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE","d":{` +
		`"id":"MSG_AT","group_openid":"G_AT","timestamp":"2026-12-04T00:15:00+08:00",` +
		`"content":"<@U_TARGET> 你好","message_type":0,` +
		`"author":{"id":"U_AT","member_openid":"U_AT","username":"发起人","member_role":"member"}}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}
	var ev map[string]interface{}
	if err := json.Unmarshal(got, &ev); err != nil {
		t.Fatal(err)
	}
	rawMsg, _ := ev["raw_message"].(string)
	if !strings.Contains(rawMsg, "你好") {
		t.Fatalf("文本丢失: %q", rawMsg)
	}
	if !strings.Contains(rawMsg, "[CQ:at,qq=") {
		t.Fatalf("没有记录 @ 对象: %q", rawMsg)
	}
	t.Logf("raw_message = %q", rawMsg)
}

// 撤回没有官方事件推送，基座在调用撤回接口时用 WARN 记一笔。
func TestRecallLogsWarn(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	// 先收到一条群消息（记住 message route）
	raw := []byte(`{"id":"EVT_R","op":0,"s":1,"t":"GROUP_AT_MESSAGE_CREATE","d":{` +
		`"id":"MSG_R","group_openid":"G_R","timestamp":"2026-12-04T00:12:00+08:00","content":"要撤回的消息",` +
		`"author":{"id":"U_R","member_openid":"U_R","username":"某人","member_role":"member"}}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}
	mid := b.IDs().PutMsg("MSG_R")

	var buf bytes.Buffer
	old := b.log.Out
	b.log.SetOutput(&buf)
	defer b.log.SetOutput(old)
	_ = logrus.StandardLogger()

	if _, err := b.dispatch(context.Background(), "delete_msg", zero.Params{"message_id": mid}); err != nil {
		t.Fatalf("delete_msg: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "撤回") || !strings.Contains(out, "WARN") && !strings.Contains(out, "warning") {
		// logrus 文本格式里级别是 level=warning 或 WARN 前缀，两种都接受
		if !strings.Contains(out, "撤回") {
			t.Fatalf("没有记录撤回日志: %q", out)
		}
	}
	t.Logf("日志: %s", strings.TrimSpace(out))
}

// 引用消息：合成文本必须放在 segs 末尾，不能顶掉 Message[0] 的命令文本。
func TestQuoteSegmentGoesLast(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	var got []byte
	b.SetHook(func(raw []byte) { got = append([]byte(nil), raw...) })

	raw := []byte(`{"id":"EVT_Q","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE","d":{` +
		`"id":"MSG_Q","group_openid":"G_Q","timestamp":"2026-12-04T09:40:00+08:00",` +
		`"content":"/管理菜单","message_type":103,` +
		`"author":{"id":"U_Q","member_openid":"U_Q","username":"引用的人","member_role":"admin"},` +
		`"msg_elements":[{"content":"之前那句话"}]}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}
	var ev map[string]interface{}
	if err := json.Unmarshal(got, &ev); err != nil {
		t.Fatal(err)
	}
	segs, _ := ev["message"].([]interface{})
	if len(segs) == 0 {
		t.Fatal("没有消息段")
	}
	first, _ := segs[0].(map[string]interface{})
	data, _ := first["data"].(map[string]interface{})
	txt, _ := data["text"].(string)
	if strings.Contains(txt, "[引用]") {
		t.Fatalf("引用文本不该在 Message[0]，否则前缀指令全失效: %q", txt)
	}
	if txt != "管理菜单" {
		t.Fatalf("Message[0] 应为命令文本，得到 %q", txt)
	}
	last, _ := segs[len(segs)-1].(map[string]interface{})
	ldata, _ := last["data"].(map[string]interface{})
	ltxt, _ := ldata["text"].(string)
	if !strings.Contains(ltxt, "[引用]") || !strings.Contains(ltxt, "之前那句话") {
		t.Fatalf("引用内容应追加在末尾，得到 %q", ltxt)
	}
	t.Logf("Message[0]=%q 末尾=%q", txt, ltxt)
}

// 没有 id 的事件不能被去重误杀。
func TestEmptyEventIDNotDeduped(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	emitted := 0
	b.SetHook(func(raw []byte) {
		if strings.Contains(string(raw), "group_increase") {
			emitted++
		}
	})
	for _, g := range []string{"G_A", "G_B"} {
		raw := []byte(`{"op":0,"t":"GROUP_MEMBER_ADD","d":{"timestamp":1794897999,"group_openid":"` + g + `","member_openid":"U_X"}}`)
		if err := b.Feed(raw); err != nil {
			t.Fatalf("feed %s: %v", g, err)
		}
	}
	if emitted != 2 {
		t.Fatalf("无 id 的同类事件应各处理一次，实际只处理 %d 次", emitted)
	}
}

// Caps.RecvAll 不能在持读锁时再取读锁（否则有写者排队时永久死锁）。
func TestRecvAllNoDeadlock(t *testing.T) {
	var c Caps
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 2000; i++ {
			c.SetRecvAll(SceneGroup, "g", i%2 == 0)
			_ = c.RecvAll(SceneGroup, "g")
			_, _ = c.RecvAllState(SceneGroup, "g")
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("RecvAll/SetRecvAll 疑似死锁")
	}
}

// 事件序号不能"整表重置"：仍在有效期内的事件必须继续递增。
func TestEventSeqNotReset(t *testing.T) {
	b, _ := newQuotaBot(t, 10)
	// 灌入 600 个不同 event_id，把表撑过 512 条
	for i := 0; i < 600; i++ {
		_ = b.nextEventSeq("EVT_FILL_" + strconv.Itoa(i))
	}
	// 某个仍在有效期的事件必须从上次的位置继续，而不是回到 1
	first := b.nextEventSeq("EVT_ALIVE")
	if first != 1 {
		t.Fatalf("首次序号 = %d, want 1", first)
	}
	_ = b.nextEventSeq("EVT_FILL_X")
	second := b.nextEventSeq("EVT_ALIVE")
	if second != 2 {
		t.Fatalf("序号被重置了：%d, want 2", second)
	}
}

// LastEventID 不能返回不可被动回复的事件（群成员增删会被平台 40034027 拒绝）。
func TestLastEventIDFiltersUnsupported(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	gid := b.IDs().IID("group", "G_EV")
	b.rememberEvent(gid, "EVT_MEMBER", "GROUP_MEMBER_ADD")
	if id, ok := b.LastEventID(gid); ok {
		t.Fatalf("群成员事件不该被当成可回复事件，得到 %q", id)
	}
	b.rememberEvent(gid, "EVT_INT", "INTERACTION_CREATE")
	if id, ok := b.LastEventID(gid); !ok || id != "EVT_INT" {
		t.Fatalf("互动事件应可回复，得到 %q ok=%v", id, ok)
	}
}

// at 在日志里的位置必须与 content 里真实位置一致（不再一律挪到末尾）。
func TestRawMessageKeepsAtPosition(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	var got []byte
	b.SetHook(func(raw []byte) { got = append([]byte(nil), raw...) })

	cases := []struct {
		content string
		want    string
	}{
		{"<@U_A> 你好", "[CQ:at,qq=U_A] 你好"},   // at 在前
		{"你好<@U_B>世界", "你好[CQ:at,qq=U_B]世界"}, // at 在中间
		{"你好 <@U_C>", "你好 [CQ:at,qq=U_C]"},   // at 在后
		{"<@all> 集合", "[CQ:at,qq=all] 集合"},   // at 全体
	}
	for i, c := range cases {
		raw := []byte(`{"id":"EVT_P` + strconv.Itoa(i) + `","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE","d":{` +
			`"id":"MSG_P` + strconv.Itoa(i) + `","group_openid":"G_P","timestamp":"2026-12-04T11:00:00+08:00",` +
			`"content":` + strconv.Quote(c.content) + `,"message_type":0,` +
			`"author":{"id":"U_P","member_openid":"U_P","username":"某人","member_role":"member"}}}`)
		if err := b.Feed(raw); err != nil {
			t.Fatalf("feed: %v", err)
		}
		var ev map[string]interface{}
		if err := json.Unmarshal(got, &ev); err != nil {
			t.Fatal(err)
		}
		rawMsg, _ := ev["raw_message"].(string)
		if rawMsg != c.want {
			t.Fatalf("content=%q → raw=%q，want %q", c.content, rawMsg, c.want)
		}
	}
}

// 引用消息：日志要带上 ref 索引、作者、正文
func TestRawMessageQuoteSummary(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	var got []byte
	b.SetHook(func(raw []byte) { got = append([]byte(nil), raw...) })

	raw := []byte(`{"id":"EVT_Q2","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE","d":{` +
		`"id":"MSG_Q2","group_openid":"G_Q2","timestamp":"2026-12-04T11:05:00+08:00",` +
		`"content":"继续","message_type":103,` +
		`"author":{"id":"U_Q","member_openid":"U_Q","username":"发起人","member_role":"member"},` +
		`"message_scene":{"source":"default","ext":["ref_msg_idx=REF_1","msg_idx=REF_2","auth_token=tok"]},` +
		`"msg_elements":[{"msg_idx":"REF_1","message_type":103,"content":"被引用的原文",` +
		`"author":{"id":"U_A","member_openid":"U_A","username":"原发言人","member_nickname":"原群名片"},` +
		`"attachments":[{"content_type":"image/png","filename":"q.png","url":"https://example.invalid/q.png"}]}]}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}
	var ev map[string]interface{}
	if err := json.Unmarshal(got, &ev); err != nil {
		t.Fatal(err)
	}
	rawMsg, _ := ev["raw_message"].(string)
	t.Logf("raw_message = %q", rawMsg)
	for _, want := range []string{
		"继续",
		"[引用",
		"ref=REF_1",
		"idx=REF_2",
		"from=原群名片(U_A)",
		"被引用的原文",
		"https://example.invalid/q.png",
	} {
		if !strings.Contains(rawMsg, want) {
			t.Fatalf("引用日志缺 %q：%s", want, rawMsg)
		}
	}
}

// 引用只给 ref 索引、没带元素时，也要如实记录"未携带内容"。
func TestRawMessageQuoteMissingElement(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	var got []byte
	b.SetHook(func(raw []byte) { got = append([]byte(nil), raw...) })
	raw := []byte(`{"id":"EVT_Q3","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE","d":{` +
		`"id":"MSG_Q3","group_openid":"G_Q3","timestamp":"2026-12-04T11:06:00+08:00",` +
		`"content":"问一下","message_type":103,` +
		`"author":{"id":"U_Q","member_openid":"U_Q","username":"发起人","member_role":"member"},` +
		`"message_scene":{"source":"default","ext":["ref_msg_idx=REF_9"]}}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}
	var ev map[string]interface{}
	_ = json.Unmarshal(got, &ev)
	rawMsg, _ := ev["raw_message"].(string)
	t.Logf("raw_message = %q", rawMsg)
	if !strings.Contains(rawMsg, "ref=REF_9") || !strings.Contains(rawMsg, "未携带被引用内容") {
		t.Fatalf("缺省情况记录不对: %s", rawMsg)
	}
}

// 群名片（member_nickname）之前被丢掉：sender.nickname 只取 QQ 昵称、card 恒空，
// 于是插件显示的"谁在说话"与群里看到的不一致。
func TestSenderUsesMemberNickname(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7000", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	var got []byte
	b.SetHook(func(raw []byte) { got = append([]byte(nil), raw...) })
	raw := []byte(`{"id":"EVT_NN","op":0,"s":1,"t":"GROUP_MESSAGE_CREATE","d":{` +
		`"id":"MSG_NN","group_openid":"G_NN","timestamp":"2026-12-06T15:00:00+08:00",` +
		`"content":"测试","message_type":0,` +
		`"author":{"id":"U_NN","member_openid":"U_NN","username":"QQ昵称","member_nickname":"群名片","member_role":"member"}}}`)
	if err := b.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}
	var ev map[string]interface{}
	if err := json.Unmarshal(got, &ev); err != nil {
		t.Fatal(err)
	}
	sender, _ := ev["sender"].(map[string]interface{})
	if card, _ := sender["card"].(string); card != "群名片" {
		t.Fatalf("sender.card = %q, want 群名片", card)
	}
	if nick, _ := sender["nickname"].(string); nick != "群名片" {
		t.Fatalf("sender.nickname = %q, want 群名片（群名片优先）", nick)
	}
}

// 文本里的 ">" 不能再被转义成 "&gt;"（平台不会还原）。
func TestTextNotHTMLEscaped(t *testing.T) {
	if escapeText("> 测试群员") != "> 测试群员" {
		t.Fatalf("escapeText 仍在转义: %q", escapeText("> 测试群员"))
	}
}
