//go:build race

package wire

// wireRandomStrings is how many random strings a check builds: fewer under
// -race, which is some fifty times slower; the normal run keeps 300,000.
const wireRandomStrings = 20000
