package owner

import (
	"fmt"
	"io"
	"io/fs"
	"os"
)

// statFirst is the look before the open: os.Stat, which a test replaces to
// see that the check of what was opened holds by itself.
var statFirst = os.Stat

// ReadPlain reads the file at path whole, when it is a plain file of at most
// max bytes, and gives its mode as well, for Only. It is how a server reads
// a file a person names in its configuration at start — server.toml, the
// token file, the certificate pair — so that a FIFO or a device there is
// refused at once instead of holding the start up for ever. The file is
// opened as OpenPlain opens it.
//
// An error that is not the open's names path: "<path> is not a plain file",
// "<path> holds more than <max> bytes". The open's own error is returned as
// it is, so fs.ErrNotExist is still that. The bound holds for what is read
// as well as for the size the file claims, which a file under /proc gives
// as 0.
func ReadPlain(path string, max int64) ([]byte, fs.FileMode, error) {
	f, fi, err := OpenPlain(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	if fi.Size() > max {
		return nil, 0, fmt.Errorf("%s holds more than %d bytes", path, max)
	}
	raw, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, 0, err
	}
	if int64(len(raw)) > max {
		return nil, 0, fmt.Errorf("%s holds more than %d bytes", path, max)
	}
	return raw, fi.Mode(), nil
}

// OpenPlain opens the file at path for reading when it is a plain file, and
// gives what the opened file says of itself; anything else is refused at
// once, "<path> is not a plain file". The caller closes what it is given.
//
// A link is followed, as one to a certificate or a secret is often made.
// What is at path is looked at first, so that a FIFO or a device is not
// opened at all (Windows has no open that does not wait on one); the open
// then does not wait either (noWait), and what was opened is checked again,
// since it may no longer be what was looked at. A regular file ignores the
// flag, and is read as it always was. The open's own error is returned as it
// is.
func OpenPlain(path string) (*os.File, fs.FileInfo, error) {
	if fi, err := statFirst(path); err == nil && !fi.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a plain file", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|noWait, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, nil, fmt.Errorf("%s is not a plain file", path)
	}
	return f, fi, nil
}
