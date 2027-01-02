//go:build !linux

package confine

const self = ""

func supported() bool { return false }
