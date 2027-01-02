//go:build !unix

package homefs

// nonblock has no meaning here: such a system has no pipes in a folder.
const nonblock = 0
