package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"text/tabwriter"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// delta-agent user manages the user accounts in the database itself,
// so it works with the server stopped and is the way back in when nobody
// can sign in as an admin. It runs beside a server too: the server sees a
// change within seconds (it caches who a session is for 10 s). Passwords are
// read from stdin, never from argv; on a terminal they are asked twice
// without echo.
//
// An admin's password may also open the secrets key (a key slot).
// This command cannot wrap the key under a new password, since it does not
// hold the key: setting a password drops the password's slot from the key
// file instead, and taking the admin role away, disabling or removing an
// account drops those of its passkeys too. The admin's next sign-in
// while the key is open adds them again.
//
// With accounts and no [server] token_sha256 the key is locked with admins'
// key slots alone. Then a change that would take away the last
// password or passkey that opens it is refused without --force, and with --force the
// slot stays (secretbox keeps the last one) though the server stops using
// it.
//
// --projects limits an operator or viewer to some projects and
// --all-projects gives every one back, checked by the
// orchestrator's own functions, so the API and this command refuse the same.

const userUsage = `usage: delta-agent user COMMAND [--config PATH]

  list                         show every account
  add NAME --role ROLE         add an account (admin, operator or viewer;
      [--name "Display Name"]  the first must be an admin); password on stdin
      [--projects LIST]
  passwd NAME                  set a new password (stdin); signs them out everywhere
  role NAME ROLE               change an account's role, or (with the role it has)
      [--projects LIST |       only which projects it reaches
       --all-projects]
  disable NAME | enable NAME   switch an account off (signs it out) or on
  remove NAME                  delete an account, its sessions, tokens, passkeys and personal secrets

  --projects limits an operator or viewer to the projects in LIST, with a role
  in each: "Atlas:operator,Pulse:viewer". A project is its name, id or
  directory, and its role operator or viewer, never above the account's own.
  LIST replaces the projects the account had; "" leaves it none. An account has
  every project until it is limited, --all-projects gives them all back, and an
  admin always has them all. Without either flag, role keeps the account's
  projects.

  A password add or passwd sets signs in on its own for 24 hours, even where
  [auth] require = "strong" or the account has passkeys: the way back in for a
  lost passkey or a provider that is down.

  passwd, role, disable and remove refuse to take away the last password or
  passkey that opens a secrets key no operator token opens; --force goes ahead,
  and the stored connection and secret values may then be lost for good.
`

// userCLI is what the user commands need, so the tests can supply a store,
// stdin and a terminal.
type userCLI struct {
	st       *store.Store
	in       *bufio.Reader
	out      io.Writer
	terminal bool
	// echo turns the terminal's echo on or off around a password.
	echo func(on bool)
	// keyPath is the secrets key file, whose slot of an account a change
	// drops; "" when there is none to look at.
	keyPath string
	// tokenHash is whether config.toml holds [server] token_sha256: without
	// it, accounts lock the key with admins' passwords alone.
	tokenHash bool
	// force goes ahead with a change that leaves nothing that opens the key.
	force bool
	// projects is --projects: the projects add or role limits the account
	// to; nil without the flag, while "" limits it to none.
	projects *string
	// allProjects is --all-projects: the account gets every project.
	allProjects bool
}

