package nb

import (
	"encoding/json"
	"strconv"
	"time"
)

func itoa(i int) string { return strconv.Itoa(i) }

func itoa64(i int64) string { return strconv.FormatInt(i, 10) }

// nowMillis returns the current unix milliseconds.
func nowMillis() int64 { return time.Now().UnixMilli() }

// parseTS parses an RFC3339 timestamp, returning 0 on failure.
func parseTS(s string) int64 {
	if s == "" {
		return 0
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Unix()
	}
	// Some events emit a unix timestamp string.
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	return 0
}

// timeNowAdd formats now+seconds as RFC3339 (the mute expiry format).
func timeNowAdd(seconds int) string {
	return time.Now().Add(time.Duration(seconds) * time.Second).Format(time.RFC3339)
}

// jsonUnmarshalString decodes JSON stored inside a segment field.
func jsonUnmarshalString(s string, out interface{}) error {
	if s == "" {
		return nil
	}
	return json.Unmarshal([]byte(s), out)
}
