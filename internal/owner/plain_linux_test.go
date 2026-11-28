//go:build linux

package owner

import "testing"

// A plain file whose size says less than it holds, as every file under /proc
// says 0, is still held to the bound by what is read of it.
func TestReadPlainBoundsWhatIsReadAsWellAsTheSize(t *testing.T) {
	const path = "/proc/self/maps"
	if _, _, err := ReadPlain(path, 16); err == nil || err.Error() != path+" holds more than 16 bytes" {
		t.Fatalf("%v", err)
	}
}
