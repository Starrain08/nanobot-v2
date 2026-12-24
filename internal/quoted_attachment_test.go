package nb

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	zero "github.com/wdvxdr1123/ZeroBot"
)

// 引用一条机器人从未收到过的文件消息：事件应结构化暴露该文件附件 URL。
func TestQuotedFileAttachmentStructured(t *testing.T) {
	b := newCapsTestBot(t)
	ev := feedRawGroupMsg(t, b, "GROUP_MESSAGE_CREATE", `{"id":"MSG_Q_FILE","group_openid":"G_QFILE","content":"探测引用",`+
		`"timestamp":"2026-12-24T19:12:31+08:00","message_type":103,`+
		`"author":{"member_openid":"U_ADMIN","username":"管理员","member_role":"admin"},`+
		`"message_scene":{"source":"default","ext":["ref_msg_idx=REF_OLD_FILE"]},`+
		`"msg_elements":[{"msg_idx":"REF_OLD_FILE","message_type":103,"content":"",`+
		`"attachments":[{"content_type":"file","filename":"old-file.txt","size":96,"url":"https://download.example.invalid/old-file.txt"}]}]}`)
	if ev == nil {
		t.Fatal("quote event missing")
	}
	raw, _ := json.Marshal(ev["quoted_attachments"])
	var atts []Attachment
	if err := json.Unmarshal(raw, &atts); err != nil {
		t.Fatalf("quoted_attachments not decode: %v (%s)", err, raw)
	}
	if len(atts) != 1 || atts[0].ContentType != "file" || atts[0].Filename != "old-file.txt" ||
		atts[0].Size != 96 || atts[0].URL != "https://download.example.invalid/old-file.txt" {
		t.Fatalf("quoted_attachments = %+v", atts)
	}
	// 原消息事件没到过机器人：结构化引用段 resolved=0，但仍带附件。
	q := quotedSeg(ev)
	if q == nil || q["resolved"] != "0" {
		t.Fatalf("quoted segment = %v", q)
	}
	segRaw, _ := q["attachments"].(string)
	if !strings.Contains(segRaw, "old-file.txt") || !strings.Contains(segRaw, "download.example.invalid") {
		t.Fatalf("quoted segment attachments = %q", segRaw)
	}
	// raw_message 仍保留原 CQ 摘要（兼容旧插件）。
	if rm, _ := ev["raw_message"].(string); !strings.Contains(rm, "[CQ:file,name=old-file.txt,url=https://download.example.invalid/old-file.txt]") {
		t.Fatalf("raw_message missing quoted CQ file: %q", rm)
	}
	// 新 helper 读取逻辑与事件字段一致。
	norm, _ := json.Marshal(ev)
	ctx := &zero.Ctx{Event: &zero.Event{RawEvent: gjson.ParseBytes(norm)}}
	got := QuotedAttachments(ctx)
	if len(got) != 1 || got[0].URL != atts[0].URL {
		t.Fatalf("QuotedAttachments() = %+v", got)
	}
	if top := MessageAttachments(ctx); len(top) != 0 {
		t.Fatalf("top-level attachments should be empty, got %+v", top)
	}
}

// 顶层图片/视频/语音/文件附件统一带 url 字段，且事件 attachments 可直接读取。
func TestTopLevelAttachmentSegmentsAndHelper(t *testing.T) {
	b := newCapsTestBot(t)
	ev := feedRawGroupMsg(t, b, "GROUP_MESSAGE_CREATE", `{"id":"MSG_ATT","group_openid":"G_ATT","content":"看图",`+
		`"timestamp":"2026-12-24T19:00:00+08:00","message_type":0,`+
		`"author":{"member_openid":"U1","username":"甲"},`+
		`"attachments":[`+
		`{"content_type":"image/png","filename":"a.png","url":"https://cdn.example.invalid/a.png","width":10,"height":20},`+
		`{"content_type":"video/mp4","filename":"v.mp4","url":"https://cdn.example.invalid/v.mp4"},`+
		`{"content_type":"voice","filename":"voice.silk","url":"https://cdn.example.invalid/voice.silk","voice_wav_url":"https://cdn.example.invalid/voice.wav","asr_refer_text":"你好"},`+
		`{"content_type":"file","filename":"old.txt","size":96,"url":"https://download.example.invalid/old.txt"}]}`)
	if ev == nil {
		t.Fatal("event missing")
	}
	segs := msgSegments(ev)
	byType := map[string]map[string]interface{}{}
	for _, s := range segs {
		if typ, _ := s["type"].(string); typ == "image" || typ == "video" || typ == "record" || typ == "file" {
			d, _ := s["data"].(map[string]interface{})
			byType[typ] = d
		}
	}
	checks := map[string]string{
		"image":  "https://cdn.example.invalid/a.png",
		"video":  "https://cdn.example.invalid/v.mp4",
		"record": "https://cdn.example.invalid/voice.wav",
		"file":   "https://download.example.invalid/old.txt",
	}
	for typ, want := range checks {
		d := byType[typ]
		if d == nil {
			t.Fatalf("missing %s segment: %v", typ, segs)
		}
		if d["url"] != want {
			t.Fatalf("%s segment url = %v, want %s (data=%v)", typ, d["url"], want, d)
		}
	}
	norm, _ := json.Marshal(ev)
	ctx := &zero.Ctx{Event: &zero.Event{RawEvent: gjson.ParseBytes(norm)}}
	got := MessageAttachments(ctx)
	if len(got) != 4 {
		t.Fatalf("MessageAttachments() = %+v, want 4", got)
	}
	if got[2].VoiceWavURL == "" || got[2].ASRReferText != "你好" {
		t.Fatalf("voice metadata lost: %+v", got[2])
	}
	if got[3].Filename != "old.txt" || got[3].Size != 96 {
		t.Fatalf("file metadata lost: %+v", got[3])
	}
	if q := QuotedAttachments(ctx); len(q) != 0 {
		t.Fatalf("unexpected quoted attachments: %+v", q)
	}
}