func runUser(args []string) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(os.Stderr, userUsage)
		os.Exit(2)
	}
	fs := flag.NewFlagSet("user "+args[0], flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file")
	role := fs.String("role", "", "with add, the account's role: admin, operator or viewer")
	name := fs.String("name", "", "with add, the display name")
	force := fs.Bool("force", false, "with passwd, role, disable or remove, go ahead even when no password or passkey would open the secrets key any more")
	projects := fs.String("projects", "", "with add or role, limit the account to these projects: PROJECT:ROLE, separated by commas")
	allProjects := fs.Bool("all-projects", false, "with add or role, give the account every project")
	cmd := args[0]
	positional, flags := splitUserArgs(fs, args[1:])
	_ = fs.Parse(flags)
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		os.Exit(1)
	}
	st, err := store.Open(cfg.Server.DB, storeOptions(cfg, nil)...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: open database: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = st.Close() }()
	cli := userCLI{
		st: st, in: bufio.NewReader(os.Stdin), out: os.Stdout, terminal: isTerminal(os.Stdin), echo: sttyEcho,
		tokenHash: cfg.Server.TokenSHA256 != "", force: *force, allProjects: *allProjects,
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "projects" {
			cli.projects = projects
		}
	})
	if path, err := orchestrator.SecretsKeyPath(cfg); err == nil {
		cli.keyPath = path
	}
	if err := cli.run(context.Background(), cmd, positional, *role, *name); err != nil {
		fmt.Fprintf(os.Stderr, "user %s: %v\n", cmd, err)
		_ = st.Close()
		os.Exit(1)
	}
}

// splitUserArgs lets flags follow the positional arguments
// (`delta-agent user add ada --role admin`), which the flag package does not.
// fs says which flags are switches, which take no value from the next
// argument.
func splitUserArgs(fs *flag.FlagSet, args []string) (positional, flags []string) {
	isSwitch := func(arg string) bool {
		f := fs.Lookup(strings.TrimLeft(arg, "-"))
		if f == nil {
			return false
		}
		b, ok := f.Value.(interface{ IsBoolFlag() bool })
		return ok && b.IsBoolFlag()
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			positional = append(positional, a)
			continue
		}
		flags = append(flags, a)
		if !strings.Contains(a, "=") && !isSwitch(a) && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			flags = append(flags, args[i+1])
			i++
		}
	}
	return positional, flags
}

func (c userCLI) run(ctx context.Context, cmd string, args []string, role, name string) error {
	need := func(n int) error {
		if len(args) != n {
			return fmt.Errorf("expected %d argument(s)\n\n%s", n, userUsage)
		}
		return nil
	}
	if c.projects != nil || c.allProjects {
		switch {
		case cmd != "add" && cmd != "role":
			return errors.New("--projects and --all-projects go with add or role")
		case c.projects != nil && c.allProjects:
			return errors.New("give --projects or --all-projects, not both")
		}
	}
	switch cmd {
	case "list":
		if err := need(0); err != nil {
			return err
		}
		return c.list(ctx)
	case "add":
		if err := need(1); err != nil {
			return err
		}
		return c.add(ctx, args[0], role, name)
	case "passwd":
		if err := need(1); err != nil {
			return err
		}
		return c.passwd(ctx, args[0])
	case "role":
		if err := need(2); err != nil {
			return err
		}
		return c.change(ctx, args[0], store.UserChange{Role: &args[1]}, "role "+args[1])
	case "disable", "enable":
		if err := need(1); err != nil {
			return err
		}
		off := cmd == "disable"
		return c.change(ctx, args[0], store.UserChange{Disabled: &off}, cmd+"d")
	case "remove":
		if err := need(1); err != nil {
			return err
		}
		return c.remove(ctx, args[0])
	}
	return fmt.Errorf("unknown command\n\n%s", userUsage)
}

func (c userCLI) list(ctx context.Context) error {
	users, err := c.st.ListUsers(ctx)
	if err != nil {
		return err
	}
	if len(users) == 0 {
		fmt.Fprintln(c.out, "No user accounts: sign-in is the operator token, or off. `delta-agent user add NAME --role admin` adds the first.")
		return nil
	}
	names, err := c.projectNames(ctx)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "USERNAME\tNAME\tROLE\tPROJECTS\tSTATE\tLAST SEEN")
	for _, u := range users {
		state, seen := "enabled", "never"
		if u.Disabled() {
			state = "disabled"
		}
		if !u.HasPassword {
			state += ", no password"
		}
		if u.InRecovery(time.Now()) {
			state += ", password alone until " + u.RecoveryUntil.Local().Format(time.DateTime)
		}
		if u.LastSeenAt != nil {
			seen = u.LastSeenAt.Local().Format(time.DateTime)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", u.Username, u.DisplayName, u.Role, userProjects(u.User, names), state, seen)
	}
	return tw.Flush()
}

