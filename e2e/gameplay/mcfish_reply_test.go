package gameplay_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	sql "github.com/FloatTech/sqlite"
)

// 线上截图回归：老用户（免费买竿机会已用完 Equip>3）没有鱼竿时发送
// “进行50次钓鱼”，原回复是 <@openid>请装备鱼竿后钓鱼<nil>：
//   - message.At 在官方群文本里原样显示 <@openid>
//   - 把必然为 nil 的 err 传给 message.Text 渲染出 <nil>
//
// 修复后应走 markdown 真 @，且不出现 <nil> / <@。
func TestMcFishNoRodPromptNoRawMentionOrNil(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_FISH_NOROD_" + suffix
	openID := "U_FISH_NOROD_" + suffix
	uid := h.uid(openID)

	// 预置 fishState.Equip=4：checkEquipFor 返回 false，走“请装备鱼竿后钓鱼”分支。
	db := sql.New("data/McFish/fishdata.db")
	if err := db.Open(time.Hour); err != nil {
		t.Fatalf("open mcfish db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS fishState (ID BIGINT NOT NULL, Duration BIGINT NOT NULL, Fish INTEGER NOT NULL, Equip INTEGER NOT NULL, Curse INTEGER NOT NULL, Bless INTEGER NOT NULL, PRIMARY KEY (ID))`); err != nil {
		_ = db.Close()
		t.Fatalf("create fishState: %v", err)
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO fishState (ID, Duration, Fish, Equip, Curse, Bless) VALUES (?,?,?,?,?,?)`, uid, 0, 0, 4, 0, 0); err != nil {
		_ = db.Close()
		t.Fatalf("seed fishState: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close seed db: %v", err)
	}

	got := h.say(t, group, openID, "进行50次钓鱼", 30*time.Second)
	if !strings.Contains(got, "请装备鱼竿后钓鱼") {
		t.Fatalf("没有命中无鱼竿提示: %q", got)
	}
	if strings.Contains(got, "<nil>") {
		t.Fatalf("回复仍拼接了 nil 错误: %q", got)
	}
	if strings.Contains(got, "<@") {
		t.Fatalf("回复仍使用旧式 <@openid> 文本 @: %q", got)
	}
	wantAt := `<qqbot-at-user id="` + openID + `" />`
	if !strings.Contains(got, wantAt) {
		t.Fatalf("回复没有用 markdown @ 发指令者（want %s）: %q", wantAt, got)
	}
}
