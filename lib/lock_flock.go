//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package rota

import (
	"errors"
	"os"
	"syscall"
)

// haveDirLock is whether this system locks a private directory while its
// run lasts (lockFile), so that a sweep can tell a live run's directory from
// a dead one's whatever pid it is named for.
const haveDirLock = true

// noLocks reports whether err, from lockFile, says the file system takes no
// lock at all (FUSE, CIFS): ENOTSUP, EOPNOTSUPP or ENOSYS. Any other error may
// pass, and says nothing of whether a run holds the lock.
func noLocks(err error) bool {
	return errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.ENOSYS)
}

// flock is syscall.Flock; a test stands in a file system that takes no lock.
var flock = syscall.Flock

// lockFile takes an exclusive lock on f without waiting, and reports whether
// it got it. The lock is the kernel's, so it holds across pid namespaces
// that share the file, and it goes with the last descriptor, when the
// process holding it ends however it ends. A lock held by another is false
// with no error; any other error is the file system's refusal to lock.
func lockFile(f *os.File) (bool, error) {
	err := flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}
