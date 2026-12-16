package nb

// 回复撤回能力：引用索引 → 真实消息 ID 的解析 + 结构化引用段。

import (
	"encoding/json"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
)

var recallEvSeq atomic.Int64

func feedRawGroupMsg(t *testing.T, b *Bot, eventType string, body string) map[string]interface{} {
	t.Helper()
	raw := []byte(`{"id":"EV_` + fmt.Sprint(recallEvSeq.Add(1)) + `","op":0,"s":1,"t":"` + eventType + `","d":` + body + `}`)
	if err := b.Feed(raw); err != nil {
		t.Fatal(err)
	}
	evs := drainEvents(b)
	for _, m := range evs {
		if m["post_type"] == "message" && m["message_type"] == "group" {
			return m
		}
	}
	return nil
}

func msgSegments(m map[string]interface{}) []map[string]interface{} {
	raw, _ := json.Marshal(m["message"])
	var segs []map[string]interface{}
	_ = json.Unmarshal(raw, &segs)
	return segs
}

func quotedSeg(m map[string]interface{}) map[string]interface{} {
	for _, s := range msgSegments(m) {
		if s["type"] == "quoted" {
			d, _ := s["data"].(map[string]interface{})
			return d
		}
	}
	return nil
}

func TestQuoteResolvesByRefIdx(t *testing.T) {
	b := newCapsTestBot(t)
	target := feedRawGroupMsg(t, b, "GROUP_MESSAGE_CREATE", `{"id":"MSG_TARGET","group_openid":"G_Q","content":"违规内容",`+
		`"timestamp":"2026-12-16T10:00:00+08:00","message_type":0,`+
		`"author":{"member_openid":"U1","username":"甲"},`+
		`"message_scene":{"source":"default","ext":["msg_idx=REFIDX_TARGET"]}}`)
	if target == nil {
		t.Fatal("target event missing")
	}
	quoted := feedRawGroupMsg(t, b, "GROUP_MESSAGE_CREATE", `{"id":"MSG_QUOTE","group_openid":"G_Q","content":"撤回",`+
		`"timestamp":"2026-12-16T10:00:10+08:00","message_type":103,`+
		`"author":{"member_openid":"U2","username":"管理员","member_role":"admin"},`+
		`"message_scene":{"source":"default","ext":["ref_msg_idx=REFIDX_TARGET","msg_idx=REFIDX_Q"]},`+
		`"msg_elements":[{"msg_idx":"REFIDX_TARGET","message_type":0,"content":"违规内容",`+
		`"author":{"member_openid":"U1","username":"甲"}}]}`)
	if quoted == nil {
		t.Fatal("quote event missing")
	}
	q := quotedSeg(quoted)
	if q == nil || q["resolved"] != "1" {
		t.Fatalf("quoted seg = %v", q)
	}
	if q["msg_id"] != "MSG_TARGET" || q["id"] == "" {
		t.Fatalf("target mismatch: %v (target=%v)", q, target)
	}
	mid, err := strconv.ParseInt(q["id"].(string), 10, 64)
	if oid, ok := b.ids.OID(mid); err != nil || !ok || oid != "MSG_TARGET" {
		t.Fatalf("quoted id %v does not map to MSG_TARGET", q["id"])
	}
	if q["author"] != "U1" {
		t.Fatalf("author = %v", q["author"])
	}
}

func TestQuoteFallsBackToAuthorAndContent(t *testing.T) {
	b := newCapsTestBot(t)
	target := feedRawGroupMsg(t, b, "GROUP_MESSAGE_CREATE", `{"id":"MSG_T2","group_openid":"G_Q2","content":"一模一样的话",`+
		`"timestamp":"2026-12-16T10:00:00+08:00","message_type":0,`+
		`"author":{"member_openid":"U1","username":"甲"}}`)
	quoted := feedRawGroupMsg(t, b, "GROUP_MESSAGE_CREATE", `{"id":"MSG_Q2","group_openid":"G_Q2","content":"帮我撤回",`+
		`"timestamp":"2026-12-16T10:00:10+08:00","message_type":103,`+
		`"author":{"member_openid":"U2","username":"管理员","member_role":"admin"},`+
		`"message_scene":{"source":"default","ext":["ref_msg_idx=REFIDX_UNKNOWN"]},`+
		`"msg_elements":[{"msg_idx":"REFIDX_UNKNOWN","content":"一模一样的话",`+
		`"author":{"member_openid":"U1","username":"甲"}}]}`)
	_ = target
	q := quotedSeg(quoted)
	if q == nil || q["resolved"] != "1" || q["msg_id"] != "MSG_T2" {
		t.Fatalf("fallback quote = %v", q)
	}
}

func TestQuoteUnresolvedMarksZero(t *testing.T) {
	b := newCapsTestBot(t)
	quoted := feedRawGroupMsg(t, b, "GROUP_MESSAGE_CREATE", `{"id":"MSG_Q3","group_openid":"G_Q3","content":"撤回",`+
		`"timestamp":"2026-12-16T10:00:10+08:00","message_type":103,`+
		`"author":{"member_openid":"U2","username":"管理员","member_role":"admin"},`+
		`"message_scene":{"source":"default","ext":["ref_msg_idx=REFIDX_NONE"]},`+
		`"msg_elements":[{"msg_idx":"REFIDX_NONE","content":"从没见过的消息",`+
		`"author":{"member_openid":"U9","username":"乙"}}]}`)
	q := quotedSeg(quoted)
	if q == nil || q["resolved"] != "0" {
		t.Fatalf("quoted seg = %v", q)
	}
}

func TestOutgoingMessageQuoteResolvesViaRefIdx(t *testing.T) {
	b := newCapsTestBot(t)
	gid := b.ids.IID("group", "G_Q4")
	mid := b.accept(SceneGroup, "G_Q4", &SentMessage{ID: "ROBOT_SENT", ExtInfo: &MessageExtInfo{RefIdx: "REFIDX_OUT"}},
		&MessagePost{Content: "机器人说的话"})
	quoted := feedRawGroupMsg(t, b, "GROUP_MESSAGE_CREATE", `{"id":"MSG_Q4","group_openid":"G_Q4","content":"撤回",`+
		`"timestamp":"2026-12-16T10:00:10+08:00","message_type":103,`+
		`"author":{"member_openid":"U2","username":"管理员","member_role":"admin"},`+
		`"message_scene":{"source":"default","ext":["ref_msg_idx=REFIDX_OUT"]},`+
		`"msg_elements":[{"msg_idx":"REFIDX_OUT","content":"机器人说的话"}]}`)
	q := quotedSeg(quoted)
	if q == nil || q["resolved"] != "1" || q["id"] != fmt.Sprintf("%d", mid) || q["msg_id"] != "ROBOT_SENT" {
		t.Fatalf("outgoing quote = %v (mid=%d gid=%d)", q, mid, gid)
	}
}
