//go:build !linux && !darwin

package main

// unitPath is "" here: there is no supervisor to install the daemon under.
func unitPath(string) string { return "" }
