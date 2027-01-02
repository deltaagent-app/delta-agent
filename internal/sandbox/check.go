package sandbox

import (
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/model"
)

// CheckPolicy is Policy for the gateway of a check of the run: the hosts the
// run had, with those a person opened while it ran. Nobody is asked about
// another one; it is refused at once.
func CheckPolicy(r *model.SandboxRecipe, opened []egress.Opened) (*egress.Policy, error) {
	p, err := Policy(r)
	if err != nil || p == nil {
		return nil, err
	}
	if r.Hosts.Other.Now == model.SandboxAsk {
		for _, h := range opened {
			p.Open(h.Host, h.Port, h.Private)
		}
	}
	p.Refusal = "this check's sandbox does not allow this host. A check reaches the hosts its task's run could, and nobody is asked"
	if r.Mode == model.PermissionReadOnly {
		p.Refusal += "; in Read only those are its model's alone"
	}
	return p, nil
}
