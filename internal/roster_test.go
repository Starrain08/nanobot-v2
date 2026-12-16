package nb

// 没有白名单时 get_group_member_list 只能靠"说过话的人"兜底，
// 这份缓存必须能跨重启保留，否则每次开机候选池都是空的。

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	zero "github.com/wdvxdr1123/ZeroBot"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func TestGroupMemberListFallsBackToRoster(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	fp.MemberListErr = 40012010 // 真实机器人的情况：无白名单

	b, err := New(Config{
		AppID: "7100", Secret: "s", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	if err := b.Feed(fakeplatform.EventAs("G_R", "U_R1", "member", "hi", "MSG_R1")); err != nil {
		t.Fatal(err)
	}
	drainEvents(b)

	gid := int64(b.IDs().IID("group", "G_R"))
	resp, err := b.CallAPI(context.Background(), zero.APIRequest{
		Action: "get_group_member_list",
		Params: zero.Params{"group_id": gid},
	})
	if err != nil {
		t.Fatalf("member list must degrade to the roster, got error %v", err)
	}
	list := resp.Data.Array()
	if len(list) != 1 {
		t.Fatalf("member list = %v, want the one person who spoke", list)
	}
	if got := list[0].Get("nickname").String(); got != "测试用户" {
		t.Fatalf("nickname = %q", got)
	}
	if got := list[0].Get("user_id").Int(); got == 0 {
		t.Fatal("user_id missing")
	}
}

func TestRosterSurvivesRestart(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	dir := t.TempDir()

	b1, err := New(Config{AppID: "7101", Secret: "s", BaseURL: fp.URL(), DataDir: dir, Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if err := b1.Feed(fakeplatform.EventAs("G_P", "U_P1", "admin", "hi", "MSG_P1")); err != nil {
		t.Fatal(err)
	}
	drainEvents(b1)
	gid := int64(b1.IDs().IID("group", "G_P"))
	uid := int64(b1.IDs().IID("member", "U_P1"))
	if err := b1.Close(); err != nil {
		t.Fatal(err)
	}

	// 重启：新进程（新 Bot）读同一个目录
	b2, err := New(Config{AppID: "7101", Secret: "s", BaseURL: fp.URL(), DataDir: dir, Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer b2.Close()

	members := b2.CachedGroupMembers(gid)
	if len(members) != 1 {
		t.Fatalf("cached members after restart = %v, want the one from before", members)
	}
	if members[0].Nickname != "测试用户" || members[0].Seen.IsZero() {
		t.Fatalf("restored entry = %+v", members[0])
	}
	if members[0].UID != uid {
		t.Fatalf("restored UID = %d, want %d（uid 必须显式带出，不能再借用 Role 字段）", members[0].UID, uid)
	}
	if members[0].Role != "admin" {
		t.Fatalf("restored Role = %q, want admin（Role 不应再被 uid 覆盖）", members[0].Role)
	}
	if got, _ := b2.IDs().OID(uid); got != "U_P1" {
		t.Fatalf("uid %d no longer maps to U_P1 (%q)", uid, got)
	}
}

// TestRosterStoredInSQLite: 花名册要落在 roster.db 里，不再写 roster.json。
func TestRosterStoredInSQLite(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	dir := t.TempDir()

	b, err := New(Config{AppID: "7102", Secret: "s", BaseURL: fp.URL(), DataDir: dir, Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Feed(fakeplatform.EventAs("G_DB", "U_DB1", "member", "hi", "MSG_DB1")); err != nil {
		t.Fatal(err)
	}
	drainEvents(b)
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, "roster.db")); err != nil {
		t.Fatalf("roster.db 不存在: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "roster.json")); !os.IsNotExist(err) {
		t.Fatalf("不应再写 roster.json（err=%v）", err)
	}

	// 直接查库确认行写进去了
	store, err := openRosterStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	all, err := store.loadAll()
	if err != nil {
		t.Fatal(err)
	}
	var total int
	for _, m := range all {
		total += len(m)
	}
	if total == 0 {
		t.Fatal("数据库里没有任何成员")
	}
	if got := all[int64(0)]; got != nil {
		t.Fatalf("不该有 gid=0 的行: %v", got)
	}
}

// TestRosterImportsLegacyJSON: 老版本的 roster.json 要在首次启动时导入数据库，
// 导入后改名归档，别把用户的历史数据丢了。
func TestRosterImportsLegacyJSON(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	dir := t.TempDir()

	legacy := `{"groups":{"2812504033166733834":{"1289755134544724938":{"nickname":"阿米诺斯","card":"","role":"admin","seen":1795333681}}}}`
	if err := os.WriteFile(filepath.Join(dir, "roster.json"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := New(Config{AppID: "7103", Secret: "s", BaseURL: fp.URL(), DataDir: dir, Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	// 内存里也得能用（UID 现在是显式字段，Role 保留真实角色）
	members := b.CachedGroupMembers(2812504033166733834)
	if len(members) != 1 || members[0].Nickname != "阿米诺斯" {
		t.Fatalf("旧 JSON 没有导入内存: %+v", members)
	}
	if members[0].UID != 1289755134544724938 || members[0].Role != "admin" {
		t.Fatalf("旧 JSON 的 uid/role 没带对: %+v", members[0])
	}
	// 库里的 role 要原样保留
	store, err := openRosterStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	all, err := store.loadAll()
	if err != nil {
		t.Fatal(err)
	}
	got, ok := all[2812504033166733834][1289755134544724938]
	if !ok || got.Nickname != "阿米诺斯" || got.Role != "admin" {
		t.Fatalf("导入数据库的内容不对: %+v (ok=%v)", got, ok)
	}
	if _, err := os.Stat(filepath.Join(dir, "roster.json")); !os.IsNotExist(err) {
		t.Fatalf("导入后应把 roster.json 改名归档（err=%v）", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "roster.json.imported")); err != nil {
		t.Fatalf("归档文件不存在: %v", err)
	}
}

// TestRosterPrunesPerGroup: 每个群只保留最近活跃的 maxRosterPerGroup 个成员。
func TestRosterPrunesPerGroup(t *testing.T) {
	store, err := openRosterStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	dirty := map[int64]map[int64]rosterEntry{1: {}}
	for i := 0; i < maxRosterPerGroup+25; i++ {
		dirty[1][int64(i+1)] = rosterEntry{Nickname: "n", Seen: int64(i + 1)}
	}
	if err := store.flush(dirty); err != nil {
		t.Fatal(err)
	}
	n, err := store.count(1)
	if err != nil {
		t.Fatal(err)
	}
	if n != maxRosterPerGroup {
		t.Fatalf("裁剪后 %d 条，want %d", n, maxRosterPerGroup)
	}
	// 最新的那些应当留下
	all, err := store.loadAll()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := all[1][int64(maxRosterPerGroup+25)]; !ok {
		t.Fatal("最新成员被裁掉了")
	}
	if _, ok := all[1][1]; ok {
		t.Fatal("最老的成员应当被裁掉")
	}
}

// TestMemberInfoServedFromRosterAfterRestart 守住"重启后 member_info 仍能答昵称"。
//
// people 是本进程的事件缓存，重启即空；qqwife 的 ctx.CardOrNickName 先调
// get_group_member_info，以前只能拿到空昵称，于是显示成“群友”。花名册是
// (gid, uid) 持久化的，必须优先用它回答。
func TestMemberInfoServedFromRosterAfterRestart(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	dir := t.TempDir()

	b1, err := New(Config{AppID: "7201", Secret: "s", BaseURL: fp.URL(), DataDir: dir, Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if err := b1.Feed(fakeplatform.EventAs("G_MI", "U_MI", "admin", "hi", "MSG_MI")); err != nil {
		t.Fatal(err)
	}
	drainEvents(b1)
	gid := b1.IDs().IID("group", "G_MI")
	uid := b1.IDs().IID("member", "U_MI")
	if err := b1.Close(); err != nil {
		t.Fatal(err)
	}

	b2, err := New(Config{AppID: "7201", Secret: "s", BaseURL: fp.URL(), DataDir: dir, Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	defer b2.Close()
	if _, ok := b2.PersonOf(uid); ok {
		t.Fatal("新进程的 people 不应自带数据（否则测不到花名册兜底）")
	}

	rsp, err := b2.CallAPI(context.Background(), zero.APIRequest{
		Action: "get_group_member_info",
		Params: zero.Params{"group_id": gid, "user_id": uid},
	})
	if err != nil {
		t.Fatalf("CallAPI: %v", err)
	}
	if got := rsp.Data.Get("nickname").String(); got != "测试用户" {
		t.Fatalf("nickname = %q, want 测试用户", got)
	}
	if got := rsp.Data.Get("role").String(); got != "admin" {
		t.Fatalf("role = %q, want admin", got)
	}
}

// TestRosterPerGroupViews 守住"每个群一张只读视图"。
//
// 底层仍是单表 roster，视图 group_<gid> 只用于按群浏览；视图里不能混进
// 其它群的成员。
func TestRosterPerGroupViews(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	dir := t.TempDir()

	b1, err := New(Config{AppID: "7301", Secret: "s", BaseURL: fp.URL(), DataDir: dir, Transport: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if err := b1.Feed(fakeplatform.EventAs("G_VA", "U_VA", "member", "hi", "MSG_VA")); err != nil {
		t.Fatal(err)
	}
	if err := b1.Feed(fakeplatform.EventAs("G_VB", "U_VB", "member", "hi", "MSG_VB")); err != nil {
		t.Fatal(err)
	}
	drainEvents(b1)
	g1 := b1.IDs().IID("group", "G_VA")
	g2 := b1.IDs().IID("group", "G_VB")
	uidB := b1.IDs().IID("member", "U_VB")
	if err := b1.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "roster.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='view' AND name LIKE 'group_%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < 2 {
		t.Fatalf("per-group views = %d, want >= 2", n)
	}

	var name string
	if err := db.QueryRow(fmt.Sprintf(`SELECT nickname FROM "group_%d"`, g1)).Scan(&name); err != nil {
		t.Fatalf("query view group_%d: %v", g1, err)
	}
	if name != "测试用户" {
		t.Fatalf("view nickname = %q, want 测试用户", name)
	}
	var other int
	if err := db.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM "group_%d" WHERE iid = ?`, g1), uidB).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if other != 0 {
		t.Fatalf("view group_%d leaked %d member(s) from group_%d", g1, other, g2)
	}
}
