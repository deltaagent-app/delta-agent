package issuetracker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// linearClient speaks Linear's GraphQL API for one team. It loads the team's
// workflow states once and maps Delta Agent statuses onto them by state type.
type linearClient struct {
	h        httpDoer
	endpoint string
	teamKey  string

	mu     sync.Mutex
	team   *linearTeam
	labels map[string]string // lower-case name -> id, filled on demand
}

type linearTeam struct {
	ID     string
	States []linearState
}

type linearState struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Position float64 `json:"position"`
}

type linearIssue struct {
	ID          string      `json:"id"`
	Identifier  string      `json:"identifier"`
	URL         string      `json:"url"`
	Title       string      `json:"title"`
	Description *string     `json:"description"`
	Priority    float64     `json:"priority"`
	UpdatedAt   string      `json:"updatedAt"`
	State       linearState `json:"state"`
	Labels      struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
}

const linearIssueFields = `id identifier url title description priority updatedAt
	state { id name type position } labels { nodes { name } }`

func (c *linearClient) Provider() string  { return Linear }
func (c *linearClient) HasPriority() bool { return true }

// auth sends a personal API key as is and an OAuth token as a bearer.
func (c *linearClient) auth(r *http.Request) {
	if strings.HasPrefix(c.h.token, "lin_oauth_") {
		r.Header.Set("Authorization", "Bearer "+c.h.token)
		return
	}
	r.Header.Set("Authorization", c.h.token)
}

type gqlError struct {
	Message    string `json:"message"`
	Extensions struct {
		Code string `json:"code"`
		Type string `json:"type"`
	} `json:"extensions"`
}

func (c *linearClient) query(ctx context.Context, q string, vars map[string]any, out any) error {
	var resp struct {
		Data   json.RawMessage `json:"data"`
		Errors []gqlError      `json:"errors"`
	}
	// Linear answers a GraphQL error with an HTTP error status (400 for a
	// rejected query or input, 401 for a refused key) and the reason in the
	// body's errors, so read the body before the status.
	status, _, body, err := c.h.send(ctx, http.MethodPost, c.endpoint, c.auth, map[string]any{"query": q, "variables": vars})
	if err != nil {
		return err
	}
	if jerr := json.Unmarshal(body, &resp); jerr != nil || (len(resp.Errors) == 0 && status >= 300) {
		if serr := statusErr(http.MethodPost, c.endpoint, status, body); serr != nil {
			return serr
		}
		return fmt.Errorf("issuetracker: linear: decode response: %w", jerr)
	}
	if len(resp.Errors) > 0 {
		e := resp.Errors[0]
		msg := strings.ToLower(e.Message + " " + e.Extensions.Code + " " + e.Extensions.Type)
		switch {
		case strings.Contains(msg, "authentication") || strings.Contains(msg, "unauthenticated"):
			return ErrUnauthorized
		case strings.Contains(msg, "not found") || strings.Contains(msg, "entity not found"):
			return ErrNotFound
		}
		return fmt.Errorf("issuetracker: linear: %s", clip(e.Message, 300))
	}
	if out == nil {
		return nil
	}
	if len(resp.Data) == 0 {
		return errors.New("issuetracker: linear returned no data")
	}
	return json.Unmarshal(resp.Data, out)
}

// loadTeam reads the team and its workflow states once per client.
func (c *linearClient) loadTeam(ctx context.Context) (*linearTeam, error) {
	c.mu.Lock()
	if c.team != nil {
		t := c.team
		c.mu.Unlock()
		return t, nil
	}
	c.mu.Unlock()
	var data struct {
		Teams struct {
			Nodes []struct {
				ID     string `json:"id"`
				States struct {
					Nodes []linearState `json:"nodes"`
				} `json:"states"`
			} `json:"nodes"`
		} `json:"teams"`
	}
	err := c.query(ctx, `query Team($key: String!) {
		teams(filter: { key: { eq: $key } }) { nodes { id states { nodes { id name type position } } } }
	}`, map[string]any{"key": c.teamKey}, &data)
	if err != nil {
		return nil, err
	}
	if len(data.Teams.Nodes) == 0 {
		return nil, fmt.Errorf("%w: no Linear team with key %s", ErrNotFound, c.teamKey)
	}
	n := data.Teams.Nodes[0]
	states := append([]linearState{}, n.States.Nodes...)
	sort.SliceStable(states, func(i, j int) bool { return states[i].Position < states[j].Position })
	t := &linearTeam{ID: n.ID, States: states}
	c.mu.Lock()
	c.team = t
	c.mu.Unlock()
	return t, nil
}

func isReviewState(s linearState) bool {
	return s.Type == "started" && strings.Contains(strings.ToLower(s.Name), "review")
}

// linearKind is a state's coarse key: its type, with a started state named
// for review apart.
func linearKind(s linearState) string {
	if isReviewState(s) {
		return "review"
	}
	return s.Type
}

