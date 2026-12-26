package nb

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func quoteTestEvent(t *testing.T, b *Bot, evID string, d map[string]interface{}) map[string]interface{} {
	t.Helper()
	raw, err := json.Marshal(map[string]interface{}{"id": evID, "op": 0, "s": 1, "t": "GROUP_MESSAGE_CREATE", "d": d})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Feed(raw); err != nil {
		t.Fatal(err)
	}
	evs := drainEvents(b)
	for _, m := range evs {
		if m["post_type"] == "message" && m["message_type"] == "group" {
			return m
		}
	}
	t.Fatalf("no group message event emitted for %s", evID)
	return nil
}

func quoteSummaryText(t *testing.T, ev map[string]interface{}) string {
	t.Helper()
	for _, s := range msgSegments(ev) {
		if s["type"] != "text" {
			continue
		}
		if d, ok := s["data"].(map[string]interface{}); ok && d["quote_summary"] == "1" {
			return d["text"].(string)
		}
	}
	return ""
}

func TestQuoteParallelMessageAndOnlyMatchedElement(t *testing.T) {
	b := newCapsTestBot(t)
	target := quoteTestEvent(t, b, "EV_QT1", map[string]interface{}{
		"id": "MSG_TARGET_1", "group_openid": "G_QF", "content": "被引用的原文",
		"message_type": 0, "timestamp": "2026-12-26T15:12:00+08:00",
		"author":        map[string]interface{}{"member_openid": "U1", "username": "甲"},
		"message_scene": map[string]interface{}{"source": "default", "ext": []string{"msg_idx=REF_TARGET"}},
	})
	if target == nil {
		t.Fatal("target missing")
	}
	quoted := quoteTestEvent(t, b, "EV_QT2", map[string]interface{}{
		"id": "MSG_QUOTE_1", "group_openid": "G_QF", "content": " 回复",
		"message_type": 103, "timestamp": "2026-12-26T15:12:05+08:00",
		"author":        map[string]interface{}{"member_openid": "U2", "username": "乙"},
		"message_scene": map[string]interface{}{"source": "default", "ext": []string{"ref_msg_idx=REF_TARGET", "msg_idx=REF_QUOTE"}},
		"msg_elements": []interface{}{
			map[string]interface{}{"msg_idx": "REF_TARGET", "message_type": 103, "content": "被引用的原文"},
			map[string]interface{}{"msg_idx": "REF_OTHER", "message_type": 0, "content": "不该拼接的另一元素"},
		},
		"parallel_message": map[string]interface{}{"msg_nodes": []interface{}{
			map[string]interface{}{"content": "被引用的原文", "message_type": 0},
		}},
	})
	if quoted["orig_message_type"] != float64(103) || quoted["is_forward"] != false {
		t.Fatalf("orig_message_type/is_forward = %v/%v", quoted["orig_message_type"], quoted["is_forward"])
	}
	if quoted["parallel_message"] == nil {
		t.Fatal("parallel_message should be emitted")
	}
	q := quotedSeg(quoted)
	if q == nil || q["resolved"] != "1" || q["msg_id"] != "MSG_TARGET_1" || q["orig_type"] != "0" {
		t.Fatalf("quoted seg = %v", q)
	}
	summary := quoteSummaryText(t, quoted)
	if !strings.Contains(summary, "被引用的原文") || strings.Contains(summary, "不该拼接的另一元素") {
		t.Fatalf("quote_summary should contain only matched element: %q", summary)
	}
	raw := quoted["raw_message"].(string)
	if strings.Contains(raw, "不该拼接的另一元素") {
		t.Fatalf("raw_message leaked another msg_element: %q", raw)
	}
	if !strings.Contains(raw, "type=0") {
		t.Fatalf("raw quote summary should use original type from parallel_message: %q", raw)
	}
}

