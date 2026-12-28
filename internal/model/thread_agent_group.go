package model

import "time"

// ThreadAgentGroup is a named group a person made for their own agents in
// Agent mode, private like them. The groups per Work project are not among
// these: the list derives them from each agent's links.
type ThreadAgentGroup struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// AgentIDs are its agents, oldest agent first; an agent may be in
	// several groups.
	AgentIDs  []string  `json:"agent_ids"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
