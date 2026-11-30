package tui

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// programOut is an output the program writes from its own goroutines.
type programOut struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *programOut) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *programOut) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

// programRun runs o in the background, over a pipe it returns the writing
// end of, and gives back a wait for its end.
func programRun(t *testing.T, o Options) (in *io.PipeWriter, wait func() (Result, error)) {
	t.Helper()
	r, w := io.Pipe()
	o.In = r
	type end struct {
		res Result
		err error
	}
	ended := make(chan end, 1)
	go func() {
		res, err := Run(context.Background(), o)
		ended <- end{res, err}
	}()
	programCloses(t, w)
	return w, func() (Result, error) {
		t.Helper()
		select {
		case e := <-ended:
			w.Close()
			return e.res, e.err
		case <-time.After(20 * time.Second):
			if runtime.GOOS == "windows" {
				t.Skip("Bubble Tea does not read keys from an io.Pipe on Windows; the model tests cover the shell")
			}
			t.Fatal("Run did not end")
			return Result{}, nil
		}
	}
}

// programCloses closes in, the In a test gives Run, when the test ends, and
// then checks that no Bubble Tea input reader is left. Bubble Tea cannot
// cancel a Read on an In that is no terminal, so its reader goes on waiting
// in that Read after the program has ended, until the In ends: every test
// that runs a program gives its In here. Tests here run one at a time, so a
// reader left is this test's or an earlier one's that gave no In here.
func programCloses(t *testing.T, in io.Closer) {
	t.Helper()
	t.Cleanup(func() {
		in.Close()
		if t.Failed() || t.Skipped() {
			return // the program may not have ended, and the test says why
		}
		if n := programReadersLeft(5 * time.Second); n > 0 {
			t.Errorf("%d Bubble Tea input readers outlive the program, whose In is closed", n)
		}
	})
}