func TestQuoteImageResolvesByAttachmentFingerprint(t *testing.T) {
	b := newCapsTestBot(t)
	imgAtt := map[string]interface{}{
		"content_type": "image/png", "filename": "pic.png", "width": 100, "height": 50,
		"size": 1234, "url": "https://example.invalid/pic.png?rkey=original",
	}
	orig := quoteTestEvent(t, b, "EV_QI1", map[string]interface{}{
		"id": "MSG_IMG_ORIG", "group_openid": "G_QF_IMG", "content": "", "message_type": 0,
		"timestamp":     "2026-12-26T15:17:00+08:00",
		"author":        map[string]interface{}{"member_openid": "U_IMG", "username": "图片发送者"},
		"message_scene": map[string]interface{}{"source": "default", "ext": []string{"msg_idx=REF_IMG_ORIG"}},
		"attachments":   []interface{}{imgAtt},
	})
	if orig["attachments"] == nil {
		t.Fatal("image attachments missing")
	}
	quoted := quoteTestEvent(t, b, "EV_QI2", map[string]interface{}{
		"id": "MSG_IMG_QUOTE", "group_openid": "G_QF_IMG", "content": "引用测试回复-引用图片消息",
		"message_type": 103, "timestamp": "2026-12-26T15:18:00+08:00",
		"author":        map[string]interface{}{"member_openid": "U2", "username": "引用者"},
		"message_scene": map[string]interface{}{"source": "default", "ext": []string{"ref_msg_idx=REF_IMG_OTHER_INDEX"}},
		"msg_elements": []interface{}{map[string]interface{}{
			"msg_idx": "REF_IMG_OTHER_INDEX", "message_type": 103, "content": "",
			"attachments": []interface{}{map[string]interface{}{
				"content_type": "image/png", "filename": "pic.png", "width": 100, "height": 50,
				"size": 1234, "url": "https://example.invalid/pic.png?rkey=reissued",
			}},
		}},
		"parallel_message": map[string]interface{}{"msg_nodes": []interface{}{
			map[string]interface{}{"content": "[图片]", "message_type": 7},
		}},
	})
	q := quotedSeg(quoted)
	if q == nil || q["resolved"] != "1" || q["msg_id"] != "MSG_IMG_ORIG" || q["author"] != "U_IMG" || q["orig_type"] != "7" {
		t.Fatalf("image quote should resolve by attachment fingerprint with orig_type=7: %v", q)
	}
	atts, _ := q["attachments"].(string)
	if !strings.Contains(atts, "reissued") || !strings.Contains(atts, "pic.png") {
		t.Fatalf("quoted attachments should preserve reissued URL: %q", atts)
	}
	if !strings.Contains(quoted["raw_message"].(string), "[CQ:image,file=pic.png,url=") {
		t.Fatalf("raw_message missing quoted image CQ: %q", quoted["raw_message"])
	}
}

