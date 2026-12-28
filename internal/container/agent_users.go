package container

import (
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// A project image names the agent's own user. Its features installed for
// the user the image is made for (_REMOTE_USER: the definition's
// remoteUser, else the image's), and a folder one of them makes writable
// only to a group of its own (the Go feature's GOPATH, /go, group golang)
// would be read-only to an agent that runs as the operator's uid in no
// group but its own. A folder a feature makes writable only to that user's
// own uid (something under its home, at 755) would stay read-only too when
// that uid is not the operator's. So the agent layer rewrites the image's
// /etc/passwd and /etc/group: when the image's user has another uid it is
// renumbered to the operator's uid and gid (its name, home and shell stay,
// and its old primary group becomes a supplementary group), the operator's
// uid gets the operator's gid as its primary group and the groups of the
// image's user, its primary group included, but never root's group (gid
// 0). Before the rewritten files are copied in, the layer chowns the files
// the image's user owned to the agent's uid in the container (the
// operator's, or 0 under a rootless Docker, whose agent is its root), as
// the Dev Containers CLI's updateRemoteUserUID does. Task containers of such
// an image run as the
// bare uid (Spec.AgentGroups), so the engine gives the process the groups
// the image's files name: Docker and Podman ignore those files when the
// group is given too (uid:gid), which is how every other image runs.
//
// The files are rewritten by awk in Delta Agent's built-in image, from copies
// of the project image's, never by a tool of the project image, and copied
// back as the layer's last change to the file system: a definition (which
// an agent can edit) decides which groups its own user is in, never the
// agent's primary group, never root's group, and nothing about the run's
// options. The rewrite is defensive about what the engines read: the
// agent's entry is the first line of /etc/passwd, so it is the one an
// engine and getpwuid find for the uid whatever other lines say; and the
// agent's name is taken out of every member list, then put back only into
// groups whose id is a plain positive number below 2^32-1, so no line an
// engine would read as gid 0 lists it. Root is put into the same groups, as
// the agent is root under a rootless Docker. The old uid to chown (0 when
// the user was not renumbered) is written beside the rewritten files for
// the final stage to apply.
//
// The agent's entry has the container home as its home directory, the
// $HOME every task container gets, so a tool that reads the home from
// passwd (ssh, getent) finds the same folder as one that reads $HOME. With
// it the image's files are complete: a rootful Docker mounts no passwd and
// group files of Delta Agent's over them (RunOptions), so the image's own
// group names show (`id` prints golang, `ls -l /go` root golang), as they
// do under Podman.

// agentUsers is how a layered image names the agent.
type agentUsers struct {
	uid, gid int
	// owner is the uid the agent's process has in the container: uid, or
	// 0 under a rootless Docker, whose agent is the container's root.
	// Files the image's user owned are chowned to it.
	owner int
	// name and group are the operator's user and group names, which a new
	// entry takes when the image has no user of uid and they are free.
	name, group string
	// home is the agent's home directory: the container home, which is
	// $HOME in the container. Empty keeps the home the image gives the uid,
	// else /.
	home string
	// remoteUser and containerUser are the definition's; the build takes
	// the image's own when they are empty (imageUsers).
	remoteUser, containerUser string
}

// newAgentUsers is the agent's user for an image the operator's uid and gid
// run (or, with agentRoot, the container's root), with home (the container
// home) as its home directory; nil for root's, which an image leaves as it
// is. A home a passwd line cannot hold keeps the image's.
func newAgentUsers(uid, gid int, home, remoteUser, containerUser string, agentRoot bool) *agentUsers {
	if uid <= 0 || gid <= 0 {
		return nil
	}
	u := &agentUsers{uid: uid, gid: gid, owner: uid, remoteUser: remoteUser, containerUser: containerUser}
	if agentRoot {
		u.owner = 0
	}
	if passwdHomeOK(home) {
		u.home = filepath.Clean(home)
	}
	if v, err := user.LookupId(strconv.Itoa(uid)); err == nil && passwdNameOK(v.Username) && v.Username != "root" {
		u.name = v.Username
	}
	if v, err := user.LookupGroupId(strconv.Itoa(gid)); err == nil && passwdNameOK(v.Name) && v.Name != "root" {
		u.group = v.Name
	}
	return u
}

// passwdHomeOK keeps a home directory a passwd line can hold and the users
// stage can pass to awk as it is: an absolute path without a colon (the
// field separator), a backslash (awk reads -v values for escapes) or a
// control character.
func passwdHomeOK(s string) bool {
	if !filepath.IsAbs(s) || len(s) > 4096 {
		return false
	}
	for _, r := range s {
		if r == ':' || r == '\\' || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// usersStageName is the agent layer's stage that writes the users.
const usersStageName = "platform-users"

// RemoteUserArg is the build argument that names the user a project image
// is made for: the user its features installed for (imageUsers).
const RemoteUserArg = "DELTA_AGENT_REMOTE_USER"

// usersDir is where the users stage keeps its copies.
const usersDir = "/platform-users"

// usersStage is the agent layer's stage that rewrites the passwd and group
// files of the stage named project.
func (u *agentUsers) usersStage(project string) string {
	var b strings.Builder
	b.WriteString(`
# The agent's user: the project image's /etc/passwd and /etc/group, rewritten
# here, in Delta Agent's own image, so that uid ` + strconv.Itoa(u.uid) + ` has group ` + strconv.Itoa(u.gid) + ` and the groups of
# the user the image is made for (` + RemoteUserArg + `, which Delta Agent passes),
# never root's group. Task containers run as uid ` + strconv.Itoa(u.uid) + ` and get these groups.
`)
	if u.home != "" {
		b.WriteString("# Its home is the container home, $HOME in every task container.\n")
	}
	if u.remoteUser != "" || u.containerUser != "" {
		b.WriteString("# The definition names remoteUser " + orNone(u.remoteUser) +
			" and containerUser " + orNone(u.containerUser) + ".\n")
	}
	b.WriteString("FROM " + BuiltinImage() + " AS " + usersStageName + "\n")
	b.WriteString("ARG " + RemoteUserArg + "\n")
	b.WriteString("COPY --from=" + project + " /etc/passwd /etc/group " + usersDir + "/\n")
	b.WriteString(`RUN set -e; mkdir ` + usersDir + `/out; \
    awk -v uid=` + strconv.Itoa(u.uid) + ` -v gid=` + strconv.Itoa(u.gid) +
		` -v name=` + shellQuote(u.name) + ` -v group=` + shellQuote(u.group) +
		` -v chome=` + shellQuote(u.home) +
		` -v remote="$` + RemoteUserArg + `" -v out=` + usersDir + `/out ' \
`)
	for _, line := range usersProgramLines {
		b.WriteString("      " + line + " \\\n")
	}
	b.WriteString("    ' " + usersDir + "/passwd " + usersDir + "/group; \\\n" +
		"    chmod 0644 " + usersDir + "/out/passwd " + usersDir + "/out/group " + usersDir + "/out/renumber\n")
	return b.String()
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// usersProgram is the awk program usersStage runs, on one line as the
// Dockerfile's line continuations join it.
func usersProgram() string { return strings.Join(usersProgramLines, " ") }

// usersProgramLines is the awk program that rewrites the image's users. It
// reads passwd, then group, and writes both into the folder out; its
// variables are uid and gid (the agent's), name and group (the names a new
// entry takes when free), chome (the agent's home; empty keeps the one the
// image gives the uid, else /) and remote (the image's user). Every statement
// ends with a semicolon or a brace, since the Dockerfile joins the lines
// into one; it runs in mawk and gawk.
var usersProgramLines = []string{
	`function trim(s) { sub(/^[ \t\r]+/, "", s); sub(/[ \t\r]+$/, "", s); return s; }`,
	`function loose(s) { gsub(/[^A-Za-z0-9_.-]/, "", s); return s; }`,
	`function clean(s) { return s ~ /^[A-Za-z_][A-Za-z0-9_.-]*$/ && length(s) <= 32 && s != "root"; }`,
	`function gidok(s) { return s ~ /^[0-9]+$/ && length(s) <= 10 && s + 0 > 0 && s + 0 < 4294967295; }`,
	`function isuid(s, id) { return s ~ /^[+]?[0-9]+$/ && s + 0 == id + 0; }`,
	`function pinid(s) { return s ~ /^[+]?[0-9]+$/ && length(s) <= 11 && s + 0 > 0 && s + 0 < 4294967295; }`,
	`function member(list, who,   t, k, j) { k = split(list, t, ","); for (j = 1; j <= k; j++) if (t[j] == who) return 1; return 0; }`,
	`BEGIN { FS = ":"; }`,
	`FILENAME == ARGV[1] { pw[++np] = $0; next; }`,
	`{ gr[++ng] = $0; }`,
	`END {`,
	`  agent = ""; oldgid = ""; rname = ""; rgid = ""; ruid = ""; rindex = 0; renum = 0; remold = 0; rhas = 0;`,
	`  gecos = "Delta Agent agent"; home = "/"; shell = "/bin/sh";`,
	`  for (i = 1; i <= np; i++) {`,
	`    n = split(trim(pw[i]), f, ":"); if (n < 3) continue; used[loose(f[1])] = 1;`,
	`    if (rindex == 0 && (remote ~ /^[0-9]+$/ ? isuid(f[3], remote) : f[1] == remote)) {`,
	`      rindex = i; rname = f[1]; rgid = f[4]; ruid = f[3];`,
	`      if (n >= 7) { rhas = 1; rgecos = f[5]; rhome = f[6]; rshell = f[7]; }`,
	`    }`,
	`  }`,
	`  if (rindex == 0) { rname = "root"; rgid = ""; }`,
	`  if (rindex > 0 && pinid(ruid) && ruid + 0 != uid + 0) { renum = 1; remold = ruid + 0; }`,
	`  if (rindex > 0 && clean(rname) && (renum || isuid(ruid, uid))) {`,
	`    agent = rname; oldgid = rgid;`,
	`    if (rhas) { gecos = rgecos; home = rhome; shell = rshell; }`,
	`  }`,
	`  for (i = 1; i <= np; i++) {`,
	`    n = split(trim(pw[i]), f, ":"); if (n < 3) continue;`,
	`    if (isuid(f[3], uid) || (renum && i == rindex)) skip[i] = 1;`,
	`    if (agent == "" && !renum && isuid(f[3], uid) && clean(f[1])) {`,
	`      agent = f[1]; oldgid = f[4];`,
	`      if (n >= 7) { gecos = f[5]; home = f[6]; shell = f[7]; }`,
	`    }`,
	`  }`,
	`  if (chome != "") home = chome;`,
	`  if (agent == "") {`,
	`    k = split(name " agent delta-agent delta-agent-" uid, c, " ");`,
	`    for (j = 1; j <= k; j++) if (clean(c[j]) && !(c[j] in used)) { agent = c[j]; break; }`,
	`  }`,
	`  if (agent == "") { print "delta-agent: no free user name for the agent" > "/dev/stderr"; exit 1; }`,
	`  for (i = 1; i <= ng; i++) {`,
	`    n = split(trim(gr[i]), f, ":"); if (n < 3) continue; gnames[loose(f[1])] = 1;`,
	`    if (!gidok(f[3])) continue;`,
	`    g = f[3] + 0; if (g == gid + 0) hasgid = 1;`,
	`    m = n >= 4 ? f[4] : "";`,
	`    if (member(m, rname)) { joina[g] = 1; joinr[g] = 1; }`,
	`    if (member(m, agent)) joina[g] = 1;`,
	`  }`,
	`  if (gidok(rgid)) { joina[rgid + 0] = 1; joinr[rgid + 0] = 1; }`,
	`  if (gidok(oldgid)) joina[oldgid + 0] = 1;`,
	`  delete joina[gid + 0];`,
	`  pout = out "/passwd"; gout = out "/group"; rout = out "/renumber";`,
	`  print agent ":x:" uid ":" gid ":" gecos ":" home ":" shell > pout;`,
	`  for (i = 1; i <= np; i++) if (!(i in skip)) print pw[i] > pout;`,
	`  for (i = 1; i <= ng; i++) {`,
	`    n = split(trim(gr[i]), f, ":");`,
	`    if (n < 3) { print gr[i] > gout; continue; }`,
	`    g = gidok(f[3]) ? f[3] + 0 : -1; ms = ""; changed = 0;`,
	`    k = n >= 4 ? split(f[4], t, ",") : 0;`,
	`    for (j = 1; j <= k; j++) { if (loose(t[j]) == agent) { changed = 1; continue; } ms = ms (ms == "" ? "" : ",") t[j]; }`,
	`    if (g in joina) { ms = ms (ms == "" ? "" : ",") agent; changed = 1; }`,
	`    if ((g in joinr) && !member(ms, "root")) { ms = ms (ms == "" ? "" : ",") "root"; changed = 1; }`,
	`    if (!changed) { print gr[i] > gout; continue; }`,
	`    line = f[1] ":" f[2] ":" f[3] ":" ms; for (j = 5; j <= n; j++) line = line ":" f[j];`,
	`    print line > gout;`,
	`  }`,
	`  if (!hasgid) {`,
	`    k = split(group " " agent " delta-agent", c, " ");`,
	`    for (j = 1; j <= k; j++) if (clean(c[j]) && !(c[j] in gnames)) { print c[j] ":x:" gid ":" > gout; break; }`,
	`  }`,
	`  print remold + 0 > rout;`,
	`  close(pout); close(gout); close(rout);`,
	`}`,
}