// programReadersLeft is how many Bubble Tea input readers there are once
// none is left or wait has passed. The program tests skip on Windows, so a
// reader there is not measured, and none is counted.
func programReadersLeft(wait time.Duration) int {
	if runtime.GOOS == "windows" {
		return 0
	}
	deadline := time.Now().Add(wait)
	for {
		n := programReaders()
		if n == 0 || time.Now().After(deadline) {
			return n
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// programReaderFunc is the frame of Bubble Tea's input reader, the
// goroutine that waits in the In's Read; TestRunHeadless sees it while a
// program runs, so a Bubble Tea that renamed it fails there rather than
// leaving every count at none.
const programReaderFunc = "bubbletea/v2.(*Program).readLoop("

// programReaders is how many Bubble Tea input readers there are now.
func programReaders() int {
	buf := make([]byte, 1<<20)
	for runtime.Stack(buf, true) == len(buf) {
		buf = make([]byte, 2*len(buf))
	}
	return bytes.Count(buf, []byte(programReaderFunc))
}

// programType writes keys to the program as a terminal would.
func programType(w io.Writer, s string) {
	go w.Write([]byte(s))
}

func TestRunHeadless(t *testing.T) {
	out := &programOut{}
	in, wait := programRun(t, Options{
		Backend: &fakeBackend{},
		Out:     out,
		Env:     []string{"TERM=xterm-256color"},
		Remote:  true,
		Cols:    80,
		Rows:    24,
	})
	// While the program runs its input reader is counted: the check that
	// none outlives a program counts what is there to count.
	if runtime.GOOS != "windows" {
		for deadline := time.Now().Add(5 * time.Second); programReaders() == 0; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("no %s goroutine while the program runs", programReaderFunc)
			}
		}
	}
	// Two presses: the chrome may ask before it quits.
	programType(in, "qq")
	res, err := wait()
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res != (Result{}) {
		t.Errorf("Run gave %+v, want nothing pending", res)
	}
	if !strings.Contains(out.String(), "rota") {
		t.Errorf("nothing was drawn: %q", out.String())
	}
}

// Run is the one reader of Options.Resize: each size reaches the model, and
// an attach holding the terminal meanwhile hears of it (F22). Each tab is
// left, with ten seconds to close what it has open.
func TestRunHandsEveryResizeOnAndLeavesEachTab(t *testing.T) {
	shellRegistry(t)
	sizes := make(chan [2]int, 8)
	left := make(chan time.Duration, 1)
	envs := make(chan *env, 1)
	held, hold := make(chan struct{}, 1), make(chan struct{})
	register(10, func(e *env) tab {
		envs <- e
		return &shellTab{title: "Ten", sizes: sizes, left: left, held: held, hold: hold}
	})
	resize := make(chan [2]int)
	in, wait := programRun(t, Options{
		Backend: &fakeBackend{},
		Out:     &programOut{},
		Env:     []string{"TERM=xterm"},
		Remote:  true,
		Cols:    80,
		Rows:    24,
		Resize:  resize,
	})
	e := programRecv(t, envs, "the tab was never made")
	programSize(t, sizes, [2]int{80, 24})
	size, resized, release := e.window()
	if c, r := size(); c != 80 || r != 24 {
		t.Errorf("the attach's size is %d×%d before any resize", c, r)
	}
	resize <- [2]int{100, 30}
	select {
	case <-resized:
	case <-time.After(5 * time.Second):
		t.Fatal("the attach did not hear of the resize")
	}
	if c, r := size(); c != 100 || r != 30 {
		t.Errorf("the attach's size is %d×%d, want 100×30", c, r)
	}
	programSize(t, sizes, [2]int{100, 30})
	// While the program is held, as it is while an attach has the
	// terminal, the attach still hears of every resize.
	programType(in, "b")
	programRecv(t, held, "the key that holds the program never reached it")
	resize <- [2]int{110, 35}
	select {
	case <-resized:
	case <-time.After(5 * time.Second):
		t.Fatal("while the program was held the attach did not hear of the resize")
	}
	if c, r := size(); c != 110 || r != 35 {
		t.Errorf("while held the attach's size is %d×%d, want 110×35", c, r)
	}
	close(hold)
	programSize(t, sizes, [2]int{110, 35})
	release()
	resize <- [2]int{90, 30}
	programSize(t, sizes, [2]int{90, 30})
	select {
	case <-resized:
		t.Error("a released attach still hears of resizes")
	default:
	}
	programType(in, "qq")
	if _, err := wait(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	select {
	case d := <-left:
		if d <= 0 || d > 10*time.Second {
			t.Errorf("Leave had %v to close what is open, want up to 10 s", d)
		}
	default:
		t.Error("the tab was never left")
	}
}

// programRecv is the next value from ch, or a failure after five seconds.
func programRecv[T any](t *testing.T, ch <-chan T, why string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal(why)
		var zero T
		return zero
	}
}

// A resize already waiting when Run starts (a pane that settles its size
// as the session opens) is where the screen and the attach's window end
// up, though Bubble Tea delivers its own first size after it (I3).
func TestRunTakesAResizeWaitingBeforeItStarts(t *testing.T) {
	for i := range 5 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			shellRegistry(t)
			sizes := make(chan [2]int, 32)
			envs := make(chan *env, 1)
			register(10, func(e *env) tab { envs <- e; return &shellTab{title: "Ten", sizes: sizes} })
			resize := make(chan [2]int, 1)
			resize <- [2]int{120, 40}
			in, wait := programRun(t, Options{
				Backend: &fakeBackend{}, Out: &programOut{}, Env: []string{"TERM=xterm"},
				Remote: true, Cols: 80, Rows: 24, Resize: resize,
			})
			e := programRecv(t, envs, "the tab was never made")
			last := [2]int{}
			for quiet := time.NewTimer(5 * time.Second); ; {
				select {
				case s := <-sizes:
					last = s
					quiet.Reset(300 * time.Millisecond)
					continue
				case <-quiet.C:
				}
				break
			}
			if c, r := e.win.size(); last != [2]int{120, 40} || c != 120 || r != 40 {
				t.Errorf("the model ended at %v and the attach's window at %d×%d; the terminal is 120×40", last, c, r)
			}
			programType(in, "qq")
			if _, err := wait(); err != nil {
				t.Fatalf("Run: %v", err)
			}
		})
	}
}

func programSize(t *testing.T, sizes <-chan [2]int, want [2]int) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case got := <-sizes:
			if got == want {
				return
			}
		case <-deadline:
			t.Fatalf("the model never saw %d×%d", want[0], want[1])
		}
	}
}

func TestRunWantsABackend(t *testing.T) {
	if _, err := Run(context.Background(), Options{In: strings.NewReader(""), Out: io.Discard}); err == nil {
		t.Error("Run without a Backend did not refuse")
	}
}

// Run says, once, when the program has ended and the screen is given back,
// before it leaves the tabs, which may take a while: its caller counts the
// wait it may have to explain from there.
func TestRunSaysWhenTheProgramHasEnded(t *testing.T) {
	shellRegistry(t)
	left := make(chan time.Duration, 1)
	register(10, func(e *env) tab { return &shellTab{title: "Ten", left: left} })
	var ended atomic.Int32
	leftBefore := make(chan bool, 4)
	in, wait := programRun(t, Options{
		Backend: &fakeBackend{}, Out: &programOut{}, Env: []string{"TERM=xterm"},
		Remote: true, Cols: 80, Rows: 24,
		Ended: func() { ended.Add(1); leftBefore <- len(left) > 0 },
	})
	programType(in, "qq")
	if _, err := wait(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if n := ended.Load(); n != 1 {
		t.Fatalf("Ended was called %d times", n)
	}
	if <-leftBefore {
		t.Error("Ended was called after the tabs were left")
	}
	if len(left) != 1 {
		t.Error("the tab was never left")
	}
}
