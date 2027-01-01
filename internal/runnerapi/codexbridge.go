package runnerapi

import "net/url"

// A Codex run over structured messages has its bridge (internal/codexbridge)
// in its pane on the runner, with its files in the runner's data directory.
// The server reaches the bridge's socket through a stream of the tunnel. It
// writes and removes the files with the machine operations (sys.go).

// FeatureCodexBridge is announced by a runner that serves PathCodexBridge,
// whose binary runs the bridge, and which prepares a container without a
// terminal (ContainerPrepareRequest.StdinOnly). The bridge comes from the
// runner's build, so a new codexbridge.Version needs a new feature name.
const FeatureCodexBridge = "codex-bridge-1"

// PathCodexBridge streams the socket of one run's bridge, as PathHerdr does
// the terminal host's. The server names the run, never a path. A run without
// a live bridge is answered with 410 Gone, which no older runner and no
// broken connection looks like.
const PathCodexBridge = "/v1/codex/bridge"

// CodexBridgePath is PathCodexBridge for the run key.
func CodexBridgePath(key string) string {
	return PathCodexBridge + "?" + url.Values{"run": {key}}.Encode()
}
