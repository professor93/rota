package sessions

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	rota "github.com/professor93/rota/lib"
	"github.com/professor93/rota/store"
)

// CopyForResume lets a conversation follow the rotation: the target account
// asked to resume a session resumes the newest copy of it that keeps
// everything the target's own copy holds. Credentials never move; only the
// conversation.
//
// When the target's home does not hold the session, the newest copy a sibling
// account of the same provider holds is copied in, at the same relative path,
// so the CLI finds it exactly where it would have written it. Whatever is
// already at that path is left as it is.
//
// When the target's home holds it, a sibling's copy that is newer (written
// later, or as recently and larger) and extends the target's (the target's
// bytes, then more) gives the target only what it has more, appended to the
// target's own file. The file stays the same file, so a CLI still writing to
// it loses nothing, and a chat moved to another account and back keeps what
// was said there. A conversation that is a folder, grok's, is extended when
// each of its logs (*.jsonl) is, and its other files then come along. A log
// is copied to its last complete line, never half a record.
//
// An older or equal copy leaves the target's alone, unless the target's ends
// part-way through a record, as only a copy cut short leaves it: then it is
// finished from a copy that extends it. A copy the conversation has forked
// into, taken on separately on two accounts, leaves it alone too: the
// target's copy is kept as it is, its CLI resumes what was said on it, and
// the store's Warn is told where the rest was said.
//
// A claude transcript copied or extended brings the folder Claude Code keeps
// beside it, named for the conversation, with its subagents' transcripts and
// the tool output stored apart: every plain file there the target lacks, from
// the same copy, never over one the target has and never through a link. A
// file of it that cannot be brought is told to the store's Warn and does not
// fail the transcript's copy.
//
// Quiet by design when there is nothing to do: the session already home and
// newest, no sibling holding a copy that extends it, or a provider whose
// sessions rota cannot read — the CLI stays the judge of what resumes. An
// error means a copy was attempted and failed, which is worth stopping for;
// whatever the target had is still there, and a later resume finishes the
// copy.
//
// A copy taken from a CLI that is running holds the records it had finished.
// A target whose file was written to after it was read, by a CLI running on
// it, is not appended to. Two resumes take turns, across rota's processes too,
// so neither sees the other's copy half made.
func CopyForResume(st *store.Store, target *rota.Account, id string) error {
	flavor := rota.Flavor(target.Provider)
	if !readable(target.Provider) || id == "" {
		return nil
	}
	targetHome, _ := ConfigHome(target, st.Home(target))
	if targetHome == "" {
		return nil
	}
	// One resume at a time, in this process and across rota's processes: a
	// second waits for the first's copy to be whole before it looks.
	handoffGuard.Lock()
	defer handoffGuard.Unlock()
	lock, err := lockFile(filepath.Join(filepath.Dir(st.Backend().HomeRoot()), handoffLock))
	if err != nil {
		return fmt.Errorf("resuming %s: %w", id, err)
	}
	defer lock.Close() // releases the lock
	dst, held := locate(flavor, targetHome, id)
	var mine handoffStamp
	if held {
		var ok bool
		if mine, ok = handoffMeasure(dst); !ok {
			return nil // a copy that cannot be measured is left to the CLI
		}
	}
	type sibling struct {
		path, rel string
		from      *rota.Account
		stamp     handoffStamp
	}
	var copies []sibling
	seen := map[string]bool{targetHome: true}
	for _, a := range st.Accounts {
		if rota.Flavor(a.Provider) != flavor || a.ID == target.ID {
			continue
		}
		home, _ := ConfigHome(a, st.Home(a))
		if home == "" || seen[home] {
			continue
		}
		seen[home] = true
		path, found := locate(flavor, home, id)
		if !found {
			continue
		}
		rel, err := filepath.Rel(home, path)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue // a session outside its own home is not one to trust
		}
		if held && handoffAlias(path, dst) {
			continue // the target's own copy, reached another way
		}
		if stamp, ok := handoffMeasure(path); ok {
			copies = append(copies, sibling{path, rel, a, stamp})
		}
	}
	// Newest first; of copies equally new, the first account's.
	slices.SortStableFunc(copies, func(x, y sibling) int {
		switch {
		case x.stamp.newer(y.stamp):
			return -1
		case y.stamp.newer(x.stamp):
			return 1
		}
		return 0
	})

	if !held {
		// The newest copy that has anything finished to give: one whose CLI
		// has not finished its first record yet gives nothing.
		for _, c := range copies {
			dst = filepath.Join(targetHome, c.rel)
			if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
				return nil // something the listing did not see is there: the CLI's to judge
			}
			wrote, err := handoffCreate(c.path, dst)
			if err != nil {
				return fmt.Errorf("resuming %s from %s: %w", id, c.from, err)
			}
			if wrote {
				handoffSide(st, target, flavor, id, c.path, dst)
				return nil
			}
		}
		return nil
	}

	// A target cut short part-way through a record was being extended when
	// the copy stopped; it is newer only for that, and is finished from
	// whichever copy extends it, though no file but a log is brought over
	// one of its own then.
	// (A home whose projects is still a stale link into the person's own
	// folder is appended to there: that folder only gains turns.)
	cut := handoffCutShort(dst)
	info, err := os.Stat(dst)
	if err != nil {
		return nil
	}
	var fork *rota.Account
	for _, c := range copies {
		newer := c.stamp.newer(mine)
		if !newer && !cut && !info.IsDir() {
			break // and neither is any after it
		}
		// A folder is looked at against older copies too, for the files
		// a copy cut short left out.
		done, apart, grew, err := handoffExtend(c.path, dst, newer || cut, newer)
		if err != nil {
			return fmt.Errorf("resuming %s from %s: %w", id, c.from, err)
		}
		if grew {
			handoffSide(st, target, flavor, id, c.path, dst)
		}
		if apart && newer && fork == nil {
			fork = c.from
		}
		if done {
			break
		}
	}
	if fork != nil && st.Warn != nil {
		st.Warn(fmt.Sprintf("conversation %s went separate ways on %s and on %s; %s resumes its own, and what was said on %s stays there",
			id[:min(len(id), 8)], target, fork, target, fork))
	}
	return nil
}