// stateFor picks the workflow state a Delta Agent status moves an issue to: the
// first state of the matching type, preferring a review state for in_review
// and avoiding one for in_progress.
func (t *linearTeam) stateFor(s model.IssueStatus) (linearState, bool) {
	pick := func(match func(linearState) bool) (linearState, bool) {
		for _, st := range t.States {
			if match(st) {
				return st, true
			}
		}
		return linearState{}, false
	}
	ofType := func(typ string) func(linearState) bool {
		return func(st linearState) bool { return st.Type == typ }
	}
	switch s {
	case model.IssueTriage:
		if st, ok := pick(ofType("triage")); ok {
			return st, true
		}
		return pick(ofType("backlog"))
	case model.IssueBacklog, model.IssueDeferred:
		if st, ok := pick(ofType("backlog")); ok {
			return st, true
		}
		return pick(ofType("unstarted"))
	case model.IssueTodo:
		return pick(ofType("unstarted"))
	case model.IssueInProgress:
		if st, ok := pick(func(st linearState) bool { return st.Type == "started" && !isReviewState(st) }); ok {
			return st, true
		}
		return pick(ofType("started"))
	case model.IssueInReview:
		if st, ok := pick(isReviewState); ok {
			return st, true
		}
		return pick(ofType("started"))
	case model.IssueDone:
		return pick(ofType("completed"))
	case model.IssueCancelled:
		return pick(ofType("canceled"))
	}
	return linearState{}, false
}

// platformStatus is the Delta Agent status a Linear state stands for.
func platformStatus(s linearState) model.IssueStatus {
	switch s.Type {
	case "triage":
		return model.IssueTriage
	case "backlog":
		return model.IssueBacklog
	case "unstarted":
		return model.IssueTodo
	case "started":
		if isReviewState(s) {
			return model.IssueInReview
		}
		return model.IssueInProgress
	case "completed":
		return model.IssueDone
	case "canceled":
		return model.IssueCancelled
	}
	return model.IssueBacklog
}

func (c *linearClient) StatusKey(ctx context.Context, s model.IssueStatus) (string, error) {
	t, err := c.loadTeam(ctx)
	if err != nil {
		return "", err
	}
	st, ok := t.stateFor(s)
	if !ok {
		return "", nil
	}
	return linearKind(st), nil
}

func (c *linearClient) Check(ctx context.Context) error {
	_, err := c.loadTeam(ctx)
	return err
}

func (c *linearClient) List(ctx context.Context, since time.Time) ([]RemoteIssue, error) {
	t, err := c.loadTeam(ctx)
	if err != nil {
		return nil, err
	}
	filter := map[string]any{"team": map[string]any{"id": map[string]any{"eq": t.ID}}}
	if since.IsZero() {
		filter["state"] = map[string]any{"type": map[string]any{"nin": []string{"completed", "canceled"}}}
	} else {
		filter["updatedAt"] = map[string]any{"gte": since.UTC().Format(time.RFC3339)}
	}
	var out []RemoteIssue
	var after any
	for page := 0; page < maxPages; page++ {
		var data struct {
			Issues struct {
				Nodes    []linearIssue `json:"nodes"`
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
			} `json:"issues"`
		}
		err := c.query(ctx, `query Issues($filter: IssueFilter, $after: String) {
			issues(filter: $filter, first: 100, after: $after, orderBy: updatedAt) {
				nodes { `+linearIssueFields+` } pageInfo { hasNextPage endCursor } }
		}`, map[string]any{"filter": filter, "after": after}, &data)
		if err != nil {
			return nil, err
		}
		for _, li := range data.Issues.Nodes {
			out = append(out, li.remote())
		}
		if !data.Issues.PageInfo.HasNextPage {
			break
		}
		after = data.Issues.PageInfo.EndCursor
	}
	return out, nil
}

func (c *linearClient) Get(ctx context.Context, ref string) (*RemoteIssue, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, fmt.Errorf("%w: a Linear issue is its identifier, such as ENG-42", ErrInvalid)
	}
	var data struct {
		Issue *linearIssue `json:"issue"`
	}
	if err := c.query(ctx, `query Issue($id: String!) { issue(id: $id) { `+linearIssueFields+` } }`,
		map[string]any{"id": ref}, &data); err != nil {
		return nil, err
	}
	if data.Issue == nil {
		return nil, ErrNotFound
	}
	r := data.Issue.remote()
	return &r, nil
}

func (c *linearClient) Create(ctx context.Context, f Fields) (*RemoteIssue, error) {
	t, err := c.loadTeam(ctx)
	if err != nil {
		return nil, err
	}
	input, err := c.input(ctx, t, f)
	if err != nil {
		return nil, err
	}
	input["teamId"] = t.ID
	var data struct {
		IssueCreate struct {
			Success bool         `json:"success"`
			Issue   *linearIssue `json:"issue"`
		} `json:"issueCreate"`
	}
	if err := c.query(ctx, `mutation Create($input: IssueCreateInput!) {
		issueCreate(input: $input) { success issue { `+linearIssueFields+` } }
	}`, map[string]any{"input": input}, &data); err != nil {
		return nil, err
	}
	if !data.IssueCreate.Success || data.IssueCreate.Issue == nil {
		return nil, errors.New("issuetracker: linear did not create the issue")
	}
	r := data.IssueCreate.Issue.remote()
	return &r, nil
}

