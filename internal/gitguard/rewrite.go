package gitguard

// Git looks into a repository nested in a work tree (a submodule) by running
// git there, under the nested repository's own configuration. Any folder with
// a .git that the index records as a commit counts, so an agent can make one.
// .gitmodules, a file of the work tree, overrides the configuration that
// keeps git out of it; only an option on the command line does not give way.
//
// What is lost is small: a submodule on another commit still counts as a
// change, uncommitted files inside it no longer do.

// alwaysConfig goes before every subcommand.
var alwaysConfig = []string{
	"-c", "submodule.recurse=false",
	"-c", "diff.submodule=short",
	"-c", "status.submoduleSummary=false",
}

// stayOut are the options that keep a subcommand out of nested repositories.
var stayOut = map[string][]string{
	"status":     {"--ignore-submodules=dirty"},
	"diff":       {"--ignore-submodules=dirty", "--submodule=short"},
	"diff-index": {"--ignore-submodules=dirty", "--submodule=short"},
	"diff-files": {"--ignore-submodules=dirty", "--submodule=short"},
	"diff-tree":  {"--ignore-submodules=dirty", "--submodule=short"},
	"fetch":      {"--no-recurse-submodules"},
	"pull":       {"--no-recurse-submodules"},
	"push":       {"--no-recurse-submodules"},
}

// rewrite adds the options of stayOut to args, whose subcommand is at sub.
func rewrite(args []string, sub int) []string {
	if sub < 0 {
		return args
	}
	extra := stayOut[args[sub]]
	if extra == nil {
		return args
	}
	out := make([]string, 0, len(args)+len(extra))
	out = append(out, args[:sub+1]...)
	out = append(out, extra...)
	return append(out, args[sub+1:]...)
}

// subcommand is the index of git's subcommand in args, after git's own
// options; -1 when there is none.
func subcommand(args []string) int {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-c" || a == "-C" || a == "--git-dir" || a == "--work-tree" || a == "--namespace" || a == "--config-env":
			i++
		case len(a) == 0 || a[0] != '-':
			return i
		}
	}
	return -1
}
