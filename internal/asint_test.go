package nb

import "testing"

func TestAsInt64RejectsLossyFloat(t *testing.T) {
	// 2^60 cannot be represented exactly as float64.
	if got := asInt64(float64(int64(1) << 60)); got != 0 {
		t.Fatalf("lossy float accepted: %d", got)
	}
	if got := asInt64(float64(1 << 30)); got != 1<<30 {
		t.Fatalf("safe float rejected: %d", got)
	}
	if got := asInt64(1.5); got != 0 {
		t.Fatalf("fractional accepted: %d", got)
	}
	if got := asInt64("12345"); got != 12345 {
		t.Fatalf("string: %d", got)
	}
}
