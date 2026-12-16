package nb

// 全量消息开关的本地判定。

import (
	"context"
	"testing"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

// TestFullMessageEventMarksRecvAll: 收到 GROUP_MESSAGE_CREATE（非 @）就说明群主
// 开了「接收所有消息」，这是普通机器人唯一能正向确认的途径。
func TestFullMessageEventMarksRecvAll(t *testing.T) {
	b, _ := newTestBot(t)
	const oid = "G_FULL"
	gid := int64(b.IDs().IID("group", oid))

	if b.RecvAll(gid) {
		t.Fatal("fresh group must not claim full-message mode")
	}

	// @ 消息不算：它只证明机器人被 @ 到了
	if err := b.Feed(fakeplatform.EventAs(oid, "U1", "member", "hi", "MSG_A1")); err != nil {
		t.Fatal(err)
	}
	drainEvents(b)
	if b.RecvAll(gid) {
		t.Fatal("@ mentions must not imply full-message mode")
	}

	// 全量模式事件
	full := []byte(`{"id":"EVT_F1","op":0,"s":9,"t":"GROUP_MESSAGE_CREATE","d":{
		"id":"MSG_F1","content":"随便聊聊","group_openid":"G_FULL",
		"timestamp":"2026-11-16T18:00:00+08:00",
		"author":{"id":"U2","member_openid":"U2","username":"测试用户","member_role":"member"}}}`)
	if err := b.Feed(full); err != nil {
		t.Fatal(err)
	}
	drainEvents(b)
	if !b.RecvAll(gid) {
		t.Fatal("a GROUP_MESSAGE_CREATE must mark the group as full-message mode")
	}
}

// TestBotStateSyncsRecvSetting: 白名单机器人查 bot_state 时用 recv_msg_setting 覆盖。
func TestBotStateSyncsRecvSetting(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b, err := New(Config{AppID: "7200", Secret: "s", BaseURL: fp.URL(), DataDir: t.TempDir(), Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	gid := int64(b.IDs().IID("group", "G_BS"))
	st, err := b.BotState(context.Background(), "G_BS")
	if err != nil {
		t.Fatalf("BotState: %v", err)
	}
	t.Logf("recv_msg_setting=%q allow_proactive=%v", st.RecvMsgSetting, st.AllowProactiveMsg)
	// fake 平台默认返回 only_mention，所以这里应当是 false
	if b.RecvAll(gid) != (st.RecvMsgSetting == "all") {
		t.Fatalf("RecvAll(%d) does not match recv_msg_setting %q", gid, st.RecvMsgSetting)
	}
}

// TestMsgToggleDrivesRecvAll 锁定交叉验证后的语义：
// GROUP_MSG_RECEIVE/REJECT = 消息接收设置（全量消息）的开关，
// 而不是主动消息授权（授权变更实际走 INTERACTION_CREATE）。
func TestMsgToggleDrivesRecvAll(t *testing.T) {
	b, _ := newTestBot(t)
	const oid = "G_TOGGLE"
	gid := int64(b.IDs().IID("group", oid))

	recv := []byte(`{"id":"EVT_T1","op":0,"s":1,"t":"GROUP_MSG_RECEIVE","d":{"group_openid":"G_TOGGLE","op_member_openid":"U9","timestamp":1794628860}}`)
	if err := b.Feed(recv); err != nil {
		t.Fatal(err)
	}
	drainEvents(b)
	if !b.RecvAll(gid) {
		t.Fatal("GROUP_MSG_RECEIVE 应开启全量消息标记")
	}

	reject := []byte(`{"id":"EVT_T2","op":0,"s":2,"t":"GROUP_MSG_REJECT","d":{"group_openid":"G_TOGGLE","op_member_openid":"U9","timestamp":1794628920}}`)
	if err := b.Feed(reject); err != nil {
		t.Fatal(err)
	}
	drainEvents(b)
	if b.RecvAll(gid) {
		t.Fatal("GROUP_MSG_REJECT 应关闭全量消息标记")
	}

	// 这一对事件不再被当作主动消息授权
	if b.caps.Proactive(SceneGroup, oid) {
		t.Fatal("开关事件不应当授权主动消息")
	}
}