func (c userCLI) add(ctx context.Context, rawName, role, display string) error {
	username, err := userauth.NormalizeUsername(rawName)
	if err != nil {
		return err
	}
	if !userauth.ValidRole(role) {
		return errors.New("--role must be admin, operator or viewer")
	}
	display, err = userauth.NormalizeDisplayName(display)
	if err != nil {
		return err
	}
	n, _, err := c.st.CountUsers(ctx)
	if err != nil {
		return err
	}
	if n == 0 && role != userauth.RoleAdmin {
		return errors.New("the first account must be an admin: it switches sign-in on for everyone")
	}
	all, given, err := c.projectFlags(ctx)
	if err != nil {
		return err
	}
	limit, grants, err := orchestrator.NewAccountProjects(ctx, c.st, role, all, given)
	if err != nil {
		return err
	}
	password, err := c.readPassword("Password for " + username)
	if err != nil {
		return err
	}
	hash, err := userauth.HashPassword(password)
	if err != nil {
		return err
	}
	recovery := time.Now().UTC().Add(orchestrator.RecoveryWindow)
	u, err := c.st.CreateUser(ctx, store.UserRecord{
		User:         model.User{Username: username, DisplayName: display, Role: role, RecoveryUntil: &recovery, Projects: grants},
		PasswordHash: hash, LimitProjects: limit,
	})
	if errors.Is(err, store.ErrDuplicate) {
		return fmt.Errorf("the username %q is taken", username)
	}
	if err != nil {
		return err
	}
	created := map[string]any{"user": u.ID, "username": u.Username, "role": u.Role, "first": n == 0}
	if limit {
		created["all_projects"], created["projects"] = false, u.Projects
	}
	c.record(ctx, "user.created", created)
	fmt.Fprintf(c.out, "Added %s (%s).\n", u.Username, u.Role)
	if limit {
		c.printProjects(ctx, u.User)
	}
	fmt.Fprint(c.out, recoveryNotice(u.Username, recovery))
	if n == 0 {
		fmt.Fprintln(c.out, "Sign-in is now on: everyone signs in with an account, or with the operator token.")
		if !c.tokenHash {
			fmt.Fprint(c.out, passwordsLockNotice)
		}
	}
	return nil
}

// passwordsLockNotice is the recovery risk of a key locked with admins'
// passwords alone, said before it is locked.
const passwordsLockNotice = `
Without [server] token_sha256, the first admin to sign in with their password
locks the secrets key with it. From then on only admins' passwords and passkeys
open the stored connection and secret values: if every admin loses theirs, the
values are lost for good. To keep a way back in, run ` + "`delta-agent token new`" + ` first.
`

func (c userCLI) passwd(ctx context.Context, name string) error {
	u, err := c.lookup(ctx, name)
	if err != nil {
		return err
	}
	if err := c.keepWayIn(ctx, u, "a new password", orchestrator.OwnPasswordSlot(u.ID)); err != nil {
		return err
	}
	password, err := c.readPassword("New password for " + u.Username)
	if err != nil {
		return err
	}
	hash, err := userauth.HashPassword(password)
	if err != nil {
		return err
	}
	recovery := time.Now().UTC().Add(orchestrator.RecoveryWindow)
	if _, err := c.st.UpdateUser(ctx, u.ID, store.UserChange{PasswordHash: &hash, RecoveryUntil: &recovery}); err != nil {
		return err
	}
	c.record(ctx, "user.changed", map[string]any{"user": u.ID, "username": u.Username, "password_reset": true})
	fmt.Fprintf(c.out, "Set a new password for %s and signed them out everywhere.\n", u.Username)
	fmt.Fprint(c.out, recoveryNotice(u.Username, recovery))
	switch c.dropKeySlot(orchestrator.OwnPasswordSlot(u.ID)) {
	case slotDropped:
		fmt.Fprintln(c.out, "Their old password no longer opens the secrets key; their next sign-in while the key is open lets the new one open it.")
	case slotKept:
		fmt.Fprintln(c.out, "Their old password's slot stays in the secrets key, the last one that opens it, but the server no longer\n"+
			"accepts that password: nothing opens the stored connection and secret values now. Move secrets.key aside\n"+
			"and enter them again.")
	}
	return nil
}

