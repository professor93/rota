package sessions

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/store"
)

// Beside a claude transcript, <project>/<id>.jsonl, Claude Code keeps a
// folder named for the conversation, <project>/<id>/, holding its subagents'
// transcripts and the tool output too large for the transcript. A resume
// that copies or extends the transcript brings that folder's files too.

// One resume brings at most this many files beside its transcripts, and this
// many bytes; the rest wait for a later one, as the store's Warn is told. A
// file larger than the bytes alone is never brought, and is told as that.
// Tests stand in for them.
var (
	handoffSideMaxFiles       = 5000
	handoffSideMaxBytes int64 = 1 << 30
)

// handoffSideLink links a file copied beside a transcript into place. Tests
// stand in for it to be on a filesystem without hard links.
var handoffSideLink = (*os.Root).Link

// handoffSideReadHook, when set, is told of each file beside a transcript
// once what the target lacks of it has been read. Tests set it to write to
// the file then, as a CLI still writing it does.
var handoffSideReadHook func(rel string)

// errSideNone is a transcript with no folder beside it, and
// errSideNotPlain one whose folder there is a symbolic link or not a folder.
var (
	errSideNone     = errors.New("no folder beside the conversation")
	errSideNotPlain = errors.New("not a plain folder")
)

// handoffSideRun is what one resume brings beside its transcripts: how much
// so far, how many files it left for a later resume, and how many it could
// not bring.
type handoffSideRun struct {
	on     bool // a provider whose transcripts have a folder beside them
	files  int
	bytes  int64
	left   int // over what one resume brings, for a later one
	big    int // larger than any resume brings
	failed int
	first  error
}

func (r *handoffSideRun) fail(err error) {
	r.failed++
	if r.first == nil {
		r.first = err
	}
}

// fits reports whether one more file of n bytes fits what one resume
// brings, and counts it as left, or as too large for any, when it does not.
func (r *handoffSideRun) fits(n int64) bool {
	switch {
	case n > handoffSideMaxBytes:
		r.big++
	case r.files >= handoffSideMaxFiles || r.bytes+n > handoffSideMaxBytes:
		r.left++
	default:
		return true
	}
	return false
}

// warn tells the store's Warn, once each, of the files that could not be
// brought, of those too large for any resume, and of those left for a later
// one.
func (r *handoffSideRun) warn(st *store.Store, target *rota.Account, id string) {
	if st.Warn == nil {
		return
	}
	short := id[:min(len(id), 8)]
	if r.failed > 0 {
		st.Warn(fmt.Sprintf("conversation %s came to %s without %d of the files kept beside it: %v",
			short, target, r.failed, r.first))
	}
	if r.big > 0 {
		st.Warn(fmt.Sprintf("conversation %s came to %s without %d of the files kept beside it, each larger than one resume brings; they are left out",
			short, target, r.big))
	}
	if r.left > 0 {
		st.Warn(fmt.Sprintf("conversation %s came to %s without %d more of the files kept beside it, past what one resume brings; a later resume brings them",
			short, target, r.left))
	}
}

// bring copies into the folder beside the target's transcript at dst every
// plain file in the folder beside the copy at src that the target lacks, at
// the same path inside it, and extends a file of the target's there that the
// copy's goes on from; nothing the target has is otherwise written. Both
// folders are opened as roots, so nothing outside them is read or written,
// even through a symbolic link swapped in while the files are copied; a
// symbolic link found in either is not followed. Files land 0600 in 0700
// folders. They are not waited on to reach the disk one by one, being copies
// of what the source still holds; each folder's new names are, once, at the
// end.
func (r *handoffSideRun) bring(src, dst string) {
	if !r.on {
		return
	}
	from, err := handoffSideOpen(src, false)
	if err != nil {
		if !errors.Is(err, errSideNone) && !errors.Is(err, errSideNotPlain) {
			r.fail(err)
		}
		return // none to bring, or a link, which is not followed
	}
	defer from.Close()
	to := &handoffSideTarget{transcript: dst}
	defer to.close()
	handoffSideWalk(from, ".", func(rel string, _ fs.DirEntry) bool {
		r.put(from, to, rel)
		return false
	}, r.fail)
	to.sync()
}

// handoffSideWalk calls visit with the slash path of every plain file inside
// the folder dir of root, folder by folder in the order of their names, but
// for the temporary files of a copy, until visit says to stop; a folder is
// walked into, and a link or device is passed over. A folder that cannot be
// read is told to fail. It says whether visit stopped it.
func handoffSideWalk(root *os.Root, dir string, visit func(rel string, d fs.DirEntry) (stop bool), fail func(error)) bool {
	entries, err := handoffSideList(root, dir)
	if err != nil {
		fail(err)
		return false
	}
	for _, e := range entries {
		rel := path.Join(dir, e.Name())
		switch {
		case e.IsDir():
			if handoffSideWalk(root, rel, visit, fail) {
				return true
			}
		case e.Type().IsRegular() && !handoffTemp(e.Name()):
			if visit(rel, e) {
				return true
			}
		}
	}
	return false
}

