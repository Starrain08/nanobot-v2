package nb

// The two actions plugins use to resolve a nickname.
//
// get_group_member_info needs a whitelist (40012010) and get_stranger_info does
// not exist in the official API at all, so the base answers both from the event
// stream instead of failing.

import (
	"context"
	"testing"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
	zero "github.com/wdvxdr1123/ZeroBot"
)

func TestStrangerInfoComesFromEventCache(t *testing.T) {
	b, _ := newTestBot(t)
	const oid = "U_NICK"
	if err := b.Feed(fakeplatform.EventAs("G_N", oid, "member", "hi", "MSG_N1")); err != nil {
		t.Fatal(err)
	}
	drainEvents(b)

	uid := int64(b.IDs().IID("member", oid))
	resp, err := b.CallAPI(context.Background(), zero.APIRequest{
		Action: "get_stranger_info",
		Params: zero.Params{"user_id": uid},
	})
	if err != nil {
		t.Fatalf("get_stranger_info must not fail: %v", err)
	}
	if got := resp.Data.Get("nickname").String(); got != "测试用户" {
		t.Fatalf("nickname = %q, want the one from the event", got)
	}
}

func TestGroupMemberInfoComesFromEventCache(t *testing.T) {
	b, _ := newTestBot(t)
	const oid = "U_ADMIN"
	if err := b.Feed(fakeplatform.EventAs("G_M", oid, "admin", "hi", "MSG_M1")); err != nil {
		t.Fatal(err)
	}
	drainEvents(b)

	gid := int64(b.IDs().IID("group", "G_M"))
	uid := int64(b.IDs().IID("member", oid))
	resp, err := b.CallAPI(context.Background(), zero.APIRequest{
		Action: "get_group_member_info",
		Params: zero.Params{"group_id": gid, "user_id": uid},
	})
	if err != nil {
		t.Fatalf("cached get_group_member_info must not call the API: %v", err)
	}
	if got := resp.Data.Get("nickname").String(); got != "测试用户" {
		t.Fatalf("nickname = %q", got)
	}
	if got := resp.Data.Get("role").String(); got != "admin" {
		t.Fatalf("role = %q, want admin", got)
	}
}

// TestNoPermissionIsRecognised: the whitelist error must be detectable so the
// caller degrades quietly instead of logging an error on every sign-in.
func TestNoPermissionIsRecognised(t *testing.T) {
	for _, code := range []int{40012010, 11253} {
		if !isNoPermission(&EmbeddedError{ErrCode: code}) {
			t.Fatalf("err_code %d should count as no-permission", code)
		}
	}
	if isNoPermission(&EmbeddedError{ErrCode: 40054005}) {
		t.Fatal("unrelated error misclassified")
	}
}
