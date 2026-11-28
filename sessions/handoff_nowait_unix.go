//go:build unix

package sessions

import "syscall"

// handoffNoWait opens a file without waiting for a writer, as a pipe would.
const handoffNoWait = syscall.O_NONBLOCK
