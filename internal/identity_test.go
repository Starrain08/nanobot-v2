package nb

// Identity model tests.
//
// Measured 2026-11-13: one bot sees the same openid for a person in every group
// and in private chat, so the base must map one person to one int64 everywhere.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func TestPersonIDSharedAcrossScenes(t *testing.T) {
	m, err := OpenIDMap(filepath.Join(t.TempDir(), "ids.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	const oid = "0123456789ABCDEF0123456789ABCDEF"
	member := m.IID("member", oid)
	if member == 0 {
		t.Fatal("no id allocated")
	}
	for _, kind := range []string{"user", "guild_user", KindPerson} {
		if got := m.IID(kind, oid); got != member {
			t.Fatalf("%s id = %d, want the same as member (%d)", kind, got, member)
		}
	}
	// A different person still gets a different id.
	if other := m.IID("member", "AABBCCDD"); other == member {
		t.Fatal("distinct openids collided")
	}
}

// TestPersonIDMigrationKeepsGroupID: an existing map with per-scene ids must fold
// into the person space while keeping the group id, so plugin data stored under
// it still resolves.
func TestPersonIDMigrationKeepsGroupID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ids.json")
	const oid = "0123456789ABCDEF0123456789ABCDEF"
	entries := []idEntry{
		{Kind: "member", OID: oid, IID: 100000000000000001},
		{Kind: "user", OID: oid, IID: 100000000000000002},
		{Kind: "group", OID: "GROUPOID", IID: 555},
	}
	raw, _ := json.Marshal(entries)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	m, err := OpenIDMap(path)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	if got := m.IID(KindPerson, oid); got != 100000000000000001 {
		t.Fatalf("person id = %d, want the old group id 100000000000000001", got)
	}
	if got := m.IID("user", oid); got != 100000000000000001 {
		t.Fatalf("private chat must now reuse the person id, got %d", got)
	}
	// Group ids must not be folded into the person space.
	if got := m.IID("group", "GROUPOID"); got != 555 {
		t.Fatalf("group id changed to %d", got)
	}
}

// TestEventsCarryTheSameUserIDAcrossScenes is the end-to-end check: a group
// message and a private message from one openid must produce one user_id.
func TestEventsCarryTheSameUserIDAcrossScenes(t *testing.T) {
	b, _ := newTestBot(t)
	const oid = "U_SAME_PERSON"

	if err := b.Feed(fakeplatform.Event("G1", oid, "hi", "MSG_1")); err != nil {
		t.Fatal(err)
	}
	groupEv := drainEvents(b)
	if len(groupEv) != 1 {
		t.Fatalf("group events = %d", len(groupEv))
	}
	groupUID := int64(groupEv[0]["user_id"].(float64))

	if err := b.Feed(fakeplatform.C2CEvent(oid, "hi", "MSG_2")); err != nil {
		t.Fatal(err)
	}
	c2cEv := drainEvents(b)
	if len(c2cEv) != 1 {
		t.Fatalf("c2c events = %d", len(c2cEv))
	}
	c2cUID := int64(c2cEv[0]["user_id"].(float64))

	if groupUID != c2cUID {
		t.Fatalf("group user_id %d != private user_id %d (should be one person)", groupUID, c2cUID)
	}
}

// TestSuperUserIDsFromOpenID covers the config path.
func TestSuperUserIDsFromOpenID(t *testing.T) {
	b, _ := newTestBot(t)
	const oid = "U_OWNER"
	b.cfg.SuperOpenIDs = []string{oid, oid, " "} // duplicates and blanks are ignored

	ids := b.SuperUserIDs()
	if len(ids) != 1 {
		t.Fatalf("super ids = %v, want exactly one", ids)
	}
	if want := b.IDs().IID(KindPerson, oid); ids[0] != want {
		t.Fatalf("super id = %d, want %d", ids[0], want)
	}
}