// handoffSideList reads the folder dir inside root, its entries in the order
// of their names. It is opened without waiting, where the system can, and
// must be a folder once open, so a pipe swapped in for it is refused rather
// than waited on.
func handoffSideList(root *os.Root, dir string) ([]fs.DirEntry, error) {
	f, err := root.OpenFile(filepath.FromSlash(dir), os.O_RDONLY|handoffNoWait, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%s: %w", dir, errSideNotPlain)
	}
	entries, err := f.ReadDir(-1)
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, err
}

// put brings the file at rel, a slash path inside the copy's folder.
func (r *handoffSideRun) put(from *os.Root, to *handoffSideTarget, rel string) {
	// A valid path holds no "..", no "." and no empty part, and is not
	// rooted; the folder itself is no file.
	if !fs.ValidPath(rel) || rel == "." {
		r.fail(fmt.Errorf("%q is not inside the folder beside the conversation", rel))
		return
	}
	parts := strings.Split(rel, "/")
	for i := 1; i < len(parts); i++ {
		dir := path.Join(parts[:i]...)
		info, err := from.Lstat(filepath.FromSlash(dir))
		if err != nil {
			r.fail(err)
			return
		}
		if !info.IsDir() {
			r.fail(fmt.Errorf("%s: %w", dir, errSideNotPlain))
			return
		}
	}
	info, err := from.Lstat(filepath.FromSlash(rel))
	if err != nil {
		r.fail(err)
		return
	}
	if !info.Mode().IsRegular() {
		return // no longer a plain file: not one to copy
	}
	have, err := to.lstat(rel)
	switch {
	case err == nil:
		if have.Mode().IsRegular() && info.Size() > have.Size() {
			r.extend(from, to, rel, info, have)
		}
	case errors.Is(err, fs.ErrNotExist):
		r.create(from, to, rel, info)
	default:
		r.fail(err)
	}
}

// create copies the file at rel, which the target lacks, a log to its last
// complete line, through a temporary file linked into place, which never
// replaces a file that has appeared there meanwhile.
func (r *handoffSideRun) create(from *os.Root, to *handoffSideTarget, rel string, info fs.FileInfo) {
	if !r.fits(info.Size()) {
		return
	}
	in, err := handoffSideRead(from, rel, info)
	if err != nil {
		r.fail(err)
		return
	}
	defer in.Close()
	size := info.Size()
	if handoffLog(rel) {
		if size, err = handoffComplete(in, size); err != nil || size == 0 {
			if err != nil {
				r.fail(err)
			}
			return // nothing finished to copy yet
		}
	}
	dir := path.Dir(rel)
	root, err := to.dirs(dir)
	if err != nil {
		r.fail(err)
		return
	}
	name := filepath.FromSlash(rel)
	tmp, err := handoffSideTemp(root, dir, in, size, rel)
	if err != nil {
		r.fail(err)
		return
	}
	defer root.Remove(tmp) // once linked, only a second name
	if !handoffLog(rel) && handoffSideChanged(in, info) {
		// A file that is not a log is whole only as it was when its copy
		// started; one written to meanwhile waits for a later resume
		// rather than landing short.
		r.fail(fmt.Errorf("%s changed while it was copied", rel))
		return
	}
	switch err := handoffSideLink(root, tmp, name); {
	case errors.Is(err, fs.ErrExist):
		return
	case err != nil && !handoffNoLinks(err):
		r.fail(err)
		return
	case err != nil:
		// A filesystem without hard links: made by a create that never
		// replaces a file there, and taken away again when its write
		// fails.
		if wrote, err := handoffSideDirect(root, name, in, size); err != nil {
			r.fail(err)
			return
		} else if !wrote {
			return
		}
	}
	r.files++
	r.bytes += size
	to.touched[dir] = true
}

// handoffSideTemp writes size bytes of in, from where it stands, to a new
// temporary file in the folder dir inside root, and names it.
func handoffSideTemp(root *os.Root, dir string, in io.Reader, size int64, rel string) (string, error) {
	tmp := filepath.FromSlash(path.Join(dir, ".rota-"+rand.Text()+".tmp"))
	out, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	n, err := handoffCopy(out, io.LimitReader(in, size))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != size {
		err = fmt.Errorf("%s shrank while it was copied", rel)
	}
	if err != nil {
		_ = root.Remove(tmp)
		return "", err
	}
	return tmp, nil
}

