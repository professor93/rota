//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package rota

import "os"

// haveDirLock is false where rota takes no lock on a private directory:
// there a sweep goes by the pid and the age alone.
const haveDirLock = false

// noLocks is never asked here, where no sweep takes a lock.
func noLocks(error) bool { return false }

// lockFile takes no lock here, and says it got one.
func lockFile(*os.File) (bool, error) { return true, nil }