// handoffLock is the file in the store's folder that rota's processes take
// while one of them brings a conversation to an account; handoffGuard does
// the same inside one process, where the file lock does not on every system.
const handoffLock = "handoff.lock"

var handoffGuard sync.Mutex

// handoffStamp is how new a copy of a conversation is: when it was last
// written, and how much it holds.
type handoffStamp struct {
	at   time.Time
	size int64
}

// newer reports whether s was written after t, or at the same moment and
// holds more.
func (s handoffStamp) newer(t handoffStamp) bool {
	return s.at.After(t.at) || s.at.Equal(t.at) && s.size > t.size
}

// handoffMeasure measures one copy of a conversation. A file is measured by
// itself. A folder, grok's conversation, is measured by its newest file and
// all of its files' sizes together: a folder's own time changes when an entry
// comes or goes, not when a file in it grows.
func handoffMeasure(path string) (handoffStamp, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return handoffStamp{}, false
	}
	if !info.IsDir() {
		return handoffStamp{info.ModTime(), info.Size()}, true
	}
	files, ok := handoffFiles(path)
	var s handoffStamp
	for _, f := range files {
		if f.ModTime().After(s.at) {
			s.at = f.ModTime()
		}
		s.size += f.Size()
	}
	return s, ok
}

// handoffFiles lists a conversation folder's regular files by their path
// inside it. A temporary file a copy left behind is not one of them: it is
// skipped, and removed once it is an hour old, when no copy can still be
// writing it.
func handoffFiles(dir string) (map[string]fs.FileInfo, bool) {
	files := map[string]fs.FileInfo{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if handoffLeftover(p, info) {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		files[rel] = info
		return nil
	})
	return files, err == nil
}

