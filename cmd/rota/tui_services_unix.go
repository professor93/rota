//go:build linux || darwin

package main

// unitPath is where the service unit of the store at home is, installed or
// not: systemd's user unit on Linux, launchd's agent on macOS. It is "" when
// that place cannot be known, as with no home directory.
func unitPath(home string) string {
	path, err := unitFile(home)
	if err != nil {
		return ""
	}
	return path
}
