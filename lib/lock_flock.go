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

// lockFile takes an exclusive lock on f without waiting, and reports whether
// it got it. The lock is the kernel's, so it holds across pid namespaces
// that share the file, and it goes with the last descriptor, when the
// process holding it ends however it ends.
func lockFile(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}
