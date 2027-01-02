package container

// oomGuardScript looks each second whether the kernel ended a process of the
// container for want of memory, and then ends all the others. It reads the
// container's own cgroup; where that is not there (cgroup v1, or the machine's
// cgroup namespace) it does nothing. kill -1 spares the container's init,
// which ends once the command has.
const oomGuardScript = `platform_f=/sys/fs/cgroup/memory.events; [ -r $platform_f ] && ` +
	`(while sleep 1; do while read -r k v; do [ "$k" = oom_kill ] && [ "$v" -gt 0 ] && kill -9 -1; done <$platform_f; done ` +
	`</dev/null >/dev/null 2>&1 &); unset platform_f; exec "$0" "$@"`

// OOMGuardArgv is argv in a container that ends as a whole once one of its
// processes is out of memory. The kernel ends only that one, as no engine sets
// memory.oom.group, and a program that lost a process may never answer again.
// It needs an init (RunOptions).
func OOMGuardArgv(argv ...string) []string {
	return append([]string{"/bin/sh", "-c", oomGuardScript}, argv...)
}