func TestForwardTranscriptNodesAndQuoteForwardResolution(t *testing.T) {
	b := newCapsTestBot(t)
	forwardContent := "[群聊的聊天记录]\n" +
		"=== 消息 1 ===\n[消息内容] 第一条转发内容\n[发送者] 星雨\n\n" +
		"=== 消息 2 ===\n[消息内容] 第二条转发内容\n[发送者] 空之梦\n[关联消息]\n--- 第1条 ---\n    [消息内容] 被嵌套引用的内容\n    [消息类型] 引用消息\n"
	fwd := quoteTestEvent(t, b, "EV_FW1", map[string]interface{}{
		"id": "MSG_FWD_ORIG", "group_openid": "G_QF_FWD", "content": forwardContent,
		"message_type": 102, "timestamp": "2026-12-26T15:14:21+08:00",
		"author":        map[string]interface{}{"member_openid": "U_FWD", "username": "空之梦", "member_nickname": "空之梦"},
		"message_scene": map[string]interface{}{"source": "default", "ext": []string{"msg_idx=REF_FORWARD_ORIG"}},
	})
	if fwd["orig_message_type"] != float64(102) || fwd["is_forward"] != true {
		t.Fatalf("forward marker = %v/%v", fwd["orig_message_type"], fwd["is_forward"])
	}
	nodes, ok := fwd["forward_nodes"].([]interface{})
	if !ok || len(nodes) != 2 {
		t.Fatalf("forward_nodes = %v", fwd["forward_nodes"])
	}
	n1 := nodes[0].(map[string]interface{})
	n2 := nodes[1].(map[string]interface{})
	if n1["content"] != "第一条转发内容" || n1["sender"] != "星雨" || n2["content"] != "第二条转发内容" || n2["sender"] != "空之梦" || n2["has_quote"] != true {
		t.Fatalf("parsed forward nodes mismatch: %v", nodes)
	}
	// Quoting a merged-forward card: TMP ref, msg_elements carries reformatted transcript.
	quotedText := "=== 消息 1 ===\n[消息内容] [群聊的聊天记录]\n[消息类型] 引用消息\n[关联消息]\n" +
		"--- 第1条 ---\n    [消息内容] 第一条转发内容\n    [发送者] 星雨\n" +
		"--- 第2条 ---\n    [消息内容] 第二条转发内容\n    [发送者] 空之梦\n    [关联消息]\n    --- 第1条 ---\n        [消息内容] 被嵌套引用的内容\n        [消息类型] 引用消息\n"
	quoted := quoteTestEvent(t, b, "EV_FW2", map[string]interface{}{
		"id": "MSG_FWD_QUOTE", "group_openid": "G_QF_FWD", "content": " 引用测试回复-引用合并转发卡片",
		"message_type": 103, "timestamp": "2026-12-26T15:15:10+08:00",
		"author":        map[string]interface{}{"member_openid": "U2", "username": "引用者"},
		"message_scene": map[string]interface{}{"source": "default", "ext": []string{"ref_msg_idx=TMP_test_uuid", "msg_idx=REF_Q"}},
		"msg_elements":  []interface{}{map[string]interface{}{"content": quotedText, "message_type": 103, "msg_idx": ""}},
		"parallel_message": map[string]interface{}{"msg_nodes": []interface{}{
			map[string]interface{}{"content": "[聊天记录]", "message_type": 0},
		}},
	})
	q := quotedSeg(quoted)
	if q == nil || q["resolved"] != "1" || q["msg_id"] != "MSG_FWD_ORIG" || q["author"] != "U_FWD" || q["is_forward"] != "1" || q["orig_type"] != "0" {
		t.Fatalf("quote forward should resolve by transcript signature: %v", q)
	}
	qnodes, ok := q["forward_nodes"].(string)
	if !ok || !strings.Contains(qnodes, "第一条转发内容") || !strings.Contains(qnodes, "第二条转发内容") {
		t.Fatalf("quoted forward_nodes = %v", q["forward_nodes"])
	}
	if summary := quoteSummaryText(t, quoted); !strings.HasPrefix(summary, "[引用] === 消息 1 ===") || !strings.Contains(summary, "第一条转发内容") {
		t.Fatalf("quote_summary forward = %q", summary)
	}
	if raw := quoted["raw_message"].(string); !strings.Contains(raw, "forward=1") || !strings.Contains(raw, "type=0") {
		t.Fatalf("raw quote forward marker missing: %q", raw)
	}

	// A normal text that merely looks like a transcript must not be marked as forward.
	spoof := quoteTestEvent(t, b, "EV_FW3", map[string]interface{}{
		"id": "MSG_SPOOF", "group_openid": "G_QF_FWD", "content": "[群聊的聊天记录]\n=== 消息 1 ===\n[消息内容] 伪造\n[发送者] 甲\n",
		"message_type": 0, "timestamp": "2026-12-26T15:16:00+08:00",
		"author": map[string]interface{}{"member_openid": "U3", "username": "丙"},
	})
	if spoof["is_forward"] != false || spoof["orig_message_type"] != float64(0) || spoof["forward_nodes"] != nil {
		t.Fatalf("normal text must not be treated as forward: orig=%v is_forward=%v nodes=%v", spoof["orig_message_type"], spoof["is_forward"], spoof["forward_nodes"])
	}
}

