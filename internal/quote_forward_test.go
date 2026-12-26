package nb

import (
	"encoding/json"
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
