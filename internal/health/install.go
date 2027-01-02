package health

import (
	"os"
	"os/exec"
	"strings"
)

// packageManagers are the package managers a fix has an install command
// for, in the order it looks for them.
var packageManagers = []struct{ binary, install string }{
	{"apt-get", "sudo apt-get install"},
	{"dnf", "sudo dnf install"},
	{"pacman", "sudo pacman -S"},
	{"zypper", "sudo zypper install"},
	{"apk", "sudo apk add"},
	{"brew", "brew install"},
}

// InstallCommand installs packages with this machine's package manager, or
// is empty when none is known. The packages it is asked for (git, sudo, acl,
// bubblewrap, socat) carry the same name in each of them.
func InstallCommand(packages ...string) string {
	for _, m := range packageManagers {
		if _, err := exec.LookPath(m.binary); err != nil {
			continue
		}
		install := m.install
		if os.Getuid() == 0 {
			install = strings.TrimPrefix(install, "sudo ")
		}
		return install + " " + strings.Join(packages, " ")
	}
	return ""
}
