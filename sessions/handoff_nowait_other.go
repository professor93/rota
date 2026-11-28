//go:build !unix

package sessions

// handoffNoWait is nothing where a file opened cannot make the opener wait.
const handoffNoWait = 0
