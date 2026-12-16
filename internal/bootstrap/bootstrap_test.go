package bootstrap

import (
	"fmt"
	"testing"

	"github.com/FloatTech/floatbox/file"
)

// TestSkipOriginalEnabled: the whole point of this package is that package
// initialisation prefers the mirror, because the GitHub attempt alone can block
// a minute per asset.
func TestSkipOriginalEnabled(t *testing.T) {
	if !file.SkipOriginal {
		t.Fatal("file.SkipOriginal should be enabled before control's init runs")
	}
	if inTest() != true {
		t.Fatal("inTest should be true inside go test")
	}
	_ = fmt.Sprint()
}
