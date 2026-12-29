package deltaagent

import _ "embed"

// AgentUserScript is the root script behind `delta-agent agent-user`. It ships
// in the binary because a release holds no scripts folder.
//
//go:embed scripts/agent-user-setup.sh
var AgentUserScript string