func (c *linearClient) Update(ctx context.Context, id string, f Fields) (*RemoteIssue, error) {
	t, err := c.loadTeam(ctx)
	if err != nil {
		return nil, err
	}
	input, err := c.input(ctx, t, f)
	if err != nil {
		return nil, err
	}
	var data struct {
		IssueUpdate struct {
			Success bool         `json:"success"`
			Issue   *linearIssue `json:"issue"`
		} `json:"issueUpdate"`
	}
	if err := c.query(ctx, `mutation Update($id: String!, $input: IssueUpdateInput!) {
		issueUpdate(id: $id, input: $input) { success issue { `+linearIssueFields+` } }
	}`, map[string]any{"id": id, "input": input}, &data); err != nil {
		return nil, err
	}
	if !data.IssueUpdate.Success || data.IssueUpdate.Issue == nil {
		return nil, errors.New("issuetracker: linear did not update the issue")
	}
	r := data.IssueUpdate.Issue.remote()
	return &r, nil
}

func (c *linearClient) input(ctx context.Context, t *linearTeam, f Fields) (map[string]any, error) {
	in := map[string]any{}
	if f.Title != nil {
		in["title"] = *f.Title
	}
	if f.Body != nil {
		in["description"] = *f.Body
	}
	if f.Priority != nil {
		in["priority"] = *f.Priority
	}
	if f.Status != nil {
		if st, ok := t.stateFor(*f.Status); ok {
			in["stateId"] = st.ID
		}
	}
	if f.Labels != nil {
		ids, err := c.labelIDs(ctx, t, *f.Labels)
		if err != nil {
			return nil, err
		}
		in["labelIds"] = ids
	}
	return in, nil
}

// labelIDs resolves label names to the team's or the workspace's labels,
// creating a team label for a name Linear does not know, as GitHub and
// GitLab do on their own.
func (c *linearClient) labelIDs(ctx context.Context, t *linearTeam, names []string) ([]string, error) {
	ids := []string{}
	if len(names) == 0 {
		return ids, nil
	}
	c.mu.Lock()
	known := map[string]string{}
	for k, v := range c.labels {
		known[k] = v
	}
	c.mu.Unlock()
	// Look up every name this client has not resolved yet, ignoring case as
	// Linear does when it refuses a duplicate label name.
	var or []map[string]any
	asked := map[string]bool{}
	for _, name := range names {
		key := strings.ToLower(name)
		if _, ok := known[key]; ok || asked[key] {
			continue
		}
		asked[key] = true
		or = append(or, map[string]any{"name": map[string]any{"eqIgnoreCase": name}})
	}
	if len(or) > 0 {
		var data struct {
			IssueLabels struct {
				Nodes []struct {
					ID   string `json:"id"`
					Name string `json:"name"`
					Team *struct {
						ID string `json:"id"`
					} `json:"team"`
				} `json:"nodes"`
			} `json:"issueLabels"`
		}
		if err := c.query(ctx, `query Labels($filter: IssueLabelFilter) {
			issueLabels(first: 250, filter: $filter) { nodes { id name team { id } } }
		}`, map[string]any{"filter": map[string]any{"or": or}}, &data); err != nil {
			return nil, err
		}
		teamOwned := map[string]bool{}
		for _, l := range data.IssueLabels.Nodes {
			if l.Team != nil && l.Team.ID != t.ID {
				continue
			}
			key := strings.ToLower(l.Name)
			// A team label wins over a workspace label of the same name.
			if _, seen := known[key]; !seen || (l.Team != nil && !teamOwned[key]) {
				known[key] = l.ID
				teamOwned[key] = l.Team != nil
			}
		}
	}
	for _, name := range names {
		key := strings.ToLower(name)
		id, ok := known[key]
		if !ok {
			var data struct {
				IssueLabelCreate struct {
					IssueLabel struct {
						ID string `json:"id"`
					} `json:"issueLabel"`
				} `json:"issueLabelCreate"`
			}
			if err := c.query(ctx, `mutation Label($input: IssueLabelCreateInput!) {
				issueLabelCreate(input: $input) { issueLabel { id } }
			}`, map[string]any{"input": map[string]any{"name": name, "teamId": t.ID}}, &data); err != nil {
				return nil, err
			}
			id = data.IssueLabelCreate.IssueLabel.ID
			known[key] = id
		}
		ids = append(ids, id)
	}
	c.mu.Lock()
	c.labels = known
	c.mu.Unlock()
	return ids, nil
}

func (li linearIssue) remote() RemoteIssue {
	r := RemoteIssue{
		ID:        li.ID,
		Key:       li.Identifier,
		URL:       li.URL,
		Title:     li.Title,
		Labels:    []string{},
		Status:    platformStatus(li.State),
		StatusKey: linearKind(li.State),
		Priority:  int(li.Priority),
		UpdatedAt: parseTime(li.UpdatedAt),
	}
	if li.Description != nil {
		r.Body = *li.Description
	}
	r.Open = !r.Status.Closed()
	for _, l := range li.Labels.Nodes {
		r.Labels = append(r.Labels, l.Name)
	}
	return r
}
