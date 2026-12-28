package termhost

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"sort"

	"golang.org/x/sys/unix"
)

// Darwin can refuse TIOCGPGRP when the caller does not own the
// controlling terminal. Read the shell session's foreground group instead.
func (p *pane) foregroundPgrp() (int, error) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", p.shellPID)
	if err != nil {
		return 0, err
	}
	if int(k.Eproc.Pgid) != p.shellPID {
		return 0, unix.ESRCH
	}
	return int(k.Eproc.Tpgid), nil
}

// Ask the kernel for this foreground group only. Process names remain
// available even if a member exits before we can read its arguments.
func processesInGroup(pgrp int) ([]processEntry, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgrp)
	if err != nil {
		return nil, err
	}
	out := make([]processEntry, 0, len(procs))
	for _, k := range procs {
		p := processEntry{PID: int(k.Proc.P_pid), Name: unix.ByteSliceToString(k.Proc.P_comm[:])}
		if raw, err := unix.SysctlRaw("kern.procargs2", p.PID); err == nil {
			p.Argv = darwinArgv(raw)
			// macOS may name a script after its interpreter. Match the
			// executable script in the first argument of a shebang launch.
			if len(p.Argv) > 1 && filepath.IsAbs(p.Argv[1]) {
				switch p.Name {
				case "sh", "bash", "zsh", "node", "bun", "python3":
					p.Name = filepath.Base(p.Argv[1])
				}
			}
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, nil
}

// KERN_PROCARGS2 begins with argc, the executable path and NUL padding.
// Stop at argc because environment strings may follow the last argument.
func darwinArgv(raw []byte) []string {
	if len(raw) < 4 {
		return nil
	}
	argc := binary.NativeEndian.Uint32(raw)
	_, args, ok := bytes.Cut(raw[4:], []byte{0})
	if !ok {
		return nil
	}
	args = bytes.TrimLeft(args, "\x00")
	var argv []string
	for range argc {
		arg, rest, ok := bytes.Cut(args, []byte{0})
		if !ok {
			return nil
		}
		argv = append(argv, string(arg))
		args = rest
	}
	return argv
}