// handoffLeftover reports whether a file is one of the temporary files a
// copy writes first, and removes it when it is an hour old.
func handoffLeftover(path string, info fs.FileInfo) bool {
	name := filepath.Base(path)
	if !strings.HasPrefix(name, ".rota-") || !strings.HasSuffix(name, ".tmp") {
		return false
	}
	if time.Since(info.ModTime()) > time.Hour {
		_ = os.Remove(path)
	}
	return true
}

// handoffSweep removes what copies left behind in one folder.
func handoffSweep(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			handoffLeftover(filepath.Join(dir, e.Name()), info)
		}
	}
}

// handoffLog reports whether a file is a log, written a record to a line and
// only ever added to: a claude transcript, a codex rollout, grok's history.
func handoffLog(name string) bool { return strings.HasSuffix(name, ".jsonl") }

// handoffCutShort reports whether a copy ends part-way through a record: a
// log whose last byte is not a newline. A CLI writes whole records, so only a
// write cut short leaves one.
func handoffCutShort(path string) bool {
	logs := []string{path}
	if info, err := os.Stat(path); err != nil {
		return false
	} else if info.IsDir() {
		files, _ := handoffFiles(path)
		logs = logs[:0]
		for rel := range files {
			if handoffLog(rel) {
				logs = append(logs, filepath.Join(path, rel))
			}
		}
	}
	for _, p := range logs {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		last := make([]byte, 1)
		info, err := f.Stat()
		if err == nil && info.Size() > 0 {
			if _, err := f.ReadAt(last, info.Size()-1); err == nil && last[0] != '\n' {
				f.Close()
				return true
			}
		}
		f.Close()
	}
	return false
}

// handoffAlias reports whether two paths reach one file or folder.
func handoffAlias(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// How a newer copy of a log stands to the target's.
const (
	handoffEqual  = iota // neither holds a complete record the other lacks
	handoffAhead         // the newer copy goes on from the target's last byte
	handoffBehind        // the target's goes on from the newer copy's last byte
	handoffApart         // they differ: the conversation forked
	handoffUnread        // one of them could not be read through
)

// handoffTail reads the log at newer against the target's log at older, once
// each, and says how the two stand. When newer is ahead, tail is what it holds
// past older's end, up to its last complete line, and was is older as it
// stood when it was read. The tail is held whole, so that it is appended in
// one write, which a CLI appending to the same file cannot split.
func handoffTail(newer, older string) (tail []byte, was fs.FileInfo, how int) {
	o, err := os.Open(older)
	if err != nil {
		return nil, nil, handoffUnread
	}
	defer o.Close()
	was, err = o.Stat()
	if err != nil || !was.Mode().IsRegular() {
		return nil, nil, handoffUnread
	}
	n, err := os.Open(newer)
	if err != nil {
		return nil, nil, handoffUnread
	}
	defer n.Close()
	if info, err := n.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, nil, handoffUnread
	}
	ob, nb := make([]byte, 64<<10), make([]byte, 64<<10)
	for left := was.Size(); left > 0; left -= int64(len(ob)) {
		k := int(min(left, int64(len(ob))))
		if _, err := io.ReadFull(o, ob[:k]); err != nil {
			return nil, nil, handoffUnread // shorter than it was: being rewritten
		}
		m, err := io.ReadFull(n, nb[:k])
		if !bytes.Equal(ob[:m], nb[:m]) {
			return nil, was, handoffApart
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, was, handoffBehind
		}
		if err != nil {
			return nil, nil, handoffUnread
		}
	}
	rest, err := io.ReadAll(n)
	if err != nil {
		return nil, nil, handoffUnread
	}
	end := bytes.LastIndexByte(rest, '\n')
	if end < 0 {
		return nil, was, handoffEqual
	}
	return rest[:end+1], was, handoffAhead
}