// recoveryNotice says what a password set here allows.
func recoveryNotice(username string, until time.Time) string {
	return fmt.Sprintf("Until %s this password alone signs %s in, even where a passkey or single sign-on\n"+
		"is required and past the account's own passkeys: time to register a new passkey under\n"+
		"Settings > Your account.\n", until.Local().Format(time.DateTime), username)
}

// What dropKeySlot did.
const (
	slotNone = iota
	slotDropped
	// slotKept: the slot is the last of a key locked with admins' key
	// slots alone, so secretbox kept it.
	slotKept
)

// dropKeySlot removes the slots gone matches from the secrets key file and
// says what it did. A failure is printed, not returned: the account change
// itself is done.
func (c userCLI) dropKeySlot(gone func(secretbox.Slot) bool) int {
	if c.keyPath == "" {
		return slotNone
	}
	n, err := secretbox.DropSlots(c.keyPath, gone)
	if errors.Is(err, secretbox.ErrLastSlot) {
		return slotKept
	}
	if err != nil {
		fmt.Fprintf(c.out, "Could not drop the account's slot from the secrets key (%v); the server drops it when it next starts.\n", err)
		return slotNone
	}
	if n > 0 {
		return slotDropped
	}
	return slotNone
}

// keepWayIn refuses, without --force, a change to u that would take away
// the last password or passkey that opens a secrets key locked with admins'
// key slots alone: those gone matches. A key file it cannot read refuses
// nothing: this command is the way back in when no admin can sign in.
func (c userCLI) keepWayIn(ctx context.Context, u *store.UserRecord, what string, gone func(secretbox.Slot) bool) error {
	if c.keyPath == "" || c.force {
		return nil
	}
	last, err := orchestrator.LastKeySlot(ctx, c.st, c.keyPath, gone)
	if err != nil {
		fmt.Fprintf(c.out, "Could not read the secrets key's slots (%v).\n", err)
		return nil
	}
	if !last {
		return nil
	}
	return fmt.Errorf("only %s's sign-in opens the secrets key, and no operator token does:\n"+
		"%s would leave every stored connection and secret value unreadable for good.\n"+
		"Have another admin sign in first with their password or a passkey, which lets theirs open the key\n"+
		"too; or, if %s still knows their password, let them change it under Settings > Your account. Setting\n"+
		"[server] token_sha256 (`delta-agent token new`) and using the token once the key is open adds a way back in.\n"+
		"To go ahead anyway, add --force", u.Username, what, u.Username)
}

// keepAdminWayIn is keepWayIn for a change that leaves u no enabled admin,
// which takes every slot of theirs. For the last admin the store's own
// refusal answers.
func (c userCLI) keepAdminWayIn(ctx context.Context, u *store.UserRecord, what string) error {
	if _, admins, err := c.st.CountUsers(ctx); err == nil && admins <= 1 {
		return nil
	}
	return c.keepWayIn(ctx, u, what, orchestrator.OwnKeySlots(u.ID))
}