func TestQuoteLongTranscriptTruncatedAndMarked(t *testing.T) {
	b := newCapsTestBot(t)
	long := strings.Repeat("长", 2500)
	quoted := quoteTestEvent(t, b, "EV_QL1", map[string]interface{}{
		"id": "MSG_LONG_Q", "group_openid": "G_QF_LONG", "content": "长引用回复", "message_type": 103,
		"timestamp":     "2026-12-26T15:19:00+08:00",
		"author":        map[string]interface{}{"member_openid": "U2", "username": "引用者"},
		"message_scene": map[string]interface{}{"source": "default", "ext": []string{"ref_msg_idx=REF_LONG"}},
		"msg_elements":  []interface{}{map[string]interface{}{"msg_idx": "REF_LONG", "message_type": 103, "content": long}},
	})
	q := quotedSeg(quoted)
	if q == nil || q["resolved"] != "0" || q["text_truncated"] != "1" || q["text_length"] != "2500" {
		t.Fatalf("quoted long markers = %v", q)
	}
	summary := quoteSummaryText(t, quoted)
	if !strings.Contains(summary, "引用内容过长，已截断") || strings.Contains(summary, long) {
		t.Fatalf("long quote_summary not truncated: len=%d", len([]rune(summary)))
	}
	raw := quoted["raw_message"].(string)
	if !strings.Contains(raw, "引用内容过长，已截断") || strings.Contains(raw, long) {
		t.Fatalf("long raw_message not truncated: %q", raw[:min(len(raw), 200)])
	}
}

func TestForwardMediaAttachmentsAndQuoteResolution(t *testing.T) {
	b := newCapsTestBot(t)
	// Real 2026-12-26 capture shape: attachment-only nodes have no [消息内容];
	// image carries URL/尺寸/大小, file carries only 文件名/大小.
	origContent := "[群聊的聊天记录]\n" +
		"=== 消息 1 ===\n[发送者] 空之梦\n[附件1] 类型:图片 文件名:shot.png 尺寸:1493x1000 大小:202.0KB URL:https://example.invalid/shot.png?rkey=orig\n\n" +
		"=== 消息 2 ===\n[发送者] 空之梦\n[附件1] 类型:文件 文件名:转发测试文件.txt 大小:49B\n"
	fwd := quoteTestEvent(t, b, "EV_FM1", map[string]interface{}{
		"id": "MSG_MEDIA_FWD", "group_openid": "G_QF_MEDIA", "content": origContent, "message_type": 102,
		"timestamp":     "2026-12-26T15:52:03+08:00",
		"author":        map[string]interface{}{"member_openid": "U_FM", "username": "空之梦"},
		"message_scene": map[string]interface{}{"source": "default", "ext": []string{"msg_idx=REF_MEDIA_FWD"}},
	})
	nodes, ok := fwd["forward_nodes"].([]interface{})
	if !ok || len(nodes) != 2 {
		t.Fatalf("forward_nodes = %v", fwd["forward_nodes"])
	}
	n1 := nodes[0].(map[string]interface{})
	n2 := nodes[1].(map[string]interface{})
	if n1["sender"] != "空之梦" || n1["content"] != "" {
		t.Fatalf("node1 = %v", n1)
	}
	a1s, _ := n1["attachments"].([]interface{})
	if len(a1s) != 1 {
		t.Fatalf("node1 attachments = %v", n1["attachments"])
	}
	a1 := a1s[0].(map[string]interface{})
	if a1["kind"] != "image" || a1["filename"] != "shot.png" || a1["dimensions"] != "1493x1000" || a1["size"] != "202.0KB" || !strings.Contains(a1["url"].(string), "rkey=orig") {
		t.Fatalf("image attachment = %v", a1)
	}
	a2s, _ := n2["attachments"].([]interface{})
	if len(a2s) != 1 {
		t.Fatalf("node2 attachments = %v", n2["attachments"])
	}
	a2 := a2s[0].(map[string]interface{})
	if a2["kind"] != "file" || a2["filename"] != "转发测试文件.txt" || a2["size"] != "49B" {
		t.Fatalf("file attachment = %v", a2)
	}
	if _, has := a2["url"]; has {
		t.Fatalf("file transcript has no URL, got %v", a2["url"])
	}

	// Quote the media forward card: platform reformats it into associated entries;
	// URL query is re-signed, so matching must ignore the signed query.
	quotedContent := "=== 消息 1 ===\n[消息内容] [群聊的聊天记录]\n[消息类型] 引用消息\n[关联消息]\n" +
		"--- 第1条 ---\n    [发送者] 空之梦\n    [附件1] 类型:图片 文件名:shot.png 尺寸:1493x1000 大小:202.0KB URL:https://example.invalid/shot.png?rkey=reissued\n" +
		"--- 第2条 ---\n    [发送者] 空之梦\n    [附件1] 类型:文件 文件名:转发测试文件.txt 大小:49B\n"
	quoted := quoteTestEvent(t, b, "EV_FM2", map[string]interface{}{
		"id": "MSG_MEDIA_QUOTE", "group_openid": "G_QF_MEDIA", "content": " 引用测试回复-引用图片文件合并转发", "message_type": 103,
		"timestamp":        "2026-12-26T15:53:00+08:00",
		"author":           map[string]interface{}{"member_openid": "U2", "username": "引用者"},
		"message_scene":    map[string]interface{}{"source": "default", "ext": []string{"ref_msg_idx=TMP_media_uuid"}},
		"msg_elements":     []interface{}{map[string]interface{}{"content": quotedContent, "message_type": 103, "msg_idx": ""}},
		"parallel_message": map[string]interface{}{"msg_nodes": []interface{}{map[string]interface{}{"content": "[聊天记录]", "message_type": 0}}},
	})
	q := quotedSeg(quoted)
	if q == nil || q["resolved"] != "1" || q["msg_id"] != "MSG_MEDIA_FWD" || q["author"] != "U_FM" || q["is_forward"] != "1" {
		t.Fatalf("media forward quote should resolve by node+attachment signature: %v", q)
	}
	fn, _ := q["forward_nodes"].(string)
	for _, want := range []string{`"kind":"image"`, `"kind":"file"`, `"filename":"shot.png"`, `"filename":"转发测试文件.txt"`, `"dimensions":"1493x1000"`} {
		if !strings.Contains(fn, want) {
			t.Fatalf("quoted forward_nodes missing %s: %s", want, fn)
		}
	}
}

