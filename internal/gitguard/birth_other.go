//go:build !linux && !darwin

package gitguard

// birth is when a file was made, which is not read here.
func birth(string) int64 { return 0 }
