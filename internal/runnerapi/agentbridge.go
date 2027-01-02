package runnerapi

import "net/url"

// A run over structured messages has its bridge (internal/agentbridge)
// in its pane on the runner, with its files in the runner's data directory.
// The server reaches the bridge's socket through a stream of the tunnel. It
// writes and removes the files with the machine operations (sys.go).

// FeatureCodexBridge is announced by a runner that serves PathCodexBridge,
// whose binary runs the bridge, and which prepares a container without a
// terminal (ContainerPrepareRequest.StdinOnly). The bridge comes from the
// runner's build, so a new agentbridge.Version needs a new feature name.
const FeatureCodexBridge = "codex-bridge-1"

// FeatureClaudeBridge is announced by a runner whose bridge speaks with Claude
// Code too. It uses the same path and files.
const FeatureClaudeBridge = "claude-bridge-1"

// FeatureACPBridge is announced by a runner whose bridge also speaks the Agent
// Client Protocol, and which reads the log it keeps (RunRef.ACPLogDir).
const FeatureACPBridge = "acp-bridge-1"

// PathCodexBridge streams the socket of one run's bridge, as PathHerdr does
// the terminal host's. The server names the run, never a path. A run without
// a live bridge is answered with 410 Gone, which no older runner and no
// broken connection looks like.
const PathCodexBridge = "/v1/codex/bridge"

// CodexBridgePath is PathCodexBridge for the run key.
func CodexBridgePath(key string) string {
	return PathCodexBridge + "?" + url.Values{"run": {key}}.Encode()
}
