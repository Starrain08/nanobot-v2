package e2e_test

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	zero "github.com/wdvxdr1123/ZeroBot"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"

	_ "github.com/FloatTech/NanoBot/v2/plugin/testmode"
)

// TestPluginRoundTrip drives a real ZeroBot engine (with the unchanged echo
// plugin) through the official adapter and asserts the exact HTTP body the
// platform would receive.
func TestPluginRoundTrip(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()

	bot, err := nb.New(nb.Config{
		AppID: "2000", Secret: "s3cret", BaseURL: fp.URL(), DataDir: t.TempDir(),
		Transport: "none",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer bot.Close()

	zero.Run(&zero.Config{
		NickName:       []string{"nanobot"},
		Driver:         []zero.Driver{nb.NewDriver(bot)},
		MaxProcessTime: 5 * time.Second,
	})
	time.Sleep(200 * time.Millisecond) // let Listen subscribe

	if err := bot.Feed(fakeplatform.Event("G_E2E", "U_E2E", "echo hello e2e", "MSG_E1")); err != nil {
		t.Fatalf("Feed: %v", err)
	}

	select {
	case r := <-fp.Sent:
		var body map[string]interface{}
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if body["content"] != "hello e2e" {
			t.Fatalf("content = %v", body["content"])
		}
		if body["msg_id"] != "MSG_E1" {
			t.Fatalf("msg_id = %v (passive reply must quote the trigger)", body["msg_id"])
		}
		if int(body["msg_seq"].(float64)) != 1 {
			t.Fatalf("msg_seq = %v", body["msg_seq"])
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no reply reached the platform")
	}
}

// TestWebhookValidation exercises the op=13 handshake over real HTTP.
func TestWebhookValidation(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()

	addr := freeAddr(t)
	bot, err := nb.New(nb.Config{
		AppID: "2001", Secret: "test_secret_value", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer bot.Close()

	srv, err := bot.StartWebhook(nb.WebhookConfig{Addr: addr, Path: "/cb"})
	if err != nil {
		t.Fatalf("StartWebhook: %v", err)
	}
	defer srv.Close()
	time.Sleep(100 * time.Millisecond)

	body := `{"op":13,"d":{"plain_token":"tok","event_ts":"1725442341"}}`
	resp, err := http.Post("http://"+addr+"/cb", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	var v struct {
		PlainToken string `json:"plain_token"`
		Signature  string `json:"signature"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("verify response: %v (%s)", err, raw)
	}
	if v.PlainToken != "tok" || len(v.Signature) != 128 {
		t.Fatalf("bad verification response: %s", raw)
	}
}

// TestWebhookDispatchDeliversEvent checks that op=0 is ACKed with op=12 and the
// event still reaches the kernel.
func TestWebhookDispatchDeliversEvent(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	addr := freeAddr(t)

	bot, err := nb.New(nb.Config{
		AppID: "2002", Secret: "s3cret", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer bot.Close()
	srv, err := bot.StartWebhook(nb.WebhookConfig{Addr: addr, Path: "/cb"})
	if err != nil {
		t.Fatalf("StartWebhook: %v", err)
	}
	defer srv.Close()
	time.Sleep(100 * time.Millisecond)

	// Callbacks must be signed (X-Signature-Ed25519 over timestamp+body).
	body := string(fakeplatform.Event("G_W", "U_W", "hi", "MSG_W"))
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	seed := strings.Repeat("s3cret", 6)[:ed25519.SeedSize]
	priv := ed25519.NewKeyFromSeed([]byte(seed))
	req, _ := http.NewRequest("POST", "http://"+addr+"/cb", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Signature-Timestamp", ts)
	req.Header.Set("X-Signature-Ed25519", hex.EncodeToString(ed25519.Sign(priv, []byte(ts+body))))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(raw), `"op":12`) {
		t.Fatalf("dispatch must be ACKed with op 12, got %s", raw)
	}
	select {
	case rawEv := <-bot.Events():
		if !strings.Contains(string(rawEv), `"message_type":"group"`) {
			t.Fatalf("unexpected synthesized event: %s", rawEv)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("event never reached the kernel")
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

var _ = fmt.Sprintf