func (c userCLI) change(ctx context.Context, name string, ch store.UserChange, what string) error {
	if ch.Role != nil && !userauth.ValidRole(*ch.Role) {
		return errors.New("the role must be admin, operator or viewer")
	}
	u, err := c.lookup(ctx, name)
	if err != nil {
		return err
	}
	if ch.Role != nil {
		all, given, err := c.projectFlags(ctx)
		if err != nil {
			return err
		}
		var grants *[]model.ProjectGrant
		if c.projects != nil {
			grants = &given
		}
		if err := orchestrator.ChangeAccountProjects(ctx, c.st, u.User, all, grants, &ch); err != nil {
			return err
		}
	}
	switch {
	case ch.Role != nil && *ch.Role != userauth.RoleAdmin:
		if err := c.keepAdminWayIn(ctx, u, "taking the admin role away"); err != nil {
			return err
		}
	case ch.Disabled != nil && *ch.Disabled:
		if err := c.keepAdminWayIn(ctx, u, "disabling the account"); err != nil {
			return err
		}
	}
	next, err := c.st.UpdateUser(ctx, u.ID, ch)
	if errors.Is(err, store.ErrLastAdmin) {
		return errors.New("keep at least one enabled admin: make another account an admin first")
	}
	if err != nil {
		return err
	}
	payload := map[string]any{"user": u.ID, "username": u.Username}
	if ch.Role != nil && u.Role != next.Role {
		payload["role"], payload["from_role"] = next.Role, u.Role
	}
	if ch.Disabled != nil {
		payload["disabled"] = next.Disabled()
	}
	orchestrator.NoteAccountProjects(payload, u.User, next.User)
	c.record(ctx, "user.changed", payload)
	fmt.Fprintf(c.out, "%s: %s.\n", u.Username, what)
	if ch.Role != nil && (!u.AllProjects || !next.AllProjects || c.allProjects) {
		c.printProjects(ctx, next.User)
	}
	if next.Role != userauth.RoleAdmin || next.Disabled() {
		switch c.dropKeySlot(orchestrator.OwnKeySlots(u.ID)) {
		case slotDropped:
			fmt.Fprintln(c.out, "Their sign-in no longer opens the secrets key.")
		case slotKept:
			fmt.Fprintln(c.out, "Their slot stays in the secrets key, the last one that opens it, but the server no longer uses it:\n"+
				"nothing opens the stored connection and secret values until they are an enabled admin again.")
		}
	}
	return nil
}

func (c userCLI) remove(ctx context.Context, name string) error {
	u, err := c.lookup(ctx, name)
	if err != nil {
		return err
	}
	if err := c.keepAdminWayIn(ctx, u, "removing the account"); err != nil {
		return err
	}
	if err := c.st.DeleteUser(ctx, u.ID); err != nil {
		if errors.Is(err, store.ErrLastAdmin) {
			return errors.New("keep at least one enabled admin: make another account an admin first")
		}
		return err
	}
	c.record(ctx, "user.deleted", map[string]any{"user": u.ID, "username": u.Username})
	fmt.Fprintf(c.out, "Removed %s.\n", u.Username)
	if c.dropKeySlot(orchestrator.OwnKeySlots(u.ID)) == slotKept {
		fmt.Fprintln(c.out, "Nothing opens the secrets key any more: the stored connection and secret values are lost.\n"+
			"Move secrets.key aside and enter them again.")
	}
	return nil
}

func (c userCLI) lookup(ctx context.Context, name string) (*store.UserRecord, error) {
	username, err := userauth.NormalizeUsername(name)
	if err != nil {
		return nil, err
	}
	u, err := c.st.GetUserByUsername(ctx, username)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("no account is named %q", username)
	}
	return u, err
}

// record puts a change on the settings timeline, saying it came from the
// command line.
func (c userCLI) record(ctx context.Context, typ string, payload map[string]any) {
	payload["via"] = "cli"
	_ = c.st.AppendEvent(ctx, model.TimelineEvent{Type: typ, Payload: payload})
}