func feedC2CQuoteTest(t *testing.T, b *Bot, evID string, d map[string]interface{}) map[string]interface{} {
	t.Helper()
	raw, _ := json.Marshal(map[string]interface{}{"id": evID, "op": 0, "s": 1, "t": "C2C_MESSAGE_CREATE", "d": d})
	if err := b.Feed(raw); err != nil {
		t.Fatal(err)
	}
	for _, m := range drainEvents(b) {
		if m["post_type"] == "message" && m["message_type"] == "private" {
			return m
		}
	}
	t.Fatalf("no C2C event emitted for %s", evID)
	return nil
}

func TestC2CQuoteSummaryAndOutboundResolution(t *testing.T) {
	b := newCapsTestBot(t)
	uid := b.ids.IID("user", "U_C2C")
	// Bot's own outbound C2C message recorded by accept (same as real runtime).
	botMid := b.accept(SceneC2C, "U_C2C", &SentMessage{ID: "BOT_C2C_SENT", ExtInfo: &MessageExtInfo{RefIdx: "REF_C2C_BOT"}}, &MessagePost{Content: "私聊托管说明"})
	quoted := feedC2CQuoteTest(t, b, "EV_C2C_Q1", map[string]interface{}{
		"id": "MSG_C2C_QUOTE", "content": "C2C引用测试回复", "message_type": 103,
		"timestamp":        "2026-12-26T15:55:23+08:00",
		"author":           map[string]interface{}{"id": "U_C2C", "user_openid": "U_C2C", "username": "空之梦"},
		"message_scene":    map[string]interface{}{"source": "default", "ext": []string{"ref_msg_idx=REF_C2C_BOT", "msg_idx=REF_C2C_Q"}},
		"msg_elements":     []interface{}{map[string]interface{}{"content": "私聊托管说明", "message_type": 103, "msg_idx": "REF_C2C_BOT"}},
		"parallel_message": map[string]interface{}{"msg_nodes": []interface{}{map[string]interface{}{"content": "私聊托管说明", "message_type": 0}}},
	})
	q := quotedSeg(quoted)
	if q == nil || q["resolved"] != "1" || q["id"] != fmt.Sprintf("%d", botMid) || q["msg_id"] != "BOT_C2C_SENT" || q["author"] != "bot" || q["orig_type"] != "0" {
		t.Fatalf("C2C quote of bot message = %v (botMid=%d)", q, botMid)
	}
	if summary := quoteSummaryText(t, quoted); summary != "[引用] 私聊托管说明\n" {
		t.Fatalf("C2C quote_summary = %q", summary)
	}
	if raw := quoted["raw_message"].(string); !strings.Contains(raw, "type=0") || !strings.Contains(raw, "私聊托管说明") {
		t.Fatalf("C2C raw_message quote summary = %q", raw)
	}
	// The quoted event itself is remembered as a C2C recent message for later quotes.
	if _, ok := b.resolveQuotedMessage(c2cRecentKey(uid), quoteQuery{RefIdx: "REF_C2C_Q", Text: "C2C引用测试回复"}); !ok {
		t.Fatal("C2C inbound message not stored in recent cache")
	}
}

