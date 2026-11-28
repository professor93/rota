//go:build !race

package wire

// wireRandomStrings is how many random strings a check builds: 300,000, and
// fewer under -race (race_test.go).
const wireRandomStrings = 300000
