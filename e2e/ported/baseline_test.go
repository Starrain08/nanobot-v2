package ported_test

import "testing"

func TestEchoBaseline(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	got, ok := h.say("ping")
	if !ok {
		t.Fatal("echo did not reply -> harness issue")
	}
	t.Logf("echo replied: %q", got.Content)
}
