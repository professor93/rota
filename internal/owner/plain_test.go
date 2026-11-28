package owner

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A plain file is read whole, up to and including max bytes; one byte more
// is refused rather than cut short, and so is a directory. A file that is
// not there is still the open's own error.
func TestReadPlainReadsAPlainFileAndRefusesTheRest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	if err := os.WriteFile(path, []byte("12345678"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, mode, err := ReadPlain(path, 8)
	if err != nil || string(raw) != "12345678" || !mode.IsRegular() {
		t.Fatalf("a plain file of max bytes: %q %v %v", raw, mode, err)
	}
	if _, _, err := ReadPlain(path, 7); err == nil || err.Error() != path+" holds more than 7 bytes" {
		t.Fatalf("a file past max: %v", err)
	}
	if _, _, err := ReadPlain(dir, 8); err == nil || err.Error() != dir+" is not a plain file" {
		t.Fatalf("a directory: %v", err)
	}
	if _, _, err := ReadPlain(filepath.Join(dir, "nowhere"), 8); !errors.Is(err, fs.ErrNotExist) ||
		!strings.Contains(err.Error(), "nowhere") {
		t.Fatalf("a file that is not there: %v", err)
	}
}
