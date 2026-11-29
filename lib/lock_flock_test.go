//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package rota

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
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

// Only a file system that takes no lock at all (ENOTSUP, EOPNOTSUPP, ENOSYS)
// lets a sweep go by the pid and the age. Any other error taking the lock, a
// passing ENOLCK above all, keeps a dead pid's old directory for a later
// sweep, while a run still goes on without a lock.
func TestASweepKeepsADirectoryOnALockErrorThatMayPass(t *testing.T) {
	tmp := resolved(t, t.TempDir())
	useTempDir(t, tmp)
	was := flock
	t.Cleanup(func() { flock = was })
	for i, c := range []struct {
		err  error
		gone bool
	}{
		{syscall.ENOLCK, false}, {syscall.EINTR, false}, {syscall.EIO, false},
		{syscall.ENOTSUP, true}, {syscall.EOPNOTSUPP, true}, {syscall.ENOSYS, true},
	} {
		flock = func(int, int) error { return c.err }
		var s Spec
		if _, err := s.stageFile("settings.json", []byte("{}")); err != nil {
			t.Fatalf("%v: a run failed: %v", c.err, err)
		}
		s.cleanup()
		old := mkYoung(t, tmp, privateDirPrefix+"999991-"+strconv.Itoa(i))
		if err := os.WriteFile(filepath.Join(old, privateLockName), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		age(t, old)
		sweepPrivateDirs(tmp, func(int) bool { return false })
		if _, err := os.Stat(old); errors.Is(err, os.ErrNotExist) != c.gone {
			t.Errorf("%v: swept %v, want %v", c.err, errors.Is(err, os.ErrNotExist), c.gone)
		}
	}
}