func TestC2CForwardTranscriptAndQuotedForwardResolution(t *testing.T) {
	b := newCapsTestBot(t)
	content := "[空之梦和星雨的聊天记录]\n" +
		"=== 消息 1 ===\n[消息内容] C2C引用测试原文-锚点\n[发送者] 空之梦\n\n" +
		"=== 消息 2 ===\n[消息内容] 私聊里托管插件默认静默\n[发送者] 星雨\n\n" +
		"=== 消息 3 ===\n[消息内容] C2C引用测试回复-引用机器人私聊消息\n[发送者] 空之梦\n[关联消息]\n--- 第1条 ---\n    [消息内容] 私聊里托管插件默认静默\n    [消息类型] 引用消息\n"
	fwd := feedC2CQuoteTest(t, b, "EV_C2C_F1", map[string]interface{}{
		"id": "MSG_C2C_FWD", "content": content, "message_type": 102,
		"timestamp":     "2026-12-26T15:57:06+08:00",
		"author":        map[string]interface{}{"id": "U_C2C", "user_openid": "U_C2C", "username": "空之梦"},
		"message_scene": map[string]interface{}{"source": "default", "ext": []string{"msg_idx=REF_C2C_FWD"}},
	})
	if fwd["orig_message_type"] != float64(102) || fwd["is_forward"] != true {
		t.Fatalf("C2C forward markers = %v/%v", fwd["orig_message_type"], fwd["is_forward"])
	}
	if nodes, ok := fwd["forward_nodes"].([]interface{}); !ok || len(nodes) != 3 {
		t.Fatalf("C2C forward_nodes = %v", fwd["forward_nodes"])
	}
	quotedText := "=== 消息 1 ===\n[消息内容] [空之梦和星雨的聊天记录]\n[消息类型] 引用消息\n[关联消息]\n" +
		"--- 第1条 ---\n    [消息内容] C2C引用测试原文-锚点\n    [发送者] 空之梦\n" +
		"--- 第2条 ---\n    [消息内容] 私聊里托管插件默认静默\n    [发送者] 星雨\n" +
		"--- 第3条 ---\n    [消息内容] C2C引用测试回复-引用机器人私聊消息\n    [发送者] 空之梦\n    [关联消息]\n    --- 第1条 ---\n        [消息内容] 私聊里托管插件默认静默\n        [消息类型] 引用消息\n"
	quoted := feedC2CQuoteTest(t, b, "EV_C2C_F2", map[string]interface{}{
		"id": "MSG_C2C_FWD_QUOTE", "content": "C2C引用测试回复-引用合并转发卡片", "message_type": 103,
		"timestamp":        "2026-12-26T15:57:20+08:00",
		"author":           map[string]interface{}{"id": "U_C2C", "user_openid": "U_C2C", "username": "空之梦"},
		"message_scene":    map[string]interface{}{"source": "default", "ext": []string{"ref_msg_idx=TMP_c2c_uuid", "msg_idx=REF_C2C_Q2"}},
		"msg_elements":     []interface{}{map[string]interface{}{"content": quotedText, "message_type": 103, "msg_idx": ""}},
		"parallel_message": map[string]interface{}{"msg_nodes": []interface{}{map[string]interface{}{"content": "[聊天记录]", "message_type": 0}}},
	})
	q := quotedSeg(quoted)
	if q == nil || q["resolved"] != "1" || q["msg_id"] != "MSG_C2C_FWD" || q["author"] != "U_C2C" || q["is_forward"] != "1" || q["orig_type"] != "0" {
		t.Fatalf("C2C quote of forward card = %v", q)
	}
	if fn, ok := q["forward_nodes"].(string); !ok || !strings.Contains(fn, "C2C引用测试原文-锚点") || !strings.Contains(fn, "星雨") {
		t.Fatalf("C2C quoted forward_nodes = %v", q["forward_nodes"])
	}
	if summary := quoteSummaryText(t, quoted); !strings.HasPrefix(summary, "[引用] === 消息 1 ===") || !strings.Contains(summary, "C2C引用测试原文-锚点") {
		t.Fatalf("C2C forward quote_summary = %q", summary)
	}
	if raw := quoted["raw_message"].(string); !strings.Contains(raw, "forward=1") {
		t.Fatalf("C2C forward raw summary = %q", raw)
	}
}