// handoffExtend gives the target's copy at older what the newer copy holds
// past it. grow lets it add to the target's logs at all; replace lets a file
// that is not a log be put over the target's own, which only a copy newer
// than the target's may do. done says the target has been dealt with, so no
// other copy need be looked at: it was extended, it was found being written
// to and left alone, or its folder now has what a copy cut short left out.
// apart says the two have forked, and nothing was written. grew says a
// transcript that is one file was added to.
func handoffExtend(newer, older string, grow, replace bool) (done, apart, grew bool, err error) {
	info, err := os.Stat(older)
	if err != nil {
		return false, false, false, nil
	}
	if !info.IsDir() {
		if !grow {
			return false, false, false, nil
		}
		tail, was, how := handoffTail(newer, older)
		switch how {
		case handoffApart:
			return false, true, false, nil
		case handoffAhead:
			appended, err := handoffAppend(older, was, tail)
			return true, false, appended && err == nil, err
		}
		return false, false, false, nil
	}
	done, apart, err = handoffExtendFolder(newer, older, grow, replace)
	return done, apart, false, err
}

// handoffExtendFolder is handoffExtend for a conversation that is a folder.
func handoffExtendFolder(newer, older string, grow, replace bool) (done, apart bool, err error) {

	theirs, ok := handoffFiles(newer)
	ours, ok2 := handoffFiles(older)
	if !ok || !ok2 {
		return false, false, nil
	}
	type growth struct {
		rel  string
		tail []byte
		was  fs.FileInfo
	}
	var grows []growth
	ahead, behind := false, false
	for _, rel := range slices.Sorted(maps.Keys(ours)) {
		if !handoffLog(rel) {
			continue
		}
		if _, there := theirs[rel]; !there {
			behind = true // a log only the target has
			continue
		}
		tail, was, how := handoffTail(filepath.Join(newer, rel), filepath.Join(older, rel))
		switch how {
		case handoffUnread:
			return false, false, nil
		case handoffApart:
			return false, true, nil
		case handoffBehind:
			behind = true
		case handoffAhead:
			ahead = true
			grows = append(grows, growth{rel, tail, was})
		}
	}
	for rel := range theirs {
		if _, there := ours[rel]; !there && handoffLog(rel) {
			ahead = true // a log only the newer copy has
		}
	}
	switch {
	case ahead && behind:
		return false, true, nil
	case behind:
		return false, false, nil
	case !ahead:
		// The logs are the same: a copy cut short may have left out a
		// file beside them, which is brought now, over nothing.
		wrote, err := handoffBring(newer, older, theirs, ours, false)
		return wrote, false, err
	case !grow:
		return false, false, nil
	}
	for _, g := range grows {
		appended, err := handoffAppend(filepath.Join(older, g.rel), g.was, g.tail)
		if err != nil {
			return true, false, err
		}
		if !appended {
			return true, false, nil // its CLI is writing to it: nothing more is brought
		}
	}
	_, err = handoffBring(newer, older, theirs, ours, replace)
	return true, false, err
}

// handoffBring puts into the target's folder at older the files of the newer
// copy that are not logs the target has: a log only the newer copy has, and
// every other file, over the target's own only when replace is set.
func handoffBring(newer, older string, theirs, ours map[string]fs.FileInfo, replace bool) (wrote bool, err error) {
	for _, rel := range slices.Sorted(maps.Keys(theirs)) {
		_, there := ours[rel]
		if there && (handoffLog(rel) || !replace) {
			continue
		}
		put, err := handoffPut(filepath.Join(newer, rel), filepath.Join(older, rel), there)
		if err != nil {
			return wrote, err
		}
		wrote = wrote || put
	}
	return wrote, nil
}

