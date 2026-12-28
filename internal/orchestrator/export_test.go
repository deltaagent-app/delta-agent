package orchestrator

import (
	"context"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/webread"
)

// What the tests in package orchestrator_test, which put the API in front,
// need of the inside.

// ReplaceTurnModel makes run stand in for Claude Code in every turn; tools is
// the MCP configuration a turn's jail gets, nil for a turn without tools.
func (o *Orchestrator) ReplaceTurnModel(run func(ctx context.Context, tools []byte) (string, error)) {
	o.turns.run = func(ctx context.Context, _ []turnText, _ func(string)) (string, *model.Usage, error) {
		var config []byte
		if t := turnToolsFrom(ctx); t != nil {
			var err error
			if config, err = t.mcpConfig(); err != nil {
				return "", nil, err
			}
		}
		reply, err := run(ctx, config)
		return reply, nil, err
	}
}

// ReplacePage serves one address of web research from the test.
func (o *Orchestrator) ReplacePage(address string, page webread.Page) {
	read := o.turns.page
	o.turns.page = func(ctx context.Context, url string, maxText int) (webread.Page, error) {
		if url == address {
			return page, nil
		}
		return read(ctx, url, maxText)
	}
}
