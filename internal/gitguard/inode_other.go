//go:build !unix

package gitguard

// inode identifies the file at path on its filesystem, 0 when unknown: here
// a replaced folder is not told from the one before it.
func inode(string) uint64 { return 0 }