// handoffSide brings what Claude Code keeps beside a transcript that has just
// been copied or extended: the folder named for the conversation next to it,
// which holds its subagents' transcripts and the tool output too large for
// it. Every regular file there that the target lacks is copied from the same
// copy the transcript came from, at the same path inside the folder; one the
// target has is left as it is. Links are not followed, on either side, and
// nothing outside the two folders is read or written. A file that cannot be
// brought does not undo the transcript: the store's Warn is told, and a later
// copy of the transcript brings it.
func handoffSide(st *store.Store, target *rota.Account, flavor, id, src, dst string) {
	if flavor != "claude" {
		return
	}
	from, ok := handoffSideRoot(src)
	to, ok2 := handoffSideRoot(dst)
	if !ok || !ok2 {
		return
	}
	if info, err := os.Lstat(from); err != nil || !info.IsDir() {
		return // none to bring, or a link, which is not followed
	}
	var failed []error
	_ = filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			failed = append(failed, err)
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // a folder is walked into; a link or device is not copied
		}
		info, err := d.Info()
		if err != nil {
			failed = append(failed, err)
			return nil
		}
		if handoffLeftover(p, info) {
			return nil
		}
		rel, err := filepath.Rel(from, p)
		if err == nil {
			err = handoffSidePut(from, to, rel)
		}
		if err != nil {
			failed = append(failed, err)
		}
		return nil
	})
	if len(failed) > 0 && st.Warn != nil {
		st.Warn(fmt.Sprintf("conversation %s came to %s without %d of the files kept beside it: %v",
			id[:min(len(id), 8)], target, len(failed), failed[0]))
	}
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

// handoffSidePut copies the file at rel inside the side folder from to the
// same place inside to, unless something is already there. Every folder on
// the way, in both, must be a folder and not a link, or the file is refused;
// the target's missing folders are made 0700.
func handoffSidePut(from, to, rel string) error {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if !filepath.IsLocal(rel) || slices.Contains(parts, "..") || slices.Contains(parts, ".") {
		return fmt.Errorf("%s is not inside %s", rel, from)
	}
	if err := handoffSideDir(to); err != nil {
		return err
	}
	src, dst := from, to
	for i, part := range parts {
		src, dst = filepath.Join(src, part), filepath.Join(dst, part)
		last := i == len(parts)-1
		info, err := os.Lstat(src)
		if err != nil {
			return err
		}
		if last && !info.Mode().IsRegular() || !last && !info.IsDir() {
			return fmt.Errorf("%s is not a plain file or folder", src)
		}
		if !last {
			if err := handoffSideDir(dst); err != nil {
				return err
			}
		}
	}
	if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
		return err // there already, whatever it is: left as it is
	}
	_, err := handoffPut(src, dst, false)
	return err
}

// handoffSideDir makes sure dir is a folder and not a link, making it, 0700,
// when it is not there.
func handoffSideDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a plain folder", dir)
	}
	return nil
}

// handoffCopy writes copied bytes. Tests stand in for it to fail half-way.
var handoffCopy = io.Copy

// handoffAppend adds tail to the end of the file at path, which must still be
// the file was describes: one written to since, by a CLI running on it, is left
// as it is. It stays the same file, with its owner and mode, so a CLI holding
// it open goes on writing to it, and a write cut short leaves it a longer
// start of the copy it was extended from, which the next resume finishes.
func handoffAppend(path string, was fs.FileInfo, tail []byte) (bool, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	now, err := f.Stat()
	if err != nil {
		return false, err
	}
	if !os.SameFile(now, was) || now.Size() != was.Size() || !now.ModTime().Equal(was.ModTime()) {
		return false, nil
	}
	if _, err := handoffCopy(f, bytes.NewReader(tail)); err != nil {
		return false, err
	}
	if err := f.Sync(); err != nil {
		return false, err
	}
	return true, f.Close()
}

// handoffCreate copies a conversation the target does not hold to dst, a file
// or a folder of them, and says whether anything was written.
func handoffCreate(src, dst string) (bool, error) {
	info, err := os.Stat(src)
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return handoffPut(src, dst, false)
	}
	files, ok := handoffFiles(src)
	if !ok {
		return false, fmt.Errorf("%s could not be read through", src)
	}
	return handoffBring(src, dst, files, nil, false)
}

