//go:build unix

package owner

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO, a link to one, or a device is refused at once and by name: a
// plain open of a FIFO waits for a writer for ever, and a device is not a
// file anybody's configuration means.
func TestReadPlainRefusesAFIFOOrADeviceAtOnce(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "token")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(fifo, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{fifo, link, os.DevNull} {
		done := make(chan error, 1)
		go func() {
			_, _, err := ReadPlain(path, 64<<10)
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil || err.Error() != path+" is not a plain file" {
				t.Fatalf("%s: %v", path, err)
			}
		case <-time.After(5 * time.Second):
			unblockFIFO(fifo)
			t.Fatalf("reading %s waited", path)
		}
	}
}

// What was opened is what is checked: a FIFO opened without the look
// before it is still refused, by ReadPlain and OpenPlain alike, and the open
// does not wait for a writer.
func TestReadPlainChecksWhatItOpened(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "token")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	was := statFirst
	statFirst = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	t.Cleanup(func() { statFirst = was })
	for name, read := range map[string]func() error{
		"ReadPlain": func() error { _, _, err := ReadPlain(fifo, 64<<10); return err },
		"OpenPlain": func() error {
			f, _, err := OpenPlain(fifo)
			if f != nil {
				f.Close()
			}
			return err
		},
	} {
		done := make(chan error, 1)
		go func() { done <- read() }()
		select {
		case err := <-done:
			if err == nil || err.Error() != fifo+" is not a plain file" {
				t.Fatalf("%s: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			unblockFIFO(fifo)
			t.Fatalf("%s: the open waited for a writer", name)
		}
	}
}

// unblockFIFO lets an open that waits on fifo go, so a failed test's binary
// can still end.
func unblockFIFO(fifo string) {
	if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
		w.Close()
	}
}
