package cybercat_test

// Per-group isolation check.
//
// cybercat separates a user's cat by group: the table name is
// "group" + ctx.Event.GroupID. The identity unification changed only *person*
// ids (member/user/guild_user → person), group ids are untouched, so one person
// must still have one independent cat per group.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	zero "github.com/wdvxdr1123/ZeroBot"
	_ "modernc.org/sqlite"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"

	_ "github.com/FloatTech/NanoBot/v2/plugin"
	_ "github.com/FloatTech/NanoBot/v2/plugin/cybercat"
)

type catHarness struct {
	bot *nb.Bot
	fp  *fakeplatform.Platform
	n   int
}

func newCatHarness(t *testing.T) *catHarness {
	t.Helper()
	dbPath := filepath.Join("data", "cybercat", "catdata.db")
	_ = os.Remove(dbPath)

	fp := fakeplatform.New()
	t.Cleanup(fp.Close)
	bot, err := nb.New(nb.Config{
		AppID: "9500", Secret: "s3cret", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = bot.Close() })

	zero.Run(&zero.Config{
		CommandPrefix:  "",
		NickName:       []string{"nanobot"},
		Driver:         []zero.Driver{nb.NewDriver(bot)},
		MaxProcessTime: 5 * time.Second,
	})
	time.Sleep(200 * time.Millisecond)
	return &catHarness{bot: bot, fp: fp}
}

// say feeds one command and collects every message the plugin produces.
// A text+image reply is split into two platform messages by the base, so the
// helper waits for the first message and then for a short idle gap.
func (h *catHarness) say(t *testing.T, group, user, text string) string {
	t.Helper()
	// The plugin uses ctxext.DefaultSingle keyed by user id, so two commands from
	// the same person cannot run concurrently — wait for the previous one to end.
	time.Sleep(300 * time.Millisecond)
	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(group, user, "member", text, fmt.Sprintf("MSG_C%d", h.n))); err != nil {
		t.Fatalf("feed %q: %v", text, err)
	}

	var out strings.Builder
	collect := func(r fakeplatform.Request) {
		var body struct {
			Content  string `json:"content"`
			Markdown struct {
				Content string `json:"content"`
			} `json:"markdown"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if body.Content != "" {
			out.WriteString(body.Content)
		} else {
			out.WriteString(body.Markdown.Content)
		}
	}
	select {
	case r := <-h.fp.Sent:
		collect(r)
	case <-time.After(6 * time.Second):
		t.Fatalf("no reply for %q", text)
	}
	for {
		select {
		case r := <-h.fp.Sent:
			collect(r)
		case <-time.After(300 * time.Millisecond):
			return out.String()
		}
	}
}

// insertCat writes one cat row directly, the way the plugin would after a purchase.
// Picurl is a QQ temp-image URL so the status reply stays text-only (no download).
func insertCat(t *testing.T, table, uid, name string) {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join("data", "cybercat", "catdata.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	_, err = db.Exec(`INSERT INTO "`+table+`"
		(User, Name, Type, Satiety, Mood, Weight, LastTime, Work, ArenaTime, Food, Picurl)
		VALUES (?, ?, '猫娘', 100, 100, 5, ?, 1, 0, 20, 'https://gchat.qpic.cn/fake')`,
		uid, name, time.Now().Unix())
	if err != nil {
		t.Fatalf("insert cat into %s: %v", table, err)
	}
}

func countRows(t *testing.T, table string) int {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join("data", "cybercat", "catdata.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM "` + table + `"`).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// TestCatIsPerGroupDespiteUnifiedPersonID is the regression the user asked about:
// one person, one id, but two independent cats in two groups.
func TestCatIsPerGroupDespiteUnifiedPersonID(t *testing.T) {
	h := newCatHarness(t)

	const user = "U_PERSON"
	gid1 := h.bot.IDs().IID("group", "G1")
	gid2 := h.bot.IDs().IID("group", "G2")
	uid := int64(h.bot.IDs().IID("member", user)) // normalizes to the person id
	table1 := fmt.Sprintf("group%d", gid1)
	table2 := fmt.Sprintf("group%d", gid2)

	// Both groups start with no cat; hitting the command creates each table.
	if got := h.say(t, "G1", user, "猫猫状态"); !strings.Contains(got, "还没有属于你的主子") {
		t.Fatalf("G1 initial reply = %q", got)
	}
	if got := h.say(t, "G2", user, "猫猫状态"); !strings.Contains(got, "还没有属于你的主子") {
		t.Fatalf("G2 initial reply = %q", got)
	}

	// Give the person a cat in G1 only.
	insertCat(t, table1, fmt.Sprint(uid), "橘座")
	// No avatar cache + a QQ temp-image Picurl keeps the reply text-only: the
	// plugin skips the image instead of downloading one, so the fake platform
	// receives exactly one message per command.

	if got := h.say(t, "G1", user, "猫猫状态"); !strings.Contains(got, "橘座") {
		t.Fatalf("G1 should see the cat, got %q", got)
	}
	if got := h.say(t, "G2", user, "猫猫状态"); !strings.Contains(got, "还没有属于你的主子") {
		t.Fatalf("G2 must NOT see G1's cat, got %q", got)
	}

	// The two tables are independent and keyed by different group ids.
	if gid1 == gid2 {
		t.Fatal("group ids collided")
	}
	if n := countRows(t, table1); n != 1 {
		t.Fatalf("table %s rows = %d, want 1", table1, n)
	}
	if n := countRows(t, table2); n != 0 {
		t.Fatalf("table %s rows = %d, want 0", table2, n)
	}

	// And the user really does have a single person id now.
	if h.bot.IDs().IID("user", user) != uid {
		t.Fatal("private-chat id differs from the group id; identity is not unified")
	}
	t.Logf("gid1=%d gid2=%d uid=%d", gid1, gid2, uid)
}
