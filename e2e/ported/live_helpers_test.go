//go:build live

package ported_test

import (
	"encoding/json"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func pfeed(text, msgID, uid string) []byte {
	return fakeplatform.Event("G_LIVE", uid, text, msgID)
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
