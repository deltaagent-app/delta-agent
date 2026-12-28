// Package termhost is Delta Agent's built-in terminal host: the herdr-free way
// to run claude, codex, opencode and agy.
//
// A Host runs each workspace's shell on a pseudo-terminal of its own, keeps
// the screen in a terminal emulator (internal/vt), and serves the part of
// herdr's unix-socket protocol that Delta Agent uses (see docs/notes/herdr.md):
// workspaces with one pane each, agent.start typed at the shell prompt,
// screen reads in herdr's text and ansi formats, key presses, prompts with
// a server-side wait, and pane.agent_status_changed events. Delta Agent's
// herdr client therefore drives it unchanged.
//
// Agent status comes from the screen, as with herdr: per-agent rules read a
// busy spinner or an interrupt hint as working, a dialog footer as blocked
// and the agent's input box as idle. An agent counts as running while its
// job owns the terminal; when the shell gets the terminal back, the agent
// has exited and is no longer listed.
//
// pane.attach, which herdr does not have, keeps a connection open for an
// interactive terminal (`delta-agent attach`): the host sends the part of the
// screen that fits it whenever it changes, rendered from its own emulator,
// and writes what the terminal sends to the pane. Attach (attachclient.go)
// is the client side.
//
// `delta-agent host` runs one Host as its own detached process, so agents
// outlive restarts of the Delta Agent server exactly as they do under herdr.
// Stopping the host hangs up every pane.
package termhost