// handoffSideChanged reports whether the file in, read as info described
// it, has been written to since.
func handoffSideChanged(in *os.File, info fs.FileInfo) bool {
	now, err := in.Stat()
	return err != nil || now.Size() != info.Size() || !now.ModTime().Equal(info.ModTime())
}

// handoffSideDirect writes size bytes of in to a new file at name, and says
// whether it made one.
func handoffSideDirect(root *os.Root, name string, in *os.File, size int64) (bool, error) {
	out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err = in.Seek(0, io.SeekStart); err == nil {
		var n int64
		if n, err = handoffCopy(out, io.LimitReader(in, size)); err == nil && n != size {
			err = fmt.Errorf("%s shrank while it was copied", name)
		}
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = root.Remove(name)
		return false, err
	}
	return true, nil
}

// extend adds to the target's file at rel what the copy's holds past it
// when the copy's goes on from the target's last byte: a log to its last
// complete line, as a transcript is, and any other file whole, which
// finishes one a copy cut short or took while it was being written. A file
// the two differ in, the target's written to since it was read, or a copy's
// that is not a log and changed while it was read, is left as it is. Either
// is added to in place, so an addition cut short leaves a longer start of
// the copy's, which a later resume finishes.
func (r *handoffSideRun) extend(from *os.Root, to *handoffSideTarget, rel string, info, have fs.FileInfo) {
	if !r.fits(info.Size() - have.Size()) {
		return
	}
	in, err := handoffSideRead(from, rel, info)
	if err != nil {
		r.fail(err)
		return
	}
	defer in.Close()
	dir := path.Dir(rel)
	root, err := to.dirs(dir)
	if err != nil {
		r.fail(err)
		return
	}
	o, err := handoffSideRead(root, rel, have)
	if err != nil {
		r.fail(err)
		return
	}
	log := handoffLog(rel)
	tail, was, how := handoffTailOf(in, o, log)
	o.Close()
	if how != handoffAhead || !log && info.Size() <= was.Size() {
		return
	}
	var add io.Reader = bytes.NewReader(tail)
	size := int64(len(tail))
	if !log {
		// What the target lacks is read into a temporary file first, a
		// little at a time, and added only if the copy's file stood still
		// meanwhile.
		size = info.Size() - was.Size()
		if _, err := in.Seek(was.Size(), io.SeekStart); err != nil {
			r.fail(err)
			return
		}
		tmp, err := handoffSideTemp(root, dir, in, size, rel)
		if err != nil {
			r.fail(err)
			return
		}
		defer root.Remove(tmp)
		if handoffSideReadHook != nil {
			handoffSideReadHook(rel)
		}
		if handoffSideChanged(in, info) {
			r.fail(fmt.Errorf("%s changed while it was copied", rel))
			return
		}
		f, err := root.OpenFile(tmp, os.O_RDONLY|handoffNoWait, 0)
		if err != nil {
			r.fail(err)
			return
		}
		defer f.Close()
		add = f
	} else if handoffSideReadHook != nil {
		handoffSideReadHook(rel)
	}
	f, err := root.OpenFile(filepath.FromSlash(rel), os.O_WRONLY|os.O_APPEND|handoffNoWait, 0)
	if err != nil {
		r.fail(err)
		return
	}
	appended, err := handoffAppendFrom(f, was, add, size, false)
	if err != nil {
		r.fail(err)
		return
	}
	if appended {
		r.files++
		r.bytes += size
		to.touched[dir] = true
	}
}

// handoffSideRead opens the file at rel inside root, which must still be the
// plain file info describes. It is opened without waiting, where the system
// can, so a pipe swapped in for it is refused rather than waited on.
func handoffSideRead(root *os.Root, rel string, info fs.FileInfo) (*os.File, error) {
	f, err := root.OpenFile(filepath.FromSlash(rel), os.O_RDONLY|handoffNoWait, 0)
	if err != nil {
		return nil, err
	}
	now, err := f.Stat()
	if err != nil || !now.Mode().IsRegular() || !os.SameFile(now, info) {
		f.Close()
		return nil, fmt.Errorf("%s changed while it was opened", rel)
	}
	return f, nil
}

// handoffSideMissing reports whether the folder beside the copy at src holds
// a plain file the target's beside dst lacks, or one longer than the
// target's: whether a copy that holds no more of the conversation than the
// target has anything to give it. It reads folders only, never a file.
func handoffSideMissing(src, dst string) bool {
	from, err := handoffSideOpen(src, false)
	if err != nil {
		return false
	}
	defer from.Close()
	to := &handoffSideTarget{transcript: dst}
	defer to.close()
	return handoffSideWalk(from, ".", func(rel string, d fs.DirEntry) bool {
		have, err := to.lstat(rel)
		if errors.Is(err, fs.ErrNotExist) {
			return true
		}
		if err == nil && have.Mode().IsRegular() {
			info, err := d.Info()
			return err == nil && info.Size() > have.Size()
		}
		return false
	}, func(error) {})
}

