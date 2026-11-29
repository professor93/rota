//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package rota

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A temporary directory on a file system that takes no lock (FUSE or CIFS,
// whose flock fails with ENOTSUP or ENOLCK) does not stop a run: its private
// directory is made, used and removed without one, and a sweep there goes by
// the pid and the age, as on Windows.
func TestARunGoesOnWhereNoLockIsTaken(t *testing.T) {
	tmp := resolved(t, t.TempDir())
	useTempDir(t, tmp)
	was := flock
	flock = func(int, int) error { return syscall.ENOTSUP }
	t.Cleanup(func() { flock = was })

	var s Spec
	path, err := s.stageFile("settings.json", []byte("{}"))
	if err != nil {
		t.Fatalf("a run where no lock is taken failed: %v", err)
	}
	dir := filepath.Dir(path)
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	s.cleanup()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the run's directory outlives it: %v", err)
	}

	withLock := func(name string) string {
		t.Helper()
		p := mkYoung(t, tmp, name)
		if err := os.WriteFile(filepath.Join(p, privateLockName), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old := withLock(privateDirPrefix + "999991-old")
	age(t, old)
	young := withLock(privateDirPrefix + "999991-young")
	sweepPrivateDirs(tmp, func(int) bool { return false })
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a dead pid's old directory stays where no lock is taken: %v", err)
	}
	if _, err := os.Stat(young); err != nil {
		t.Errorf("a young directory was swept: %v", err)
	}
}
