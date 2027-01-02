package orchestrator

import "context"

// opencodeHome names a home OpenCode runs in: the machine, and the folder
// there ("" for the container home).
type opencodeHome struct{ runner, home string }

// takeOpenCodeHome waits until no other OpenCode command of this server runs
// in the home h uses, and holds that home until release is called.
//
// Tasks of a sandboxed project can share one home (sandbox-homes/opencode),
// and each command there starts a server of its own, in a container or box of
// its own. Two at once replace each other's service record, and in a new home
// both create the database: one of them then ends with "Background service
// failed to start", and its task with it (docs/notes/sandbox-clis.md).
func (o *Orchestrator) takeOpenCodeHome(ctx context.Context, h *host) (release func(), err error) {
	key := opencodeHome{home: h.home}
	if h.rc != nil {
		key.runner = h.rc.id
	}
	v, _ := o.opencodeHomes.LoadOrStore(key, make(chan struct{}, 1))
	held := v.(chan struct{})
	select {
	case held <- struct{}{}:
		return func() { <-held }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