// handoffSideRoot is the folder Claude Code keeps beside a transcript: the
// transcript's own name without .jsonl, in the same folder. A name that would
// make it that folder itself, or the one above, has none.
func handoffSideRoot(transcript string) (string, bool) {
	name := filepath.Base(transcript)
	stem := strings.TrimSuffix(name, ".jsonl")
	if stem == name || stem == "" || stem == "." || stem == ".." ||
		strings.ContainsAny(stem, `/\`) || !filepath.IsLocal(stem) {
		return "", false
	}
	return filepath.Join(filepath.Dir(transcript), stem), true
}

// handoffSideOpen opens the folder beside a transcript as a root, through the
// transcript's own folder, making it 0700 when make is set and it is not
// there. One that is a symbolic link, or is swapped for one while it is
// opened, is not opened.
func handoffSideOpen(transcript string, make bool) (*os.Root, error) {
	dir, ok := handoffSideRoot(transcript)
	if !ok {
		return nil, errSideNone
	}
	project, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errSideNone
		}
		return nil, err
	}
	defer project.Close()
	stem := filepath.Base(dir)
	info, err := project.Lstat(stem)
	if errors.Is(err, fs.ErrNotExist) {
		if !make {
			return nil, errSideNone
		}
		if err := project.Mkdir(stem, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		info, err = project.Lstat(stem)
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s: %w", dir, errSideNotPlain)
	}
	root, err := project.OpenRoot(stem)
	if err != nil {
		return nil, err
	}
	if now, err := root.Stat("."); err != nil || !os.SameFile(now, info) {
		root.Close()
		return nil, fmt.Errorf("%s changed while it was opened", dir)
	}
	return root, nil
}

// handoffSideTarget is the folder beside the target's transcript, opened
// only once a file is to be written there, and made then if it is not there.
type handoffSideTarget struct {
	transcript string
	root       *os.Root
	err        error
	seen       map[string]bool // folders found plain, and swept
	touched    map[string]bool // folders written to
}

func (t *handoffSideTarget) open(make bool) (*os.Root, error) {
	if t.root == nil && (t.err == nil || make && errors.Is(t.err, errSideNone)) {
		t.root, t.err = handoffSideOpen(t.transcript, make)
		t.seen, t.touched = map[string]bool{}, map[string]bool{}
	}
	return t.root, t.err
}

// lstat describes the file at rel in the target's folder; one not there
// because the folder is not there either is not there.
func (t *handoffSideTarget) lstat(rel string) (fs.FileInfo, error) {
	root, err := t.open(false)
	if errors.Is(err, errSideNone) {
		return nil, fs.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	return root.Lstat(filepath.FromSlash(rel))
}

// dirs makes sure every folder on the way to dir, a slash path inside the
// target's folder, is a plain folder, making those not there 0700, and
// sweeps each the first time it is seen of what copies left behind.
func (t *handoffSideTarget) dirs(dir string) (*os.Root, error) {
	root, err := t.open(true)
	if err != nil {
		return nil, err
	}
	steps := []string{"."}
	if dir != "." {
		parts := strings.Split(dir, "/")
		for i := range parts {
			steps = append(steps, path.Join(parts[:i+1]...))
		}
	}
	for _, step := range steps {
		if t.seen[step] {
			continue
		}
		name := filepath.FromSlash(step)
		info, err := root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			if err := root.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return nil, err
			}
			t.touched[path.Dir(step)] = true
			info, err = root.Lstat(name)
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s: %w", step, errSideNotPlain)
		}
		t.sweep(step)
		t.seen[step] = true
	}
	return root, nil
}

// sweep removes what copies left behind in one of the target's folders, once
// it is an hour old.
func (t *handoffSideTarget) sweep(dir string) {
	entries, err := handoffSideList(t.root, dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !handoffTemp(e.Name()) {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
			_ = t.root.Remove(filepath.FromSlash(path.Join(dir, e.Name())))
		}
	}
}

// sync waits, once for each folder written to, for the names made there to
// reach the disk, where the system can say so.
func (t *handoffSideTarget) sync() {
	if t.root == nil {
		return
	}
	for _, dir := range slices.Sorted(maps.Keys(t.touched)) {
		f, err := t.root.OpenFile(filepath.FromSlash(dir), os.O_RDONLY|handoffNoWait, 0)
		if err != nil {
			continue
		}
		if info, err := f.Stat(); err == nil && info.IsDir() {
			_ = f.Sync()
		}
		f.Close()
	}
}

func (t *handoffSideTarget) close() {
	if t.root != nil {
		t.root.Close()
	}
}
