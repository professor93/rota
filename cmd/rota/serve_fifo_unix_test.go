//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A FIFO where the token file or the certificate should be stops rota serve
// at once, saying which file and why, rather than waiting for a writer that
// never comes before the server has started.
func TestServeRefusesAFIFOForAFileItReadsAtOnce(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(key, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, conf, token, want string
	}{
		{"token_file", "[auth]\ntoken_file = " + strconv.Quote(fifo) + "\n", "",
			"auth.token_file: " + fifo + " is not a plain file"},
		{"tls.cert", "[tls]\ncert = " + strconv.Quote(fifo) + "\nkey = " + strconv.Quote(key) + "\n", "t",
			"tls: " + fifo + " is not a plain file"},
		{"tls.key", "[tls]\ncert = " + strconv.Quote(key) + "\nkey = " + strconv.Quote(fifo) + "\n", "t",
			"tls: " + fifo + " is not a plain file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ROTA_HOME", t.TempDir())
			t.Setenv("ROTA_TOKEN", tc.token)
			conf := filepath.Join(t.TempDir(), "server.toml")
			body := "[server]\nlisten = \"127.0.0.1:0\"\n" + tc.conf
			if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			type result struct {
				errb string
				code int
			}
			done := make(chan result, 1)
			go func() {
				_, errb, code := call(t, "serve", "--config", conf)
				done <- result{errb, code}
			}()
			select {
			case r := <-done:
				if r.code == 0 || !strings.Contains(r.errb, tc.want) {
					t.Fatalf("exit %d %q, want %q", r.code, r.errb, tc.want)
				}
			case <-time.After(10 * time.Second):
				// Let the read that waits see an end, so the server it
				// held up fails and the test binary can end.
				if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					w.Close()
				}
				t.Fatal("rota serve waited on a FIFO")
			}
		})
	}
}

// The daemon reads its certificate as rota serve does: a FIFO there is a
// daemon that does not start, and says why in its log, at once.
func TestADaemonRefusesAFIFOForItsCertificateAtOnce(t *testing.T) {
	shortHome(t)
	daemonFits(t)
	t.Setenv("ROTA_TOKEN", "t")
	home := os.Getenv("ROTA_HOME")
	dir := t.TempDir()
	fifo := filepath.Join(dir, "cert.pem")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(key, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := "[server]\nlisten = \"127.0.0.1:0\"\n[tls]\ncert = " + strconv.Quote(fifo) + "\nkey = " + strconv.Quote(key) + "\n"
	if err := os.WriteFile(filepath.Join(home, "server.toml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		_, _, code := call(t, "serve", "start", "--foreground")
		done <- code
	}()
	select {
	case code := <-done:
		raw, _ := os.ReadFile(filepath.Join(home, "daemon.log"))
		if want := "tls: " + fifo + " is not a plain file"; code != 1 || !strings.Contains(string(raw), want) {
			t.Fatalf("exit %d; the log does not say %q:\n%s", code, want, raw)
		}
	case <-time.After(10 * time.Second):
		if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
		t.Fatal("the daemon waited on a FIFO")
	}
}
