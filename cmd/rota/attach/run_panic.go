package attach

import "fmt"

// guardOpen is guard for a goroutine that opens a link: a link it opened
// and had not yet handed to the loop, which so would close it nowhere, is
// closed before the panic ends the attach, so the daemon lets go of it.
func (r *runner) guardOpen(op *runOpened) {
	if p := recover(); p != nil {
		if op.ln != nil {
			func() {
				defer func() { _ = recover() }()
				_ = op.ln.Close()
			}()
		}
		r.fail(p)
	}
}

// guard is deferred by every goroutine an attach starts but its loop: a
// panic there ends the attach Lost, with the panic as its error, so the
// loop still runs finish and the terminal is put back. Unrecovered, a panic
// off the loop's goroutine would end the process with the terminal as the
// session left it, raw and on the session's screen. A panic on the loop's
// own goroutine is run's: it runs finish, then lets the panic go on to
// Run's caller, whose defers give back the terminal's settings.
func (r *runner) guard() {
	if p := recover(); p != nil {
		r.fail(p)
	}
}

// fail hands the loop the panic p to end the attach with, or drops it when
// the attach is already over.
func (r *runner) fail(p any) {
	select {
	case r.failed <- fmt.Errorf("attach: panic: %v", p):
	case <-r.done:
	}
}
