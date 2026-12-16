package nb

// Markdown capability tests.
//
// The official schema differs per scene: group/C2C use msg_type=2 and forbid
// `content` alongside `markdown`; the channel endpoint has no `msg_type` field
// at all and allows content+markdown together.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

// mdBody returns the parsed body of the n-th captured send (group or channel).
func sendBodyAt(t *testing.T, fp *fakeplatform.Platform, idx int) map[string]interface{} {
	t.Helper()
	var bodies []map[string]interface{}
	for _, r := range fp.Requests() {
		if r.Method == "POST" && strings.HasSuffix(r.Path, "/messages") {
			var m map[string]interface{}
			if err := json.Unmarshal(r.Body, &m); err != nil {
				t.Fatalf("decode: %v", err)
			}
			bodies = append(bodies, m)
		}
	}
	if idx >= len(bodies) {
		t.Fatalf("only %d sends, want index %d", len(bodies), idx)
	}
	return bodies[idx]
}

// Markdown-only group message: msg_type=2 + markdown.content, no content.
func TestMarkdownGroupOnly(t *testing.T) {
	b, fp := newTestBot(t)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A"))

	if _, err := b.SendGroup(context.Background(), "G1", message.Message{
		MarkdownSegment("## 标题\n\n正文 **粗体**"),
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	body := sendBodyAt(t, fp, 0)
	if int(body["msg_type"].(float64)) != 2 {
		t.Fatalf("msg_type = %v, want 2", body["msg_type"])
	}
	md := body["markdown"].(map[string]interface{})
	if md["content"] != "## 标题\n\n正文 **粗体**" {
		t.Fatalf("markdown.content = %v", md["content"])
	}
	if c, ok := body["content"]; ok && c != "" {
		t.Fatalf("content must be absent for msg_type=2, got %v", c)
	}
}

// text + markdown: the platform rejects content alongside markdown, so the text
// must be delivered as its own message rather than silently dropped.
func TestMarkdownWithTextSplitsIntoTwoMessages(t *testing.T) {
	b, fp := newTestBot(t)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_A"))

	_, err := b.SendGroup(context.Background(), "G1", message.Message{
		message.Text("下面是结果"),
		MarkdownSegment("**结果**: 42"),
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	first := sendBodyAt(t, fp, 0)
	second := sendBodyAt(t, fp, 1)

	if int(first["msg_type"].(float64)) != 0 || first["content"] != "下面是结果" {
		t.Fatalf("first send should be the text: %v", first)
	}
	if int(second["msg_type"].(float64)) != 2 {
		t.Fatalf("second send msg_type = %v, want 2", second["msg_type"])
	}
	if _, has := second["content"]; has {
		t.Fatalf("markdown message must not carry content: %v", second)
	}
	if int(second["msg_seq"].(float64)) != 2 {
		t.Fatalf("seq = %v, want 2", second["msg_seq"])
	}
}

// C2C markdown uses the same msg_type=2 shape.
func TestMarkdownC2C(t *testing.T) {
	b, fp := newTestBot(t)
	_ = b.Feed(fakeplatform.C2CEvent("UO", "hi", "MSG_C"))

	if _, err := b.SendC2C(context.Background(), "UO", message.Message{
		MarkdownSegment("hello **c2c**"),
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	body := sendBodyAt(t, fp, 0)
	if int(body["msg_type"].(float64)) != 2 {
		t.Fatalf("msg_type = %v", body["msg_type"])
	}
	if body["markdown"].(map[string]interface{})["content"] != "hello **c2c**" {
		t.Fatalf("markdown = %v", body["markdown"])
	}
}

// The channel endpoint has no msg_type; it must not be sent there, and the
// markdown must use the channel field set.
func TestMarkdownChannelHasNoMsgType(t *testing.T) {
	b, fp := newTestBot(t)

	resp, err := b.CallAPI(context.Background(), channelReq("CH1", message.Message{
		MarkdownSegment("## 频道 md"),
	}))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if resp.RetCode != 0 {
		t.Fatalf("retcode = %d (%s)", resp.RetCode, resp.Wording)
	}
	body := sendBodyAt(t, fp, 0)
	if _, has := body["msg_type"]; has {
		t.Fatalf("channel payload must not contain msg_type: %v", body)
	}
	md, ok := body["markdown"].(map[string]interface{})
	if !ok || md["content"] != "## 频道 md" {
		t.Fatalf("channel markdown = %v", body)
	}
}

// Channel images are a URL field, not media.file_info; a local/base64 image must
// be rejected explicitly instead of being sent as an invalid payload.
func TestChannelImageRequiresURL(t *testing.T) {
	b, _ := newTestBot(t)

	resp, err := b.CallAPI(context.Background(), channelReq("CH1", message.Message{
		message.Image("base64://UE5H"),
	}))
	if err == nil {
		t.Fatalf("expected an explicit error, got retcode=%d", resp.RetCode)
	}
	if !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("error = %v", err)
	}
}

func channelReq(channelID string, msg message.Message) zero.APIRequest {
	return zero.APIRequest{Action: "send_guild_channel_msg", Params: zero.Params{
		"guild_id": "GUILD1", "channel_id": channelID, "message": msg,
	}}
}
