package herdr

import "encoding/json"

// wireRequest is one newline-delimited request frame.
type wireRequest struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// wireFrame is a response or notification frame. Responses carry ID; the
// notification form carries Event and Data and no ID.
type wireFrame struct {
	ID     string           `json:"id"`
	Result json.RawMessage  `json:"result"`
	Error  *apiErrorPayload `json:"error"`
	Event  string           `json:"event"`
	Data   json.RawMessage  `json:"data"`
}

type apiErrorPayload struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type pongResult struct {
	Type         string         `json:"type"`
	Version      string         `json:"version"`
	Protocol     int            `json:"protocol"`
	Capabilities map[string]any `json:"capabilities"`
}

type snapshotResult struct {
	Type     string   `json:"type"`
	Snapshot Snapshot `json:"snapshot"`
}

type workspaceCreatedResult struct {
	Type      string    `json:"type"`
	Workspace Workspace `json:"workspace"`
	Tab       Tab       `json:"tab"`
	RootPane  Pane      `json:"root_pane"`
}

type workspaceListResult struct {
	Type       string      `json:"type"`
	Workspaces []Workspace `json:"workspaces"`
}

type workspaceInfoResult struct {
	Type      string    `json:"type"`
	Workspace Workspace `json:"workspace"`
}

type agentStartedResult struct {
	Type  string   `json:"type"`
	Agent Agent    `json:"agent"`
	Argv  []string `json:"argv"`
}

type agentListResult struct {
	Type   string  `json:"type"`
	Agents []Agent `json:"agents"`
}

type agentInfoResult struct {
	Type  string `json:"type"`
	Agent Agent  `json:"agent"`
}

type paneReadResult struct {
	Type string     `json:"type"`
	Read ReadResult `json:"read"`
}

type waitMatchedResult struct {
	Type  string `json:"type"`
	Event Event  `json:"event"`
}

type subscriptionAck struct {
	Type string `json:"type"`
}

type subscribeParams struct {
	Subscriptions []Subscription `json:"subscriptions"`
}
