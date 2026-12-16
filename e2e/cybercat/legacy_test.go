package cybercat_test

// Compatibility test against a real ZeroBot-Plugin database backup.
//
// Set CYBERCAT_LEGACY_DB to a copy of the old data/cybercat/catdata.db to run it:
//
//	CYBERCAT_LEGACY_DB=/path/to/catdata.db go test ./e2e/cybercat -run Legacy -v
//
// The old database stores one table per group (`group<QQ号>`) and keys rows by the
// raw QQ number. This base identifies people by hashed openid, so the data is
// readable but not addressable — the test pins down exactly which half holds.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	zero "github.com/wdvxdr1123/ZeroBot"
	_ "modernc.org/sqlite"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func tableNames(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer db.Close()
	rows, err := db.Query("select name from sqlite_master where type='table'")
	if err != nil {
		t.Fatalf("query tables: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, n)
	}
	return out
}

func TestLegacyDatabaseReadableButNotAddressable(t *testing.T) {
	src := os.Getenv("CYBERCAT_LEGACY_DB")
	if src == "" {
		t.Skip("set CYBERCAT_LEGACY_DB to a ZeroBot-Plugin catdata.db")
	}

	dir := filepath.Join("data", "cybercat")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "catdata.db")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read legacy db: %v", err)
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatalf("install legacy db: %v", err)
	}

	before := tableNames(t, dst)
	t.Logf("legacy tables: %d (sample %v)", len(before), before[:min(3, len(before))])

	fp := fakeplatform.New()
	t.Cleanup(fp.Close)
	bot, err := nb.New(nb.Config{
		AppID: "9400", Secret: "s3cret", BaseURL: fp.URL(),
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

	if err := bot.Feed(fakeplatform.EventAs("G1", "U1", "member", "猫猫状态", "MSG_L1")); err != nil {
		t.Fatalf("feed: %v", err)
	}
	var reply string
	select {
	case r := <-fp.Sent:
		var body struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(r.Body, &body)
		reply = body.Content
	case <-time.After(8 * time.Second):
		t.Fatal("no reply")
	}
	t.Logf("reply: %q", reply)

	if contains(reply, "[ERROR]") {
		t.Fatalf("plugin failed on the legacy database: %q", reply)
	}

	// The file opens and the plugin keeps working, but the lookup is keyed by the
	// hashed id, so nothing from the old data is reachable.
	if !contains(reply, "没有属于你的主子") {
		t.Fatalf("expected the legacy rows to be unreachable, got %q", reply)
	}

	after := tableNames(t, dst)
	if len(after) <= len(before) {
		t.Fatalf("expected a new table for this group: before=%d after=%d", len(before), len(after))
	}
	gid := bot.IDs().IID("group", "G1")
	want := fmt.Sprintf("group%d", gid)
	found := false
	for _, n := range after {
		if n == want {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("new table %s not created; tables=%v", want, after[len(after)-3:])
	}
	// Old data must be intact.
	for _, n := range before {
		ok := false
		for _, m := range after {
			if m == n {
				ok = true
				break
			}
		}
		if !ok {
			t.Fatalf("legacy table %s disappeared", n)
		}
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 ||
		indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