func TestGroupAtEventForwardMetadataAndQuote(t *testing.T) {
	b := newCapsTestBot(t)
	content := "[群聊的聊天记录]\n=== 消息 1 ===\n[消息内容] 仅@事件转发正文\n[发送者] 空之梦\n"
	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EV_AT_FWD", "op": 0, "s": 1, "t": "GROUP_AT_MESSAGE_CREATE",
		"d": map[string]interface{}{
			"id": "MSG_AT_FWD", "group_openid": "G_QF_AT", "content": content, "message_type": 102,
			"timestamp":     "2026-12-26T16:10:00+08:00",
			"author":        map[string]interface{}{"member_openid": "U_AT", "username": "空之梦"},
			"message_scene": map[string]interface{}{"source": "default", "ext": []string{"msg_idx=REF_AT_FWD"}},
		},
	})
	if err := b.Feed(raw); err != nil {
		t.Fatal(err)
	}
	var fwd map[string]interface{}
	for _, m := range drainEvents(b) {
		if m["post_type"] == "message" {
			fwd = m
		}
	}
	if fwd == nil || fwd["orig_message_type"] != float64(102) || fwd["is_forward"] != true {
		t.Fatalf("GROUP_AT_MESSAGE_CREATE forward metadata = %v", fwd)
	}
	quoted := quoteTestEvent(t, b, "EV_AT_Q", map[string]interface{}{
		"id": "MSG_AT_Q", "group_openid": "G_QF_AT", "content": " @星雨 引用回复", "message_type": 103,
		"timestamp":        "2026-12-26T16:10:05+08:00",
		"author":           map[string]interface{}{"member_openid": "U2", "username": "乙"},
		"message_scene":    map[string]interface{}{"source": "default", "ext": []string{"ref_msg_idx=TMP_at", "msg_idx=REF_AT_Q"}},
		"msg_elements":     []interface{}{map[string]interface{}{"content": "=== 消息 1 ===\n[消息内容] [群聊的聊天记录]\n[关联消息]\n--- 第1条 ---\n    [消息内容] 仅@事件转发正文\n    [发送者] 空之梦\n", "message_type": 103}},
		"parallel_message": map[string]interface{}{"msg_nodes": []interface{}{map[string]interface{}{"content": "[聊天记录]", "message_type": 0}}},
	})
	if q := quotedSeg(quoted); q == nil || q["resolved"] != "1" || q["msg_id"] != "MSG_AT_FWD" {
		t.Fatalf("only-at group forward quote = %v", q)
	}
}

func atGroupTestEvent(t *testing.T, b *Bot, evID string, d map[string]interface{}) map[string]interface{} {
	t.Helper()
	raw, _ := json.Marshal(map[string]interface{}{"id": evID, "op": 0, "s": 1, "t": "GROUP_AT_MESSAGE_CREATE", "d": d})
	if err := b.Feed(raw); err != nil {
		t.Fatal(err)
	}
	for _, m := range drainEvents(b) {
		if m["post_type"] == "message" && m["message_type"] == "group" {
			return m
		}
	}
	t.Fatalf("no GROUP_AT event emitted for %s", evID)
	return nil
}

