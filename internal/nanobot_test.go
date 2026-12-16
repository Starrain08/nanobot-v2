package nb_test

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func newBot(t *testing.T, fp *fakeplatform.Platform) *nb.Bot {
	t.Helper()
	dir := t.TempDir()
	b, err := nb.New(nb.Config{
		AppID: "1000", Secret: "s3cret", BaseURL: fp.URL(), DataDir: dir, Transport: "none",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func drain(t *testing.T, b *nb.Bot) []map[string]interface{} {
	t.Helper()
	var out []map[string]interface{}
	for {
		select {
		case raw := <-b.Events():
			var m map[string]interface{}
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("bad event json: %v", err)
			}
			out = append(out, m)
		default:
			return out
		}
	}
}

func TestGroupEventSynthesis(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)

	if err := b.Feed(fakeplatform.Event("G1", "U1", "hello <@U2> world", "MSG_A")); err != nil {
		t.Fatalf("Feed: %v", err)
	}
	evs := drain(t, b)
	if len(evs) != 1 {
		t.Fatalf("want 1 event, got %d", len(evs))
	}
	ev := evs[0]
	if ev["post_type"] != "message" || ev["message_type"] != "group" {
		t.Fatalf("bad envelope: %v", ev)
	}
	if ev["group_id"].(float64) == 0 || ev["user_id"].(float64) == 0 {
		t.Fatalf("ids not mapped: %v", ev)
	}
	// GROUP_AT means the bot was mentioned: an at-segment for self must exist.
	segs := ev["message"].([]interface{})
	if segs[0].(map[string]interface{})["type"] != "at" {
		t.Fatalf("missing synthetic at segment: %v", segs)
	}
	// The <@U2> mention becomes a second at segment.
	var atCount int
	for _, s := range segs {
		if s.(map[string]interface{})["type"] == "at" {
			atCount++
		}
	}
	if atCount < 2 {
		t.Fatalf("mention not converted, at count=%d", atCount)
	}
}

func TestSendUsesPassiveWindowAndIncrementsSeq(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A"))
	drain(t, b)

	ctx := context.Background()
	oid := "G1"
	for i := 1; i <= 3; i++ {
		if _, err := b.SendGroup(ctx, oid, message.Message{message.Text("m" + itoa(i))}); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	reqs := fp.Requests()
	var bodies []map[string]interface{}
	for _, r := range reqs {
		if strings.HasSuffix(r.Path, "/messages") {
			var m map[string]interface{}
			_ = json.Unmarshal(r.Body, &m)
			bodies = append(bodies, m)
		}
	}
	if len(bodies) != 3 {
		t.Fatalf("want 3 sends, got %d", len(bodies))
	}
	for i, body := range bodies {
		if body["msg_id"] != "MSG_A" {
			t.Fatalf("send %d: msg_id=%v", i, body["msg_id"])
		}
		if int(body["msg_seq"].(float64)) != i+1 {
			t.Fatalf("send %d: msg_seq=%v", i, body["msg_seq"])
		}
	}
}

func TestPassiveWindowExhaustion(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	_ = b.Feed(fakeplatform.Event("G2", "U1", "hi", "MSG_B"))
	drain(t, b)

	ctx := context.Background()
	// 本地票据按官方上界 50 预留；真实的 5 次限制由服务端 40034128 判定。
	fp.SendInterceptor = func(n int, _ fakeplatform.Request) *fakeplatform.SendResult {
		if n >= 6 {
			return &fakeplatform.SendResult{Status: 200, Body: map[string]interface{}{
				"err_code": 40034128, "message": "被动回复时间或者次数超过限制",
			}}
		}
		return nil
	}
	for i := 0; i < 5; i++ {
		if _, err := b.SendGroup(ctx, "G2", message.Message{message.Text("x")}); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if _, err := b.SendGroup(ctx, "G2", message.Message{message.Text("x")}); err == nil {
		t.Fatalf("6th send should fail: %v", err)
	} else if !errors.Is(err, nb.ErrNoReplyWindow) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestProactiveGrantUnlocksSending(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	// No inbound event at all, but the owner allowed proactive push.
	b.Caps().SetProactive(nb.SceneGroup, "G3", true)
	if _, err := b.SendGroup(context.Background(), "G3", message.Message{message.Text("push")}); err != nil {
		t.Fatalf("proactive send: %v", err)
	}
}

func TestIDMapPersists(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "idmap.json")
	m1, err := nb.OpenIDMap(path)
	if err != nil {
		t.Fatal(err)
	}
	first := m1.IID("group", "OPENID_X")
	if err := m1.Close(); err != nil {
		t.Fatal(err)
	}
	m2, err := nb.OpenIDMap(path)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	if got := m2.IID("group", "OPENID_X"); got != first {
		t.Fatalf("id changed across restart: %d != %d", got, first)
	}
	if oid, ok := m2.OID(first); !ok || oid != "OPENID_X" {
		t.Fatalf("reverse lookup failed: %q %v", oid, ok)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("map file missing: %v", err)
	}
}

func TestWebhookValidationSignature(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)

	payload := []byte(`{"op":13,"d":{"plain_token":"Arq0D5A61EgUu4OxUvOp","event_ts":"1725442341"}}`)
	var p nb.Payload
	if err := json.Unmarshal(payload, &p); err != nil {
		t.Fatal(err)
	}
	out, err := b.CallbackValidation(&p)
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	var resp struct {
		PlainToken string `json:"plain_token"`
		Signature  string `json:"signature"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.PlainToken != "Arq0D5A61EgUu4OxUvOp" {
		t.Fatalf("plain_token mismatch")
	}
	seed := strings.Repeat("s3cret", 6)[:ed25519.SeedSize]
	priv := ed25519.NewKeyFromSeed([]byte(seed))
	want := hex.EncodeToString(ed25519.Sign(priv, []byte("1725442341Arq0D5A61EgUu4OxUvOp")))
	if resp.Signature != want {
		t.Fatalf("signature mismatch\n got %s\nwant %s", resp.Signature, want)
	}
}

func TestGroupBanMapsToRestrictChatSetting(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	_ = b.Feed(fakeplatform.Event("G4", "U1", "hi", "MSG_C"))
	drain(t, b)

	ctx := context.Background()
	gid := b.IDs().IID("group", "G4")
	uid := b.IDs().IID("member", "U1")

	resp, _ := b.CallAPI(ctx, zero.APIRequest{
		Action: "set_group_ban",
		Params: zero.Params{"group_id": gid, "user_id": uid, "duration": int64(600)},
	})
	if resp.RetCode != 0 {
		t.Fatalf("set_group_ban failed: %d %s", resp.RetCode, resp.Wording)
	}
	var found bool
	for _, r := range fp.Requests() {
		if strings.HasSuffix(r.Path, "/restrict_chat_setting") && r.Method == "POST" {
			found = true
			var body struct {
				Members []struct {
					Op           string `json:"op"`
					MemberOpenID string `json:"member_openid"`
					MuteExpireAt string `json:"mute_expire_at"`
				} `json:"members"`
			}
			if err := json.Unmarshal(r.Body, &body); err != nil {
				t.Fatalf("bad mute body: %v", err)
			}
			if len(body.Members) != 1 || body.Members[0].Op != "add" || body.Members[0].MemberOpenID != "U1" {
				t.Fatalf("unexpected mute body: %s", string(r.Body))
			}
		}
	}
	if !found {
		t.Fatalf("restrict_chat_setting was never called")
	}
}

func TestUnsupportedActionIsExplicit(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	resp, err := b.CallAPI(context.Background(), zero.APIRequest{Action: "send_poke", Params: zero.Params{}})
	if err == nil {
		t.Fatalf("expected error")
	}
	if resp.RetCode != 1404 {
		t.Fatalf("retcode = %d, want 1404", resp.RetCode)
	}
	if !strings.Contains(resp.Wording, "unsupported") {
		t.Fatalf("wording = %q", resp.Wording)
	}
}

func TestGroupMembersPaging(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	members, err := b.GroupMembers(context.Background(), "G_OPENID_TEST")
	if err != nil {
		t.Fatalf("GroupMembers: %v", err)
	}
	if len(members) != 2 {
		t.Fatalf("want 2 members, got %d", len(members))
	}
}

func itoa(i int) string {
	return string(rune('0' + i))
}
