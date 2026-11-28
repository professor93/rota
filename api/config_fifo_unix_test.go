//go:build unix

package api

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO at auth.token_file, or where server.toml should be, is refused at
// once and by name: a plain open of one waits for a writer for ever, and
// with it the server's start.
func TestAFIFOForTheTokenFileOrTheConfigIsRefusedAtOnce(t *testing.T) {
	t.Setenv("ROTA_TOKEN", "")
	fifo := filepath.Join(t.TempDir(), "token")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	c := DefaultConfig()
	c.Auth.TokenFile = fifo
	for _, tc := range []struct {
		name string
		read func() error
		want string
	}{
		{"token_file", func() error { _, _, err := c.Token(); return err }, "auth.token_file: " + fifo + " is not a plain file"},
		{"server.toml", func() error { _, err := LoadConfig(fifo); return err }, fifo + " is not a plain file"},
	} {
		done := make(chan error, 1)
		go func() { done <- tc.read() }()
		select {
		case err := <-done:
			if err == nil || err.Error() != tc.want {
				t.Fatalf("%s: %v, want %q", tc.name, err, tc.want)
			}
		case <-time.After(5 * time.Second):
			if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				w.Close()
			}
			t.Fatalf("%s: reading a FIFO waited for a writer", tc.name)
		}
	}
}