func TestMentionAndContextForwardAndRecentTranscript(t *testing.T) {
	b := newCapsTestBot(t)
	// Real 2026-12-26 capture: in mention_and_context mode, a plain @ text after
	// a merged-forward card arrives as GROUP_AT type=103; msg_elements[].content is
	// the forward transcript tagged "[消息类型] 合并转发消息", with no parallel_message.
	fwdCtx := atGroupTestEvent(t, b, "EV_CTX_FWD", map[string]interface{}{
		"id": "MSG_CTX_FWD", "group_openid": "G_QF_CTX", "content": "  最近10条模式-@触发上下文",
		"message_type": 103, "timestamp": "2026-12-26T17:07:58+08:00",
		"author":        map[string]interface{}{"member_openid": "U1", "username": "空之梦"},
		"message_scene": map[string]interface{}{"source": "default", "ext": []string{"msg_idx=REF_CTX_FWD", "ref_msg_idx=TMP_ctx_uuid"}},
		"msg_elements":  []interface{}{map[string]interface{}{"content": "=== 消息 1 ===\n[消息内容] [群聊的聊天记录]\n[消息类型] 合并转发消息\n[关联消息]\n--- 第1条 ---\n    [消息内容] 恢复全量接收-验证非at普通消息到达\n    [发送者] 空之梦\n"}},
	})
	if segs := msgSegments(fwdCtx); len(segs) == 0 || segs[0]["type"] != "at" {
		t.Fatalf("GROUP_AT event must synthesize leading at segment for ZeroBot: %v", segs)
	}
	q := quotedSeg(fwdCtx)
	if q == nil || q["resolved"] != "0" || q["is_forward"] != "1" || q["orig_type"] != nil {
		t.Fatalf("context forward quoted = %v", q)
	}
	if fn, _ := q["forward_nodes"].(string); !strings.Contains(fn, "恢复全量接收-验证非at普通消息到达") || !strings.Contains(fn, "空之梦") {
		t.Fatalf("context forward_nodes = %v", q["forward_nodes"])
	}
	if raw := fwdCtx["raw_message"].(string); !strings.Contains(raw, "forward=1") || !strings.Contains(raw, "恢复全量接收-验证非at普通消息到达") {
		t.Fatalf("context forward raw_message = %q", raw)
	}
	// Context of plain recent messages uses a header-less "=== 消息 N ===" transcript;
	// it must stay available as quote text without being mislabelled as a forward.
	textCtx := atGroupTestEvent(t, b, "EV_CTX_TEXT", map[string]interface{}{
		"id": "MSG_CTX_TEXT", "group_openid": "G_QF_CTX", "content": "  最近10条模式-二次@触发",
		"message_type": 103, "timestamp": "2026-12-26T17:09:06+08:00",
		"author":        map[string]interface{}{"member_openid": "U1", "username": "空之梦"},
		"message_scene": map[string]interface{}{"source": "default", "ext": []string{"msg_idx=REF_CTX_TEXT", "ref_msg_idx=TMP_ctx_text_uuid"}},
		"msg_elements":  []interface{}{map[string]interface{}{"content": "=== 消息 1 ===\n[消息内容] 最近10条模式-上下文A\n\n=== 消息 2 ===\n[消息内容] 最近10条模式-上下文B\n"}},
	})
	q2 := quotedSeg(textCtx)
	if q2 == nil || q2["resolved"] != "0" || q2["is_forward"] != nil || q2["forward_nodes"] != nil {
		t.Fatalf("recent text context quoted = %v", q2)
	}
	if summary := quoteSummaryText(t, textCtx); !strings.Contains(summary, "最近10条模式-上下文A") || !strings.Contains(summary, "最近10条模式-上下文B") {
		t.Fatalf("recent text context summary = %q", summary)
	}
	if raw := textCtx["raw_message"].(string); !strings.Contains(raw, "最近10条模式-上下文A") || strings.Contains(raw, "forward=1") {
		t.Fatalf("recent text context raw_message = %q", raw)
	}
}