// handoffPut writes src's bytes to dst, a log's to its last complete line,
// through a temporary file beside dst, so dst is never half written. A new
// file is linked into place, which never replaces one that has appeared
// there meanwhile; on a filesystem without hard links it is made by a create
// that does not replace one either. Only over, for a folder's file that is
// not a log, replaces what is there. Everything lands 0600/0700: these are
// homes that hold credentials, and the transcript inherits the same caution.
// wrote says dst now holds src's bytes because of this call.
func handoffPut(src, dst string, over bool) (wrote bool, err error) {
	in, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return false, err
	}
	size := info.Size()
	if handoffLog(dst) {
		if size, err = handoffComplete(in, size); err != nil || size == 0 {
			return false, err // nothing finished to copy yet
		}
	}
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	handoffSweep(dir)
	// A name no CLI takes for a conversation: not a .jsonl, not a rollout.
	tmp, err := os.CreateTemp(dir, ".rota-*.tmp")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name()) // once linked, only a second name
	defer tmp.Close()
	n, err := handoffCopy(tmp, io.LimitReader(in, size))
	if err != nil {
		return false, err
	}
	if n != size {
		return false, fmt.Errorf("%s shrank while it was copied", src)
	}
	if err := tmp.Sync(); err != nil {
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if over {
		return true, os.Rename(tmp.Name(), dst)
	}
	err = handoffLink(tmp.Name(), dst)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrExist):
		return false, nil
	case !handoffNoLinks(err):
		return false, err
	}
	// A filesystem without hard links: dst is made by a create that fails
	// on a name already there, so it never replaces one either, and written
	// directly, at its end, so a writer it races is added to, never written
	// over. A write that fails takes it away again; a crash leaves it a start
	// of src cut part-way through a record, which the next resume finishes.
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := in.Seek(0, io.SeekStart); err != nil {
		out.Close()
		os.Remove(dst)
		return false, err
	}
	if n, err := handoffCopy(out, io.LimitReader(in, size)); err != nil || n != size {
		out.Close()
		os.Remove(dst)
		if err == nil {
			err = fmt.Errorf("%s shrank while it was copied", src)
		}
		return false, err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(dst)
		return false, err
	}
	return true, out.Close()
}

// handoffLink links a copy into place. Tests stand in for it to be on a
// filesystem without hard links.
var handoffLink = os.Link

// handoffNoLinks reports whether a link failed because the filesystem makes
// no hard links, or none across these folders, rather than over the name.
func handoffNoLinks(err error) bool {
	if errors.Is(err, errors.ErrUnsupported) || errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EXDEV) {
		return true
	}
	// Windows: ERROR_INVALID_FUNCTION, which FAT gives, and
	// ERROR_NOT_SAME_DEVICE. The same numbers are other errors elsewhere.
	var errno syscall.Errno
	return runtime.GOOS == "windows" && errors.As(err, &errno) && (errno == 1 || errno == 17)
}

// handoffComplete is how much of the first size bytes of f is complete
// records: up to and including its last newline, found from the end.
func handoffComplete(f *os.File, size int64) (int64, error) {
	buf := make([]byte, 64<<10)
	for end := size; end > 0; {
		start := max(end-int64(len(buf)), 0)
		k, err := f.ReadAt(buf[:end-start], start)
		if k < int(end-start) {
			return 0, err
		}
		if i := bytes.LastIndexByte(buf[:k], '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return 0, nil
}

// locate finds the transcript for one session id in one home. For grok the
// answer is the session's directory; for claude and codex the jsonl file.
func locate(flavor, home, id string) (path string, found bool) {
	r, ok := readers[flavor]
	if !ok {
		return "", false
	}
	list, err := r.list(home)
	if err != nil {
		return "", false
	}
	for _, s := range list {
		if !strings.EqualFold(s.ID, id) {
			continue
		}
		if flavor == "grok" {
			return filepath.Dir(s.path), true // the whole session directory
		}
		return s.path, true
	}
	return "", false
}