// readPassword reads a password from stdin: twice, without echo, on a
// terminal; one line otherwise.
func (c userCLI) readPassword(prompt string) (string, error) {
	if !c.terminal {
		pw, err := readTokenLine(c.in)
		if err != nil {
			return "", fmt.Errorf("read the password from stdin: %w", err)
		}
		return pw, userauth.CheckPassword(pw)
	}
	ask := func(p string) (string, error) {
		fmt.Fprint(c.out, p+": ")
		c.echo(false)
		defer func() {
			c.echo(true)
			fmt.Fprintln(c.out)
		}()
		return readTokenLine(c.in)
	}
	pw, err := ask(prompt)
	if err != nil {
		return "", err
	}
	if err := userauth.CheckPassword(pw); err != nil {
		return "", err
	}
	again, err := ask("Again")
	if err != nil {
		return "", err
	}
	if again != pw {
		return "", errors.New("the passwords differ")
	}
	return pw, nil
}

// sttyEcho switches the terminal's echo through stty; where there is none
// (Windows), the password shows as typed.
func sttyEcho(on bool) {
	arg := "-echo"
	if on {
		arg = "echo"
	}
	cmd := exec.Command("stty", arg)
	cmd.Stdin = os.Stdin
	_ = cmd.Run()
}

// projectFlags reads --projects and --all-projects as the API's
// all_projects and projects: nil and no grants without either flag.
func (c userCLI) projectFlags(ctx context.Context) (*bool, []model.ProjectGrant, error) {
	if c.projects == nil {
		if c.allProjects {
			yes := true
			return &yes, nil, nil
		}
		return nil, nil, nil
	}
	limited := false
	if strings.TrimSpace(*c.projects) == "" {
		return &limited, nil, nil
	}
	projects, err := c.st.ListProjects(ctx, store.ProjectFilter{IncludeArchived: true})
	if err != nil {
		return nil, nil, err
	}
	var grants []model.ProjectGrant
	for _, entry := range strings.Split(*c.projects, ",") {
		// The last colon: a project's name or directory may hold others.
		i := strings.LastIndex(entry, ":")
		if i < 0 || strings.TrimSpace(entry[:i]) == "" || strings.TrimSpace(entry[i+1:]) == "" {
			return nil, nil, fmt.Errorf("--projects: %q is not PROJECT:ROLE, such as Atlas:viewer (a project whose name holds a comma goes by its id)", strings.TrimSpace(entry))
		}
		id, err := matchProject(projects, entry[:i])
		if err != nil {
			return nil, nil, fmt.Errorf("--projects: %w", err)
		}
		grants = append(grants, model.ProjectGrant{ProjectID: id, Role: strings.TrimSpace(entry[i+1:])})
	}
	return &limited, grants, nil
}

// projectNames maps every project's id to its name.
func (c userCLI) projectNames(ctx context.Context) (map[string]string, error) {
	projects, err := c.st.ListProjects(ctx, store.ProjectFilter{IncludeArchived: true})
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(projects))
	for _, p := range projects {
		names[p.ID] = p.Name
	}
	return names, nil
}

// printProjects says which projects u reaches after a change. The change is
// made by then, so a failed read only leaves ids for names.
func (c userCLI) printProjects(ctx context.Context, u model.User) {
	names, _ := c.projectNames(ctx)
	fmt.Fprintf(c.out, "Projects: %s.\n", userProjects(u, names))
}

// userProjects says which projects an account reaches: all, or
// each granted project by name with the role there.
func userProjects(u model.User, names map[string]string) string {
	if u.Role == userauth.RoleAdmin || u.AllProjects {
		return "all"
	}
	if len(u.Projects) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(u.Projects))
	for _, g := range u.Projects {
		name := names[g.ProjectID]
		if name == "" {
			name = g.ProjectID
		}
		parts = append(parts, name+" ("+g.Role+")")
	}
	return strings.Join(parts, ", ")
}
