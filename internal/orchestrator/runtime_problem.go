package orchestrator

import (
	"errors"
	"io/fs"
	"os/exec"
	"strconv"
	"syscall"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runtimebackend"
)

// Why herdr cannot be used, in words that say what to do. {host} says whether
// the built-in terminal host runs on this system.
var (
	msgHerdrProblemMissing = i18n.Define("server.runtime.herdrMissing",
		"Delta Agent is set to run agents in herdr, a separate program, but finds no {binary} on the server's PATH. "+
			"{host, select, yes {Switch to the built-in terminal host, which needs nothing installed, or install} other {Install}} "+
			"herdr {min} or later.",
		"The dashboard and Settings › Runtime: herdr is the runtime but is not there. herdr is a program: keep its name. {binary} is the program looked for; PATH is the search path: keep it. {min} is a version.")
	msgHerdrProblemProtocol = i18n.Define("server.runtime.herdrOld",
		"herdr {version} speaks protocol {have}; Delta Agent needs herdr {min} or later (protocol {want}). "+
			"Update herdr and restart its server, which ends the agents in it"+
			"{host, select, yes {, or switch to the built-in terminal host} other {}}.",
		"The dashboard and Settings › Runtime: the herdr that answers is too old. herdr is a program: keep its name. {version} and {min} are versions; {have} and {want} are protocol numbers.")
)

// herdrProblem names what keeps herdr from being used and how to get agents
// running again, given the error its ping failed with. It leaves h as it is
// when the runtime is not herdr or the reason is another one: herdr is there
// and simply does not answer.
func herdrProblem(cfg config.Config, err error, h *model.HerdrHealth) {
	if cfg.Runtime.Direct() || err == nil {
		return
	}
	host := runtimebackend.HostSupported()
	args := i18n.Args{"min": herdr.MinVersion, "host": "no"}
	if host {
		args["host"] = "yes"
	}
	if p, ok := herdr.AsProtocolError(err); ok {
		h.Problem = model.RuntimeProtocol
		h.Version, h.Protocol = p.Version, p.Protocol
		args["version"], args["have"], args["want"] = p.Version, strconv.Itoa(p.Protocol), strconv.Itoa(p.Want)
		h.Hint, h.HintMsg = msgHerdrProblemProtocol.Say(args)
	} else if (isBinaryMissing(err) || nobodyListens(err)) && HerdrMissing(cfg) {
		h.Problem = model.RuntimeMissing
		args["binary"] = cfg.Herdr.Binary
		h.Hint, h.HintMsg = msgHerdrProblemMissing.Say(args)
	} else {
		return
	}
	h.InstallURL = herdr.InstallURL
	if host {
		h.SwitchTo = config.BackendDirect
	}
}

// HerdrMissing reports that agents run in herdr and its program is not on
// this machine's PATH. A herdr that runs already is usable without it, so ask
// only once it does not answer.
func HerdrMissing(cfg config.Config) bool {
	if cfg.Runtime.Direct() {
		return false
	}
	_, err := exec.LookPath(cfg.Herdr.Binary)
	return err != nil
}

// herdrUnusable is why the runtime's last connection attempt failed, when
// that is a herdr that is not installed or speaks another protocol; nil for
// any other trouble.
func (o *Orchestrator) herdrUnusable() error {
	h := o.local()
	if h == nil || o.conf().Runtime.Direct() {
		return nil
	}
	err := h.Err()
	if _, old := herdr.AsProtocolError(err); old || isBinaryMissing(err) {
		return err
	}
	return nil
}

func isBinaryMissing(err error) bool {
	var b *herdr.BinaryError
	return errors.As(err, &b)
}

// nobodyListens reports an error of a socket that is not there, or that a
// stopped server left behind, as opposed to a server that is slow.
func nobodyListens(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}
