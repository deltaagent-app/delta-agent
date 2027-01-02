package sandbox

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// The system call filter of a box. Namespaces hide files, processes and the
// network, but not these: the terminal the box shares with the shell it was
// started from, the kernel's keyring, and a virtual machine's own sockets.
// The rest are parts of the kernel an agent has no use for. A container
// engine's default profile refuses the same calls.

// callTable are an architecture's numbers of the calls the filter looks at; 0
// is one it does not have.
type callTable struct {
	arch uint32
	// ioctl and socket are refused for some of their arguments.
	ioctl, socket uint32
	refused       []uint32
}

// x32Bit marks a call of the x32 ABI, which shares x86-64's architecture and
// has numbers of its own.
const x32Bit = 0x40000000

// callTables are the architectures a process can make calls for, by GOARCH:
// the machine's own and, on x86-64, 32-bit x86. Calls for any other are
// refused, and a machine of another architecture has no filter.
var callTables = map[string][]callTable{
	"amd64": {
		{arch: unix.AUDIT_ARCH_X86_64, ioctl: 16, socket: 41,
			// add_key, request_key, keyctl, perf_event_open, bpf, userfaultfd, io_uring_setup
			refused: []uint32{248, 249, 250, 298, 321, 323, 425}},
		{arch: unix.AUDIT_ARCH_I386, ioctl: 54, socket: 359,
			// The same, with socketcall: its arguments cannot be looked at.
			refused: []uint32{286, 287, 288, 336, 357, 374, 425, 102}},
	},
	"arm64": {
		{arch: unix.AUDIT_ARCH_AARCH64, ioctl: 29, socket: 198,
			refused: []uint32{217, 218, 219, 241, 280, 282, 425}},
	},
}

// Offsets in struct seccomp_data. Both architectures are little-endian, so
// the low half of an argument comes first.
const (
	offCall = 0
	offArch = 4
	offArg0 = 16
	offArg1 = 24
)

// seccompFilter is the filter for a machine of goarch.
func seccompFilter(goarch string) ([]unix.SockFilter, error) {
	tables := callTables[goarch]
	if tables == nil {
		return nil, fmt.Errorf("there is no system call filter for %s processors", goarch)
	}
	const (
		load  = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
		equal = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
		least = unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K
		ret   = unix.BPF_RET | unix.BPF_K
	)
	refuse := unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)}
	unknown := unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)}
	allow := unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW}

	prog := []unix.SockFilter{{Code: load, K: offArch}}
	for _, t := range tables {
		block := []unix.SockFilter{{Code: load, K: offCall}}
		if t.arch == unix.AUDIT_ARCH_X86_64 {
			block = append(block, unix.SockFilter{Code: least, Jf: 1, K: x32Bit}, unknown)
		}
		for _, nr := range t.refused {
			block = append(block, unix.SockFilter{Code: equal, Jf: 1, K: nr}, refuse)
		}
		for _, c := range []struct {
			call, offset uint32
			values       []uint32
		}{
			// The kernel takes both arguments as 32 bits, so the low half is
			// all there is to compare.
			{t.ioctl, offArg1, []uint32{unix.TIOCSTI, unix.TIOCLINUX}},
			{t.socket, offArg0, []uint32{unix.AF_VSOCK}},
		} {
			body := []unix.SockFilter{{Code: load, K: c.offset}}
			for _, v := range c.values {
				body = append(body, unix.SockFilter{Code: equal, Jf: 1, K: v}, refuse)
			}
			body = append(body, allow)
			block = append(block, unix.SockFilter{Code: equal, Jf: uint8(len(body)), K: c.call})
			block = append(block, body...)
		}
		block = append(block, allow)
		prog = append(prog, unix.SockFilter{Code: equal, Jf: uint8(len(block)), K: t.arch})
		prog = append(prog, block...)
	}
	return append(prog, unknown), nil
}

// filterFile is a pipe bwrap reads this machine's filter from.
func filterFile() (*os.File, error) {
	prog, err := seccompFilter(runtime.GOARCH)
	if err != nil {
		return nil, err
	}
	var raw bytes.Buffer
	if err := binary.Write(&raw, binary.NativeEndian, prog); err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer w.Close()
	if _, err := w.Write(raw.Bytes()); err != nil {
		return nil, err
	}
	return r, nil
}
