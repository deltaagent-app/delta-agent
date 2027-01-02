// Package orchestrator owns task lifecycle, herdr interaction, transcript
// tailing and the state that the API exposes.
package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/instancelock"
	"deltaagent.app/delta-agent/internal/issuetracker"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/pack"
	"deltaagent.app/delta-agent/internal/pricing"
	"deltaagent.app/delta-agent/internal/runtimebackend"
	"deltaagent.app/delta-agent/internal/scratchpad"
	"deltaagent.app/delta-agent/internal/skillrepo"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/taskhome"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Sentinel errors mapped to HTTP status codes by the API layer.
var (
	ErrNotFound    = errors.New("not found")
	ErrConflict    = errors.New("conflict")
	ErrUnavailable = errors.New("herdr unavailable")
	ErrInvalid     = errors.New("invalid input")
	// ErrUpdatesUnavailable is returned when this build has no release
	// manifest URL to check (a development or source build without
	// [updates] url).
	ErrUpdatesUnavailable = errors.New("this build has no release manifest URL; set [updates] url in config.toml")
)

// ConflictError explains an illegal lifecycle transition.
type ConflictError struct{ Message string }

func (e *ConflictError) Error() string { return e.Message }
func (e *ConflictError) Unwrap() error { return ErrConflict }

func conflict(format string, args ...any) error {
	return &ConflictError{Message: fmt.Sprintf(format, args...)}
}

const (
	// paneStatusEvent is the only herdr event the orchestrator needs: per-pane
	// agent lifecycle changes. Herdr has no global agent-status stream.
	paneStatusEvent = "pane.agent_status_changed"

	// unsubscribeTimeout bounds the subscription refresh performed after a run
	// ends. It is deliberately short: the run is already terminal and an
	// undelivered unsubscribe is dropped with the shared connection on Close.
	unsubscribeTimeout = 3 * time.Second

	// paneSubscribeTimeout bounds the idempotent re-subscribe sweep performs so
	// a herdr outage cannot stall drift correction for every other run.
	paneSubscribeTimeout = 3 * time.Second

	// workspaceCloseTimeout bounds per-run workspace cleanup in reconcile and
	// sweep so one wedged herdr call cannot block the rest of the pass.
	workspaceCloseTimeout = 5 * time.Second

	// reconcileSnapshotTimeout bounds one boot snapshot attempt; the retry
	// loop below keeps trying until it succeeds or the process stops.
	reconcileSnapshotTimeout = 30 * time.Second
	reconcileRetryInitial    = time.Second
	reconcileRetryMax        = 30 * time.Second
)

// paneStatusSub is the herdr subscription that keeps a live run attached to
// its pane's status changes.
func paneStatusSub(paneID string) herdr.Subscription {
	return herdr.Subscription{Type: paneStatusEvent, PaneID: paneID}
}

// Deps are the collaborators the orchestrator needs.
type Deps struct {
	Config config.Config
	// Settings contains the overrides already read by serve, if any.
	Settings   []model.SettingOverride
	Store      *store.Store
	Herdr      *herdr.Client
	Locks      *instancelock.Locks
	Bus        *events.Bus
	Transcript *transcript.Registry
	// Prices prices an Agent reply that was cut short before it reported its
	// cost. Nil uses the list prices built into the binary.
	Prices *pricing.Catalog
	Logger *slog.Logger
	// RuntimeClient builds the client for a backend selected in Settings.
	// Nil builds the configured backend's client from config.
	RuntimeClient func(config.Config) (*herdr.Client, error)
	// Usage reads plan usage so the queue can hold tasks whose account is
	// exhausted. Nil fails open: nothing is held. SetUsageSource sets it
	// later when the reader needs the orchestrator itself.
	Usage UsageSource
	// Build identifies the server's own binary, which the built-in terminal
	// host's build is compared with (host_build.go). Zero skips the check.
	Build buildid.Info
	// ConfigPath is the config.toml the server was started with, which
	// RotateOperatorToken writes. Empty refuses that.
	ConfigPath string
	// InvokedBy is the task whose agent started this server; zero when a
	// person or the service manager did. A server another Delta Agent's task
	// started keeps quiet on the desktop (desktop_owner.go).
	InvokedBy InvokingTask
}

// Orchestrator is the single writer of task and run state.
type Orchestrator struct {
	// desktopMuted is set once in New: another Delta Agent's task started
	// this server, so it raises no popup (desktop_owner.go).
	desktopMuted bool
	turns        threadTurns
	voice        voiceState
	turnSlots    int // under mu, shared with the local queue
	// personTurns counts the turns in the places kept for messages people send
	// (maxPersonTurns). Under mu; the queue does not count them.
	personTurns int
	prices      *pricing.Catalog
	// timing holds the prompt-recovery and tailer waits (see timings).
	timing timings
	// cfg is the effective configuration: config.toml with the runtime
	// overrides layered on top. It is swapped whole when a setting changes, so
	// read it through conf() and never modify the snapshot it returns.
	cfg atomic.Pointer[config.Config]
	// live is the settings layer behind cfg (see settings.go).
	live liveSettings
	// configPath is config.toml, for a new operator token; operators holds
	// the operator token's sign-ins (operator_token.go).
	configPath string
	operators  operatorSessions
	st         *store.Store
	h          atomic.Pointer[herdr.Client]
	// guard records the repositories tasks started with (gitguard.go).
	guard *gitguard.Store
	// taskGits are the tasks' own Git folders (task_commits.go).
	taskGits taskGits
	// router routes terminal calls to this machine's runtime or a remote
	// runner's by the id they name (runtime_router.go); client() returns it.
	router runtimeRouter
	// runnerConns are the connected remote runners by id (runner_conn.go).
	// runnersMu guards them and runnersClosed, and is a leaf lock.
	runnersMu     sync.RWMutex
	runnerConns   map[string]*runnerConn
	runnersClosed bool
	// runnersRecovered are the runners whose ended runs' logs were
	// recovered since this process started (runner_recover.go); guarded
	// by runnersMu.
	runnersRecovered map[string]bool
	// pools caches what placing a pooled task asks each runner: its plan
	// usage and whether a folder is there (runner_pool.go).
	pools poolState
	locks *instancelock.Locks
	// newRuntimeClient builds the client for a backend change. Set from Deps.
	newRuntimeClient func(config.Config) (*herdr.Client, error)
	// customCatalog holds templates loaded from [connections] catalog_file
	// (connection_catalog.go); immutable after New.
	customCatalog customCatalog
	catalogErr    error
	bus           *events.Bus
	log           *slog.Logger
	tr            *transcript.Registry
	wt            *worktree.Manager
	start         time.Time
	// build is the server's own build (Deps.Build).
	build buildid.Info
	// ensureHost starts the terminal host after a stale one retired
	// (host_build.go); tests stand in for it.
	ensureHost func(context.Context, config.Config) error
	// setup caches what first-run setup learned by running the agent CLIs
	// (setup.go); setupRunner runs them, nil meaning on this machine.
	setup       setupCache
	setupRunner agentcheck.Runner
	// samplesMu serialises writing and deleting sample projects
	// (sample_project.go), so a delete never takes the samples folder away
	// under a sample being written, and two deletes of one sample never
	// race. It is held across git calls; mu may be taken under it, never
	// the other way round.
	samplesMu sync.Mutex
	// runtimeKick wakes the event loop after o.h changed.
	runtimeKick chan struct{}
	// runtimeGen changes with o.h, so a reconcile started for the previous
	// client cannot attach a run to the new one. Guarded by mu.
	runtimeGen uint64
	// runtimeSwitching blocks starts while the new client and configuration
	// are being prepared. Guarded by mu.
	runtimeSwitching bool

	mu        sync.Mutex
	loopsOnce sync.Once
	active    map[string]*activeRun    // taskID -> live run
	starting  map[string]*startAttempt // taskID -> start in flight
	// startingWG lets Close drain cancellation-independent worktree creation
	// before the process closes SQLite or exits. Add is serialized with the
	// closed check under mu; Wait happens only after closed is set.
	startingWG sync.WaitGroup
	// agentStarts makes counting an agent's open tasks and storing its next
	// start one step (thread_task_actions.go). It is held over store calls
	// only, before o.mu and never under it.
	agentStarts sync.Mutex
	// definitions makes checking a change of a project's checks or rubrics and
	// writing it one step. It is held over store calls only.
	definitions sync.Mutex
	// agentSettings makes comparing and writing the settings of an accepted
	// card one step (thread_settings_actions.go).
	agentSettings sync.Mutex
	// protectedBranches keeps an edit of a project, which writes its whole row,
	// from putting back a list that changed after it read the row. It is held
	// over store calls only.
	protectedBranches sync.Mutex
	// branchRefreshWG tracks the settle-time checkout branch reads, so Close
	// can wait for them, and a test before it changes the checkout.
	branchRefreshWG sync.WaitGroup
	byPane          map[string]string // paneID -> taskID
	// toolHomes are the homes of their own, by task, that the last sweep of
	// record folders read on each machine (claude_tool_hook.go).
	toolHomes map[string]map[string]string
	// serverWatches is the sweep's view of each live run's agent server
	// (taskID -> watch), touched only by a sweep pass. serverProbe
	// replaces herdr in a test; its zero value asks herdr.
	serverWatches map[string]*serverWatch
	serverProbe   serverProbe
	// agentProcs is the sweep's record of each live local run's agent pid
	// (taskID -> record), touched only by a sweep pass. kernelLog
	// replaces journalctl in a test; nil reads the journal (agent_oom.go).
	agentProcs map[string]*agentProc
	kernelLog  func(ctx context.Context, since time.Time) ([]byte, error)
	// memoryWatches is the sweep's view of each live run's memory cgroup
	// (taskID -> watch, memory_held.go), touched only by a
	// sweep pass.
	memoryWatches map[string]*memoryWatch
	// gitWatches is the sweep's view of the repository of each isolated run
	// (taskID -> watch, git_look.go), touched only by a sweep pass.
	// gitLooks is what it last found, for the task's warnings; guarded by mu.
	gitWatches map[string]*gitWatch
	gitLooks   map[string]gitguard.Look
	// sweepMu is held for a whole sweep pass.
	sweepMu sync.Mutex
	// sliceWatches is the sweep's view of the task slice on each machine
	// with live runs (runner id, "" for this one; taskslice.go), touched
	// only by a sweep pass.
	sliceWatches map[string]*sliceWatch
	// pressureFile replaces memoryPressurePath in a test (queue_memory.go).
	pressureFile atomic.Pointer[string]
	closed       bool
	// startsStopped is set by BeginShutdown: no start is admitted any more
	// and the attempts in flight were cancelled. Unlike closed it leaves live
	// runs alone, so their transitions still land until Close.
	startsStopped bool
	// shutdownBegan is when BeginShutdown ran. Close drains start attempts
	// against the ShutdownGrace deadline counted from here.
	shutdownBegan time.Time

	// admitted reserves queue slots for scheduler-owned starts until the start
	// call returns (taskID -> repo path). The reservation closes the window
	// between admission and the run row existing, during which two scheduler
	// ticks could otherwise both see a free slot. Manual starts are counted
	// through o.starting; entries present in both are counted once, and not
	// at all once the attempt's run row exists (startAttempt.counted), since
	// the store counts the slot from then on.
	admitted map[string]string

	// queueEpoch counts edits, deletes and reorders of queued tasks. A
	// scheduler pass reads the queue before it admits under o.mu; when the
	// epoch moved in between, its copy is stale (an old brief, autostart flag,
	// dependency or order) and the pass admits nothing and runs again.
	queueEpoch uint64

	// bakeOffDecisions marks bake-offs whose keep or close is in progress, so
	// two decisions of one bake-off never interleave. Guarded by mu; created lazily.
	bakeOffDecisions map[string]bool

	// usage caches plan-usage snapshots for queue admission (see usage.go).
	// Its lock is a leaf and is never held while reading the source.
	usage usageGate

	// tools are the calls of sandboxed runs to MCP servers (tool_gateway.go).
	// toolTransport replaces the network to those servers in a test.
	tools         toolGateways
	toolTransport http.RoundTripper

	// forgeTransport is nil outside recorded-response tests.
	forgeTransport http.RoundTripper
	// opencodeHomes holds one place per home OpenCode's own commands run in
	// (takeOpenCodeHome).
	opencodeHomes sync.Map
	// prStatus caches the pull and merge request statuses read from gh,
	// glab and az (see pullrequests.go). Its lock is a leaf.
	prStatus     prStatusCache
	requestLists projectRequestLists
	// prLookup rate-limits the lookups of requests opened outside Delta Agent
	// (see prlookup.go). Its lock is a leaf. prLookupWG tracks the lookups in
	// flight; Add happens under mu while the orchestrator is open.
	prLookup   prLookups
	prLookupWG sync.WaitGroup

	// queueKick nudges the scheduler after a task is created or a run ends.
	queueKick chan struct{}
	queueOnce sync.Once
	// beforeStatusTransition, when set (tests only), runs in
	// applyAgentStatus after o.mu is released and before the status's
	// transition, so a test can land a newer observation in between.
	beforeStatusTransition func(taskID string, d herdr.AgentStatusEvent)
	schedCtx               context.Context
	schedCancel            context.CancelFunc

	// retentionCancel stops the optional retention loop. StartRetention adds
	// to retentionWG before releasing mu; Close marks the orchestrator closed
	// under the same lock, so no Add can race its Wait. The join keeps the
	// store alive until a committed batch has finished its deletion audit.
	retentionCancel context.CancelFunc
	retentionWG     sync.WaitGroup

	// backupCancel stops the scheduled-backup loop (StartBackups); backupWG
	// joins it before the store closes, with the same Add-under-mu rule as
	// retention.
	backupCancel context.CancelFunc
	backupWG     sync.WaitGroup

	// updateCancel stops the release-check loop (StartUpdates); updateWG
	// joins it before the store closes, with the same Add-under-mu rule.
	// updateKick wakes it after updates.check or offline mode changed.
	updateCancel  context.CancelFunc
	updateWG      sync.WaitGroup
	updateKick    chan struct{}
	updateCheckMu sync.Mutex
	// releaseMu guards release, the cached release_state row (updates.go).
	releaseMu sync.Mutex
	release   model.ReleaseState

	// scrub queues and runs the background scrub of stored text after a
	// secret or connection value is saved (scrub_auto.go).
	scrub scrubQueue

	// imageCleanupCancel stops the one-time stored-image cleanup
	// (message_images.go). StartMessageImageCleanup adds to imageCleanupWG
	// before releasing mu, so no Add can race Close's Wait.
	imageCleanupCancel context.CancelFunc
	imageCleanupWG     sync.WaitGroup

	// exitUsageWG tracks the usage readings taken after a run ends (see
	// recordExitUsage). Add happens under mu while the orchestrator is open,
	// so no Add can race Close's Wait.
	exitUsageWG sync.WaitGroup
	// claudeUsageWG tracks Claude Code being asked for its plan usage
	// (claude_usage_ask.go). Close cancels and drains it.
	claudeUsageWG sync.WaitGroup
	// ruleAnswerWG tracks the answers auto-answer rules are sending, so
	// Close lets them record what they sent (dialog_rules.go).
	ruleAnswerWG sync.WaitGroup

	// containerRemoveWG tracks the removals of stopped runs' containers
	// (removeRunContainer). Add happens under mu while the orchestrator is
	// open, so no Add can race Close's Wait.
	containerRemoveWG sync.WaitGroup

	// leftovers is the sweep of ended runs' scopes (scope_leftovers.go).
	leftovers leftoverSweep

	// scheduleKick nudges the recurring-task loop after a schedule mutation.
	scheduleKick chan struct{}
	scheduleOnce sync.Once
	// scheduleMu serialises occurrence handling between the loop tick and an
	// explicit run-now, so two concurrent readers cannot both create a task
	// before last_task_id is recorded.
	scheduleMu sync.Mutex

	// agentWaiting is since when a due Agent schedule could not start
	// (thread_schedules.go), by schedule id; agentWaitMu guards it.
	agentWaitMu  sync.Mutex
	agentWaiting map[string]time.Time
	// followUps tells threads what became of the tasks their agents started
	// (thread_follow_ups.go).
	followUps followUps
	// waiting is what watchWaiting saw last.
	waiting waitingWatch
	// planStarts starts the work of approved plans (thread_plan_starts.go).
	planStarts planStarts
	// pauses is the pause state in force (pause.go), replaced whole on each
	// change so the queue, schedules, triggers and starts read it without a
	// lock. pauseMu serialises changes; it is held across the store write
	// only, never with o.mu or around herdr or git.
	pauses  atomic.Pointer[pauseSet]
	pauseMu sync.Mutex
	// triggerMu serialises trigger fires and edits, so the idempotency,
	// skip-while-active and minimum-interval checks and the recorded fire
	// cannot interleave between two concurrent calls.
	triggerMu sync.Mutex

	// issueMu serialises issue read-modify-writes (PATCH, move, accept, the
	// follow sync), so a human edit and a task-driven status change cannot
	// overwrite each other. It never wraps herdr or git calls.
	issueMu sync.Mutex
	// issueDirty holds tasks whose issue may need to follow them. publish
	// fills it (often under o.mu, so it only records); the issue loop drains
	// it. issueSyncMu guards the set and is a leaf lock.
	issueSyncMu sync.Mutex
	issueDirty  map[string]struct{}
	issueKick   chan struct{}
	issueOnce   sync.Once
	// issueSyncRun serialises SyncIssues from taking the set to the last
	// task synced, so a call returns only once every task marked before it
	// has been synced, including tasks the loop's call already took.
	// Only SyncIssues takes it, outside every other lock; it is
	// held across store and git calls.
	issueSyncRun sync.Mutex
	// subtaskChanged holds tasks whose parent may need to follow them, and
	// subtaskParents parents to look at directly (subtask_wait.go). publish
	// fills them, often under o.mu; subtaskWaitMu guards both and is a leaf
	// lock.
	subtaskWaitMu   sync.Mutex
	subtaskChanged  map[string]struct{}
	subtaskParents  map[string]struct{}
	subtaskWaitKick chan struct{}
	// subIssueRefusals, subIssueTold and subIssueRetry belong to the
	// automatic handback of sub-issue subtasks (sub_issues.go): refused
	// blocks a task's agent was not told about, outcomes sent whose record
	// could not be written, and tasks with a retry timer. subtaskWaitMu
	// guards them.
	subIssueRefusals map[string][]subIssueRefusal
	subIssueTold     map[string]time.Time
	subIssueRetry    map[string]bool
	// subIssueGrace is subIssueSettleGrace; tests shorten it.
	subIssueGrace time.Duration
	// handbackMu makes checking what was handed back and sending it one step.
	// It is taken before o.mu, never under it.
	handbackMu      sync.Mutex
	subtaskWaitOnce sync.Once
	// bakeOffKick wakes the loop that announces a bake-off once it is ready
	// to compare (bake_off_ready.go).
	bakeOffKick chan struct{}
	bakeOffOnce sync.Once
	// trackerMu serialises every call to a project's external issue tracker
	// (issue_tracker.go): a pull and a push never interleave. It may wrap
	// issueMu, never the other way round. trackerQMu is the leaf lock over
	// the queues: issues to push (create allows an export), projects to
	// pull, and pushes to retry on the next pull, by project. A flush takes
	// the queues under trackerMu, so one that returns has seen every push
	// queued before it go out (FlushIssueTrackers).
	trackerMu    sync.Mutex
	trackerQMu   sync.Mutex
	trackerDirty map[string]bool
	trackerDue   map[string]bool
	trackerRetry map[string]map[string]bool
	trackerKick  chan struct{}
	trackerOnce  sync.Once
	// trackerNew and trackerCLIToken replace the tracker client and the
	// gh/glab token lookup in tests; nil uses the real ones.
	trackerNew      func(issuetracker.Config) (issuetracker.Client, error)
	trackerCLIToken func(ctx context.Context, name string, args ...string) (string, error)
	// clones are the clone jobs for new projects (project_clone.go);
	// cloneInto replaces worktree.CloneInto in tests, nil uses the real one.
	clones    cloneJobs
	cloneInto func(context.Context, worktree.CloneOptions) error
	// autoDoneOnce starts the loop that closes settled automation tasks
	// (automation_done.go). autoDoneMu guards autoDoneHeld, the reason each
	// held run was last noted for, so a hold is written once; it is a leaf
	// lock.
	autoDoneOnce sync.Once
	autoDoneMu   sync.Mutex
	autoDoneHeld map[string]string
	// questions is the loop that ends questions about the code
	// (question_done.go).
	questions questionLoop
	// merges notices merged requests and marks their tasks done
	// (request_merges.go, merged_done.go).
	merges mergeLoop
	// finishing holds the tasks that an agent is finishing by itself
	// (thread_finish_action.go), one call at a time. The other two are test
	// hooks: between reading a task's folder and the step that is for, and
	// right after the merge.
	finishing        sync.Map
	beforeFinishStep func(merged bool)
	afterFinishMerge func()
	// beforeClose runs between judging a task for close_task and reading
	// everything a click can change again, for tests.
	beforeClose func()
	// beforePush runs between reading what push_task would push and reading
	// again who may, for tests.
	beforePush func()
	// runUsage is what the sweep last read of the plan usage each live Claude
	// run reports (claude_run_usage.go), and when Claude Code was asked itself.
	runUsage claudeRunUsage
	// spendAlertOnce starts the loop that compares the spend budgets with
	// spend (spend_limits.go); spendAlertKick wakes it after a limit changed.
	// spendAlerted caches the keys of alerts already sent, so a task in its
	// warning zone does not claim its alert again on every usage reading.
	spendAlertOnce sync.Once
	spendAlertKick chan struct{}
	spendAlerted   sync.Map
	// dbWatch notices writes to the database from outside the server.
	dbWatch dbWatch

	// skillRepos clones GitHub repositories for external skills (see
	// skill_sources.go); skillRepoSem bounds the clones in flight and
	// skillRepoMu serialises the writes of an import or pull, so two imports
	// of one repository cannot both create the same skill. Neither lock is
	// held while git runs.
	skillRepos   skillrepo.Fetcher
	skillRepoSem chan struct{}
	skillRepoMu  sync.Mutex
	packFetcher  pack.Fetcher

	// setupMu serialises project-setup start and capture, so two clicks cannot
	// start two scans and a capture cannot race an apply on the same row.
	setupMu sync.Mutex

	// webhookSeen dedupes outbound deliveries per task+status+run, and
	// needs_input per dialog of a run, for the notification channels and the
	// desktop alerts apart (claimNotice, dialogNoticeKey). It is pruned on
	// every claim and never blocks a transition. Its lock is a leaf.
	webhookMu   sync.Mutex
	webhookSeen map[string]noticeMark
	// hooks is the webhook delivery engine: in-flight claims, retry policy
	// and the retry loop (see webhooks.go). Its lock is a leaf.
	hooks *webhookRunner
	// push caches the push devices and the VAPID key (push.go). Its lock is
	// a leaf.
	push pushState
	// subtaskReported dedupes the status lines a subtask posts into its
	// parent's conversation.
	subtaskReported subtaskReports

	// subMu serialises subscription add/remove with the run lifecycle so a
	// sweep re-subscribe racing a run end cannot leave a subscription behind.
	// Lock order is subMu -> mu; nothing takes subMu while holding mu.
	subMu sync.Mutex
	// bridgeSessions are the live runs driven over structured messages, each by
	// its pane id and by its agent name (bridge_session.go). bridgeMu guards
	// the map and is a leaf lock.
	bridgeMu       sync.Mutex
	bridgeSessions map[string]*bridgeSession
	// sweepKick has the sweep run now instead of at its next tick.
	sweepKick chan struct{}

	// checks runs project checks per task (see checks.go). Its lock is a
	// leaf: it may be taken under o.mu, never the other way round.
	checks *checkRunner

	// models caches discovered model/effort menus per agent kind.
	models agentModelsCache
	// choices holds the room chosen for tasks that are not stored yet
	// (task_choice.go).
	choices choiceState
	// modelCatalog replaces the shipped model catalogue in tests; nil is
	// modelcatalog.Default.
	modelCatalog *modelcatalog.Catalog
	// claudeManagedDir replaces the folder of Claude Code's managed settings
	// in tests.
	claudeManagedDir string
	// opencodeAPI replaces `opencode api` in tests. Nil runs the binary.
	opencodeAPI opencodeAPIFunc
	// openCodeVersion replaces `opencode --version` in tests, asked after a
	// command of OpenCode failed.
	openCodeVersion func(ctx context.Context, h *host, dir string) ([]byte, error)
	// agyModelsCommand replaces `agy models` in tests. Nil runs the binary in
	// the agents' environment.
	agyModelsCommand agyModelsFunc
	// claudeUsageCommand replaces Claude Code's /usage on a runner ("" is this
	// machine) for an account in tests.
	claudeUsageCommand func(ctx context.Context, runnerID, account string) ([]byte, error)
	// providerCatalog replaces reading a model provider's list in tests
	// (agent_providers.go). Nil fetches it.
	providerCatalog providerCatalogFunc
	// opencodeMCPList replaces asking a run's OpenCode server for its MCP
	// servers in tests. Nil asks the server.
	opencodeMCPList opencodeMCPServersFunc
	// codexFlags caches the codex --no-daemon probe; codexHelp replaces
	// `codex --help` in tests. Nil runs the binary.
	codexFlags codexFlagCache
	codexHelp  codexHelpFunc
	// agentVersions caches each agent CLI's --version (agentversion.go);
	// agentVersionProbe replaces reading it in tests. Nil reads it.
	agentVersions     agentVersionCache
	agentVersionProbe agentVersionProbe

	// ctr caches the container runtime and serialises image builds when
	// [container] is enabled (container.go).
	ctr containerState
	// asks are the questions of sandboxed runs to a person
	// (sandbox_questions.go).
	asks sandboxAsks

	// scratchpadClean, when set, replaces scratchpadCleaner's choice of
	// cleaner. The function seam keeps lifecycle tests away from the host's
	// /proc and /tmp. scratchpadCleaning blocks a concurrent revival/deletion
	// while a done task is being finalized.
	scratchpadClean    func(context.Context, scratchpad.Request) (scratchpad.Result, error)
	scratchpadCleaning map[string]bool
	// moving holds the tasks whose branch is being moved to another machine
	// (task_move.go), under o.mu: a start of one waits for the move.
	moving map[string]bool
	// switching holds the tasks being switched to another subscription and
	// model (task_switch.go), under o.mu. Its value is "" while the switch is
	// in progress and becomes the new run's id once that run row exists, so
	// markers from the old run are ignored while the new run's count.
	switching map[string]string

	// vault seals connection credentials and secret values, and remembers
	// which runs already read which secret (see secrets.go). Its lock is a
	// leaf.
	vault vault
	// users caches whether accounts exist and who a credential is
	// (users.go).
	users userCache
	// signIn holds passkey and single sign-on ceremonies in flight and the
	// provider client (sign_in_flows.go).
	signIn signInState
	// connMu serialises connection and opt-out writes, so the check that two
	// API connections never set the same variable reads committed rows.
	connMu sync.Mutex
	// secretMu serialises secret writes and consent requests and decisions,
	// so a pending request is never filed twice and two decisions cannot both
	// apply.
	secretMu sync.Mutex
	// switchMu serialises branch switches of a project's work tree, so two
	// cannot both pass the busy check (see SwitchProjectBranch). A start in a
	// shared checkout passes through it once its run is recorded, so it waits
	// out a switch that checked for busy tasks before it began.
	switchMu sync.Mutex
	// fetchMu guards fetches, the git fetch running per work tree and
	// remote; callers asking for the same one share it (see fetchUpstream).
	fetchMu sync.Mutex
	fetches map[string]*fetchCall
	// fetchRemote runs one fetch; nil means worktree.FetchUpstream. Tests
	// replace it to count and hold fetches.
	fetchRemote func(context.Context, *worktree.Upstream) error
}

type activeRun struct {
	task    model.Task
	run     model.Run
	cancel  context.CancelFunc
	turnID  int64
	pending string
	// dialog is the parsed dialog the agent is blocked on, nil when it is not
	// blocked or the dialog was not recognised (pending then holds its text).
	dialog *model.Dialog
	// asked names the time that dialog is open (request_advice.go).
	asked askedOnce
	// unreadNoted is set once the timeline has recorded that the agent shows
	// a dialog the parser did not recognise; a recognised dialog, or nothing
	// pending, clears it, so each such episode is recorded once.
	unreadNoted bool
	// unreported marks dialog as one the agent shows while herdr reports it
	// idle, or working for a subagent's request (see unreported.go). It lets
	// the dialog be answered without herdr's blocked, and keeps follow-up
	// messages from being typed into it.
	unreported bool
	// answeredDialog is the id of the dialog last answered through
	// AnswerDialog. Still drawn after it closed, it is not a new question.
	answeredDialog string
	// answeredAt is when that was: the same question asked by a later call
	// is a new one (open_question.go).
	answeredAt time.Time
	// loggedQuestion marks an unreported question only the agent's log
	// proves: its screen is read with prompt.Parse while the log holds it
	// open. rereading claims the reads for options not drawn yet, and
	// questionCheck the look after the log showed a question call.
	loggedQuestion, rereading, questionCheck bool
	// initialTyped is the initial prompt as typed, kept until the agent's
	// native transcript echoes a user turn. Typed before the agent's UI
	// started, it waits behind the agent's startup dialogs and needs an
	// Enter once they have been answered (afterDialog).
	initialTyped string
	// briefRetyped is set once afterDialog typed initialTyped a second time,
	// after a startup dialog lost it (Codex only): it is never typed a third
	// time.
	briefRetyped bool
	// screenCheck claims afterDialog's look at the screen, one at a time.
	// While it is set and initialTyped is not empty, idle and done do not
	// settle the task (holdsSettle).
	screenCheck bool
	// rewatch asks for a new afterDialog watch when the one holding
	// screenCheck ends before it sees a dialog answered meanwhile.
	rewatch bool
	// answering is set while AnswerDialog drives the dialog. Status events
	// that arrive meanwhile are held in deferredStatus (the latest only):
	// the answer flow decides the outcome, and the held event is replayed
	// once it is done.
	answering      bool
	deferredStatus *herdr.AgentStatusEvent
	initialPrompt  string
	// initialDelivering claims an in-flight initial-prompt delivery so a
	// racing idle event cannot append the same prompt twice.
	initialDelivering bool
	// recoveringTurn is the turn whose stalled prompt recoverStalled is still
	// trying to send, 0 otherwise. The agent reads idle meanwhile, so idle and
	// done events must not settle the task: the recovery settles it itself.
	recoveringTurn int64
	// deliveringTurn is the turn whose prompt a delivery goroutine is still
	// sending and awaiting, 0 otherwise, and deliveringText the text it
	// typed. While that text waits in Codex's input box an idle does not
	// settle the task: the delivery finds the swallowed Enter and settles the
	// turn itself (codexPromptWaiting).
	deliveringTurn int64
	deliveringText string
	// dialogTurn is the turn during which the task last went to
	// needs_input. A turn that met a dialog after its prompt was typed
	// cannot read the agent's idle as its end (finishTurn).
	dialogTurn int64
	// lastStatus is the most recent herdr agent status (set at start, at
	// attach/reconcile and on every status event). "unknown" drives the warning
	// surfaced on TaskView/DashboardRun.
	lastStatus string
	// statusSeq counts the status observations onAgentStatus has taken in,
	// so a status read earlier and replayed later (replayStatus) can tell
	// that a newer one arrived meanwhile and must not be overwritten.
	statusSeq uint64
	// background is the work the agent left running (shells, monitors,
	// background subagents) as the transcript tailer last read it. While it
	// is non-empty a settled turn is waiting, not review.
	background []model.BackgroundJob
	// backgroundIdleSince is when a waiting task's background work was
	// first seen gone; zero otherwise.
	backgroundIdleSince time.Time
	// ended is set, under o.mu, when a transition ends the run, before its
	// context is cancelled. The tailer then knows the run ended, rather than
	// the platform shutting down or the run being attached anew, and takes a
	// last usage reading.
	ended bool
	// spend is the task-limit state of this run (spend_limits.go): paused
	// while the task has spent its limit since a person last replied.
	spend runSpend
	// ruleAnswering is the dialog an auto-answer rule is answering, ""
	// otherwise, and ruleAnsweredAt when the latest such answer began
	// (dialog_rules.go). ruleFailed is the dialog a rule failed to answer,
	// left to a person until it leaves the screen.
	ruleAnswering  string
	ruleAnsweredAt time.Time
	ruleFailed     string
	// ruleConfirming is the dialog of a request the agent's log has to name
	// (a wrapped command, an OpenCode MCP tool) whose log is read again
	// until it does (confirmLater). ruleCalls are the shell calls of the
	// agent's log whose approval a rule answered in this run: a call is
	// answered by a rule once (dialog_confirm.go).
	ruleConfirming string
	ruleCalls      map[string]bool
	// lastCall is the newest main-conversation model call the transcript
	// tailer last read: the context a next turn sends again and when the
	// prompt cache was last refreshed. Zero until the source reports one.
	lastCall transcript.LastCall
}

// New builds an orchestrator. The herdr client may be nil in tests; calls that
// need it then return ErrUnavailable.
func New(d Deps) *Orchestrator {
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	schedCtx, schedCancel := context.WithCancel(context.Background())
	newClient := d.RuntimeClient
	if newClient == nil {
		newClient = defaultRuntimeClient
	}
	o := &Orchestrator{
		timing:             newTimings(),
		st:                 d.Store,
		prices:             d.Prices,
		locks:              d.Locks,
		newRuntimeClient:   newClient,
		bus:                d.Bus,
		log:                logger,
		tr:                 d.Transcript,
		start:              time.Now(),
		build:              d.Build,
		configPath:         d.ConfigPath,
		ensureHost:         ensureHostSession,
		active:             make(map[string]*activeRun),
		runnerConns:        make(map[string]*runnerConn),
		runnersRecovered:   make(map[string]bool),
		starting:           make(map[string]*startAttempt),
		byPane:             make(map[string]string),
		admitted:           make(map[string]string),
		runtimeKick:        make(chan struct{}, 1),
		queueKick:          make(chan struct{}, 1),
		schedCtx:           schedCtx,
		schedCancel:        schedCancel,
		scheduleKick:       make(chan struct{}, 1),
		updateKick:         make(chan struct{}, 1),
		issueKick:          make(chan struct{}, 1),
		scrub:              scrubQueue{kick: make(chan struct{}, 1)},
		subtaskWaitKick:    make(chan struct{}, 1),
		subIssueGrace:      subIssueSettleGrace,
		bakeOffKick:        make(chan struct{}, 1),
		followUps:          followUps{kick: make(chan struct{}, 1)},
		planStarts:         planStarts{kick: make(chan struct{}, 1)},
		trackerKick:        make(chan struct{}, 1),
		spendAlertKick:     make(chan struct{}, 1),
		webhookSeen:        make(map[string]noticeMark),
		hooks:              newWebhookRunner(),
		checks:             newCheckRunner(),
		scratchpadCleaning: make(map[string]bool),
		moving:             make(map[string]bool),
		switching:          make(map[string]string),
		skillRepoSem:       make(chan struct{}, 2),
	}
	o.router = runtimeRouter{o: o}
	o.sweepKick = make(chan struct{}, 1)
	o.usage.src = d.Usage
	o.h.Store(d.Herdr)
	// The file is the base; stored overrides are layered on it before any
	// loop starts, so the first queue pass already sees them.
	o.loadSettings(d.Config, d.Settings)
	taskhome.Confine(o.conf().Storage.DataDir)
	o.initReleaseState()
	o.registerCustomAdapters()
	if err := o.loadCustomConnectionCatalog(d.Config.Connections.CatalogFile); err != nil {
		o.catalogErr = err
		logger.Error("connection catalogue file", "err", err)
	}
	// Likewise the pauses: a pause in force at shutdown holds the first
	// queue pass, schedule tick and trigger fire after a restart.
	o.loadPauses()
	// The manager exists whenever there is a worktree root, so [git]
	// worktrees can be switched on at runtime and worktrees made earlier
	// stay reviewable after it is switched off. worktreesEnabled() decides
	// whether new runs get one.
	if d.Config.Git.WorktreeRoot != "" {
		o.wt = worktree.New(d.Config.Git.WorktreeRoot)
	}
	o.openGuard(schedCtx)
	if o.bus == nil {
		o.bus = events.New()
	}
	o.muteForeignDesktop(d.InvokedBy)
	// Checks a previous process left queued or running can never finish.
	o.interruptCheckRuns()
	o.initThreadTurns()
	// The queue scheduler runs from construction (not from herdr readiness) so
	// queued tasks drain at boot. It exits on Close.
	o.startScheduler()
	// Recurring schedules likewise run from construction: due occurrences
	// create queued tasks and let the queue own admission.
	o.startScheduleLoop()
	// Issues follow their tasks: task notifications mark them, this loop
	// moves them.
	o.startIssueLoop()
	// A task that delegated subtasks waits for them: subtask changes mark
	// their parent, this loop moves it between waiting and review.
	o.startSubtaskWaitLoop()
	// Linked issues are pushed to and pulled from the project's external
	// tracker.
	o.startTrackerLoop()
	// Push devices are read before the webhook loop starts, so a retry of a
	// push delivery finds its device.
	o.loadPushDevices()
	// Webhook retries run from construction too, so deliveries a previous
	// process left pending resume at boot.
	o.startWebhookLoop()
	// Tasks an automation started close themselves once their turn settles.
	o.startAutoDoneLoop()
	// So do questions about the code, under a rule of their own.
	o.startQuestionLoop()
	// And tasks whose request a person merged, where the project says so.
	o.startMergeLoop()
	// A bake-off says once when its contenders can be compared. Its push goes
	// to the devices loaded above.
	o.startBakeOffLoop()
	// Agent threads hear what became of the tasks they started.
	o.startFollowUpLoop()
	o.startWaitingWatch()
	// The work of a plan starts as its issues are finished.
	o.startPlanLoop()
	// Spend budgets raise their warnings and alerts.
	o.startSpendAlertLoop()
	// Writes to delta-agent.db that bypass the API are noticed and reported.
	o.startDBWatch()
	return o
}

// Bus exposes the event bus for the SSE handler.
func (o *Orchestrator) Bus() *events.Bus { return o.bus }

// runOnCurrentRuntime reports whether a run's recorded session belongs to the
// runtime this server uses now. Pane ids are only unique inside one runtime:
// herdr and the built-in host number them alike, so a pane read or resize must
// never cross a backend switch.
//
// A remote runner's run is on its runner's runtime, which the router reaches
// by the runner prefix of its ids, or refuses with RunnerOfflineError while
// the runner is away.
func (o *Orchestrator) runOnCurrentRuntime(run model.Run) bool {
	if run.RunnerID != "" {
		return run.HerdrSession == runnerSession(run.RunnerID)
	}
	session := o.conf().RuntimeSession()
	if run.HerdrSession == "" {
		// Runs from before the session was recorded ran in herdr.
		return !o.conf().Runtime.Direct()
	}
	return run.HerdrSession == session
}

// foreignRunError explains a run left in the other runtime.
func (o *Orchestrator) foreignRunError(run model.Run) error {
	return conflict("this run's agent is in %s, not the current runtime; retry the task to resume it in %s",
		runtimeLabel(run.HerdrSession), runtimeLabel(o.conf().RuntimeSession()))
}

// defaultRuntimeClient builds the client for cfg's backend.
func defaultRuntimeClient(cfg config.Config) (*herdr.Client, error) {
	hcfg, err := runtimebackend.ClientConfig(cfg)
	if err != nil {
		return nil, err
	}
	return herdr.NewReconnecting(hcfg)
}

// Uptime reports how long the process has been serving.
func (o *Orchestrator) Uptime() time.Duration { return time.Since(o.start) }

// Config returns a copy of the effective configuration: config.toml with
// the overrides Settings stored on top.
func (o *Orchestrator) Config() config.Config { return *o.conf() }

// RuntimeClient is the live client of the runtime backend (herdr or the
// terminal host), nil before one is set. A backend switch replaces it, so
// ask again rather than keep it.
func (o *Orchestrator) RuntimeClient() *herdr.Client { return o.local() }

// PublishHealth tells clients a run of the system checks finished.
func (o *Orchestrator) PublishHealth() { o.publish(events.HealthUpdated, "", "", 0) }

// DBPath is the SQLite file backing this instance.
func (o *Orchestrator) DBPath() string { return o.conf().Server.DB }

var hintNotConnected = i18n.Define("server.hint.notConnected",
	"Delta Agent has not connected to its runtime yet. It does once the server finishes starting; "+
		"if this stays, Settings › Health shows why.",
	"Explains why the runtime (herdr or the built-in terminal host) has no status yet.")

// Health pings the runtime (herdr or the built-in terminal host), with a
// short timeout so the dashboard never hangs.
func (o *Orchestrator) Health(ctx context.Context) model.HerdrHealth {
	cfg := o.conf()
	h := model.HerdrHealth{Session: cfg.RuntimeSession(), Backend: cfg.Runtime.Backend}
	if o.client() == nil {
		h.Error = "runtime client not initialised"
		h.Hint, h.HintMsg = hintNotConnected.Say(nil)
		return h
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	pong, err := o.client().Ping(ctx)
	if err != nil {
		h.Error = err.Error()
		if m, ok := health.Explanation(err); ok {
			h.Hint, h.HintMsg = m.Say(nil)
		}
		herdrProblem(*cfg, err, &h)
		return h
	}
	h.OK = true
	h.Version = pong.Version
	h.Protocol = pong.Protocol
	if cfg.Runtime.Direct() {
		h.Host = o.hostBuild(pong)
	}
	return h
}

// BeginShutdown cancels every start attempt in flight and refuses new starts,
// manual, retried or queued. serve calls it as soon as a stop signal arrives,
// before HTTP shutdown waits for the requests in flight: a start from the UI
// runs inside its request, and http.Server.Shutdown never cancels one, so
// without this HTTP shutdown waited out the whole start before Close could
// cancel it. Live runs, checks, retention and the background loops
// carry on until Close, which drains the cancelled attempts against the same
// ShutdownGrace deadline, so the two waits overlap. A second call, or one
// after Close, does nothing.
func (o *Orchestrator) BeginShutdown() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.startsStopped {
		return
	}
	o.startsStopped = true
	o.shutdownBegan = time.Now()
	for _, att := range o.starting {
		// Shutdown behaves like a user stop: the attempt cleans up and settles
		// its task to stopped rather than persisting a failure.
		att.intent = startIntentStop
		att.cancel()
	}
}

// startsRefused reports that no start may begin: the orchestrator is closed
// or BeginShutdown ran.
func (o *Orchestrator) startsRefused() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.closed || o.startsStopped
}

// Close stops all per-run goroutines, cancels any start attempts in flight and
// gives retention up to 10 s to finish a committed deletion batch's audit before
// the store closes. It deliberately leaves herdr running. Start attempts and
// Agent turns drain for up to ShutdownGrace, counted from BeginShutdown when that ran first.
func (o *Orchestrator) Close() {
	o.mu.Lock()
	o.closed = true
	drainFor := ShutdownGrace
	if !o.shutdownBegan.IsZero() {
		drainFor = max(shutdownDrainFloor, ShutdownGrace-time.Since(o.shutdownBegan))
	}
	retentionCancel := o.retentionCancel
	backupCancel := o.backupCancel
	updateCancel := o.updateCancel
	scrubCancel := o.scrub.cancel
	imageCleanupCancel := o.imageCleanupCancel
	runs := make([]*activeRun, 0, len(o.active))
	for _, ar := range o.active {
		runs = append(runs, ar)
	}
	attempts := make([]*startAttempt, 0, len(o.starting))
	for _, att := range o.starting {
		// Shutdown behaves like a user cancel: the start attempt must clean up
		// rather than persist a failure while we are stopping.
		att.intent = startIntentStop
		attempts = append(attempts, att)
	}
	o.active = make(map[string]*activeRun)
	o.starting = make(map[string]*startAttempt)
	o.byPane = make(map[string]string)
	o.admitted = make(map[string]string)
	o.switching = make(map[string]string)
	o.mu.Unlock()
	o.schedCancel()
	if retentionCancel != nil {
		retentionCancel()
	}
	if backupCancel != nil {
		backupCancel()
	}
	if updateCancel != nil {
		updateCancel()
	}
	if scrubCancel != nil {
		scrubCancel()
	}
	if imageCleanupCancel != nil {
		imageCleanupCancel()
	}
	for _, ar := range runs {
		if ar.cancel != nil {
			ar.cancel()
		}
	}
	for _, att := range attempts {
		if att.cancel != nil {
			att.cancel()
		}
	}
	// Worktree creation deliberately ignores attempt cancellation so git can
	// finish registering the directory. Do not let main close the store or exit
	// underneath that work; a bounded drain also gives cancellation cleanup and
	// the final task-state write time to complete. After BeginShutdown the
	// attempts have been cancelled since then and HTTP shutdown has spent part
	// of the same grace waiting on them, so only what is left of it applies.
	drained := make(chan struct{})
	go func() {
		// schedCancel ended the Agent turns. A change one of them had begun
		// goes on for its own time; the next server looks up what became of
		// one that is cut off here (recoverAgentActions).
		o.closeThreadTurns()
		o.startingWG.Wait()
		// schedCancel ended the wait of any exit usage reading in flight.
		o.exitUsageWG.Wait()
		// schedCancel ended any container removal in flight; the next
		// server's sweep finishes it.
		o.containerRemoveWG.Wait()
		// and the sweep of ended runs' scopes, which goes on there too.
		o.leftovers.wg.Wait()
		// and any question to Claude Code for its plan usage.
		o.claudeUsageWG.Wait()
		// schedCancel also killed the git of any checkout branch read, which
		// may go on to start a request lookup.
		o.branchRefreshWG.Wait()
		// It killed any request lookup's CLI too.
		o.prLookupWG.Wait()
		// and ended the answers rules were sending.
		o.ruleAnswerWG.Wait()
		// and stopped the clones for new projects, which remove their
		// folders.
		o.closeClones()
		close(drained)
	}()
	drainTimer := time.NewTimer(drainFor)
	defer drainTimer.Stop()
	select {
	case <-drained:
	case <-drainTimer.C:
		o.log.Warn("shutdown: start attempts or Agent turns did not drain", "grace", ShutdownGrace.String())
	}
	// End the links with MCP servers, and the programs behind them, while the
	// container engine is still there to remove them.
	o.closeTools()
	// Kill running checks and record them as interrupted.
	o.checks.close()
	// Stop serving the run gateways; their folders stay for the next
	// server process, which reopens them for the runs still live.
	o.closeContainerGateways()
	// schedCancel aborted any webhook POST in flight; wait for those
	// goroutines so none writes after the store closes. Their rows stay
	// pending and resume on the next boot.
	if o.hooks != nil {
		o.hooks.close()
	}
	if retentionCancel != nil {
		o.waitRetention()
	}
	if backupCancel != nil {
		o.waitBackups()
	}
	if updateCancel != nil {
		o.waitUpdates()
	}
	if scrubCancel != nil {
		o.waitSecretScrub()
	}
	if imageCleanupCancel != nil {
		o.waitImageCleanup()
	}
	// Runners keep their agents; the next server process reconciles them
	// when they connect again.
	o.closeRunners()
	o.closeBridgeSessions()
	if c := o.local(); c != nil {
		_ = c.Close()
	}
}

func (o *Orchestrator) publish(t events.Type, taskID, runID string, seq int64) {
	o.bus.Publish(events.Event{Type: t, TaskID: taskID, RunID: runID, Seq: seq})
	if t == events.TaskCreated || t == events.TaskUpdated {
		o.noteTaskChanged(taskID)
		o.noteSubtaskChanged(taskID)
		o.kickBakeOffs()
	}
	if t == events.TaskUpdated || t == events.TaskNeedsInput {
		o.noteAgentTask(taskID)
		o.notePlanTask(taskID)
	}
	if t == events.TaskDeleted {
		o.noteAgentTask(taskID) // its thread no longer waits for it
	}
}

// transition applies a task/run status change exactly once and persists it.
// Callers must not hold o.mu. When the transition ends the run, its pane
// subscription is removed after the lock is released: network I/O must never
// happen while o.mu is held.
//
// A settle into review becomes waiting while the run has background work or
// the task has open subtasks, and needs_input while it is paused at its spend
// limit.
func (o *Orchestrator) transition(taskID string, ts model.TaskStatus, rs model.RunStatus, reason string) error {
	return o.transitionIf(taskID, ts, rs, reason, nil)
}

// errStaleStatus refuses a status's transition: a newer status observation
// was taken in after it.
var errStaleStatus = conflict("a newer agent status was taken in")

// transitionAtStatusSeq is transition for a status observation taken in as
// the run's statusSeq seq. The seq is compared in the same critical section
// that applies the change, so a newer observation taken in meanwhile always
// wins and the stale one changes nothing (errStaleStatus).
func (o *Orchestrator) transitionAtStatusSeq(taskID string, ts model.TaskStatus, rs model.RunStatus, seq uint64) error {
	return o.transitionIf(taskID, ts, rs, "", func(ar *activeRun) bool { return ar.statusSeq == seq })
}

// transitionIf is transition guarded by ok, which is evaluated under o.mu
// against the task's active run before anything changes. A refused guard
// returns errStaleStatus.
func (o *Orchestrator) transitionIf(taskID string, ts model.TaskStatus, rs model.RunStatus, reason string, ok func(*activeRun) bool) error {
	// Read before the lock: no store query runs under o.mu here. A subtask
	// that changes in between marks this task again (noteSubtaskChanged), and
	// followSubtasks corrects the settle.
	subtasksOpen := ts == model.TaskReview && o.subtasksOpen(context.Background(), taskID)
	o.mu.Lock()
	if ok != nil {
		if ar, found := o.active[taskID]; found && !ok(ar) {
			o.mu.Unlock()
			return errStaleStatus
		}
	}
	if settled := o.settledStatusLocked(taskID, ts, subtasksOpen); settled != ts {
		if settled == model.TaskNeedsInput {
			// Held at its spend limit: the run waits on a person too.
			rs = model.RunNeedsInput
		}
		ts = settled
	}
	// A question about the code has nothing to review: no checks, and no
	// word that it waits for one (question_done.go).
	question := false
	if ar, found := o.active[taskID]; found {
		question = ts == model.TaskReview && ar.task.IsQuestion()
	}
	paneID, prev, title, runID, err := o.transitionLocked(taskID, ts, rs, reason)
	if err == nil && ts != prev {
		// Keep the audit event ordered with the transition that produced it.
		// Insights uses these measured states instead of inferring later ones
		// from messages and adjacent timeline events.
		o.timeline(context.Background(), taskID, runID, "task.status", map[string]any{
			"from": string(prev), "to": string(ts), "run": runID,
		})
	}
	var checkGen uint64
	if err == nil && ts != prev {
		// Every status change cancels the task's checks in flight; a settle
		// into review claims a new generation and runs them again. Both
		// happen under o.mu so a racing transition cannot reorder them.
		if ts == model.TaskReview && !question {
			checkGen = o.checks.bump(taskID, errChecksSuperseded)
		} else {
			o.cancelChecks(taskID, checksLeftCause(ts))
		}
	}
	// Counted under o.mu, so Close either waits for the work or none starts, and
	// whoever sees the new status finds the work that goes with it.
	settles := err == nil && !ts.Active() && ts != prev && !o.closed
	if settles {
		o.branchRefreshWG.Add(1)
	}
	o.mu.Unlock()
	if paneID != "" {
		o.unsubscribePane(paneID)
	}
	// The agent's commits come first: the checks, the branch and the lookup of
	// its request read the repository.
	taken := make(chan struct{})
	if checkGen != 0 {
		go func() {
			<-taken
			o.startReviewChecks(taskID, checkGen)
		}()
	}
	if !settles {
		close(taken)
	} else {
		go func() {
			defer o.branchRefreshWG.Done()
			o.takeEndedTurn(taskID)
			close(taken)
			// An answer that came during the turn.
			o.tellAnswers(o.schedCtx, taskID)
			if !prev.Active() {
				return // background work ended, or the agent did after its turn
			}
			// The agent's turn ended: the branch its shared checkout has checked
			// out now is the one its work is on (it may have switched).
			o.refreshCheckoutBranch(taskID, runID)
			if question {
				return
			}
			// The agent may have opened a request itself during the turn.
			o.lookupPullRequest(taskID, prLookupAfterSettle)
		}()
	}
	if err == nil {
		// Leaving an active state (a settled turn into review, or a terminal
		// state) frees a queue slot, so let the scheduler admit the next task.
		if !ts.Active() {
			o.kickQueue()
		}
		if ts != prev && !question {
			if ts == model.TaskNeedsInput || ts == model.TaskReview || ts == model.TaskFailed {
				o.notifyTask(taskID, runID, title, ts, reason)
			}
			o.notifyWebhook(taskID, runID, title, ts, reason)
			o.reportSubtaskStatus(taskID, runID, ts, reason)
		}
	}
	return err
}

// transitionLocked applies a transition under o.mu. It returns the pane ID of a
// run that just ended so the caller can unsubscribe it after unlocking, plus
// the previous status, title and run id used by notifications.
func (o *Orchestrator) transitionLocked(taskID string, ts model.TaskStatus, rs model.RunStatus, reason string) (string, model.TaskStatus, string, string, error) {
	ar, ok := o.active[taskID]
	if !ok {
		return "", "", "", "", conflict("task %s is not active", taskID)
	}
	if o.closed {
		return "", "", "", "", conflict("orchestrator is shutting down")
	}
	if !canTransition(ar.task.Status, ts) {
		return "", "", "", "", conflict("illegal transition %s -> %s", ar.task.Status, ts)
	}
	now := time.Now().UTC()
	prev := ar.task.Status
	ar.task.Status = ts
	ar.task.UpdatedAt = now
	if ts.Terminal() {
		ar.task.FinishedAt = &now
	}
	// Only failure is an error. stopped and done clear a stale message left by
	// a previous attempt instead of recording the reason as a task error.
	if ts == model.TaskFailed {
		ar.task.Error = reason
	} else {
		ar.task.Error = ""
	}
	ar.run.Status = rs
	ar.run.LastActivityAt = now
	if rs == model.RunEnded {
		ar.run.EndedAt = &now
		ar.run.ExitReason = reason
	}
	if err := o.st.SetTaskStatus(context.Background(), ar.task.ID, ts, ar.task.Error); err != nil {
		o.log.Error("persist task status", "task", taskID, "err", err)
	}
	if err := o.st.UpdateRun(context.Background(), ar.run); err != nil {
		o.log.Error("persist run", "run", ar.run.ID, "err", err)
	}
	o.publish(events.TaskUpdated, ar.task.ID, ar.run.ID, 0)
	o.publish(events.RunUpdated, ar.task.ID, ar.run.ID, 0)
	if ts == model.TaskNeedsInput {
		ar.dialogTurn = ar.turnID
		o.publish(events.TaskNeedsInput, ar.task.ID, ar.run.ID, 0)
	}
	if rs == model.RunEnded {
		paneID := ar.run.PaneID
		runID := ar.run.ID
		delete(o.active, taskID)
		if ar.run.PaneID != "" {
			delete(o.byPane, ar.run.PaneID)
		}
		ar.ended = true
		if ar.cancel != nil {
			ar.cancel()
		}
		return paneID, prev, ar.task.Title, runID, nil
	}
	return "", prev, ar.task.Title, ar.run.ID, nil
}

// subscribePane registers the pane status subscription for a run that is still
// live. It is safe to call repeatedly (the client dedupes). Taking subMu while
// re-checking the run under mu orders it with unsubscribePane: either the run
// is already gone and nothing is subscribed, or the subscribe completes first
// and the run-end unsubscribe removes it afterwards.
func (o *Orchestrator) subscribePane(ctx context.Context, taskID, runID, paneID string) error {
	if o.client() == nil || paneID == "" {
		return nil
	}
	o.subMu.Lock()
	defer o.subMu.Unlock()
	o.mu.Lock()
	ar, ok := o.active[taskID]
	live := ok && ar.run.ID == runID
	o.mu.Unlock()
	if !live {
		return nil
	}
	return o.client().Subscribe(ctx, []herdr.Subscription{paneStatusSub(paneID)})
}

// unsubscribePane removes a pane's status subscription after its run ended. It
// is best-effort: a short timeout keeps the ending transition responsive, and
// Close drops every remaining subscription with the shared connection anyway.
func (o *Orchestrator) unsubscribePane(paneID string) {
	if paneID == "" || o.client() == nil {
		return
	}
	o.subMu.Lock()
	defer o.subMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), unsubscribeTimeout)
	defer cancel()
	if err := o.client().Unsubscribe(ctx, []herdr.Subscription{paneStatusSub(paneID)}); err != nil {
		o.log.Debug("unsubscribe pane", "pane", paneID, "err", err)
	}
}

func (o *Orchestrator) timeline(ctx context.Context, taskID, runID, typ string, payload map[string]any) {
	if payload == nil {
		payload = map[string]any{}
	}
	if name := actingAgent(ctx); name != "" {
		// "agent" is the kind of agent that runs the task on these events.
		payload["by_agent"] = name
	}
	if err := o.st.AppendEvent(ctx, model.TimelineEvent{
		TaskID: taskID, RunID: runID, Type: typ, Payload: payload, CreatedAt: time.Now().UTC(),
	}); err != nil {
		o.log.Warn("append timeline event", "type", typ, "err", err)
	}
}

// StartReconcile brings state back in line with a running herdr after a
// platform restart. It is safe to call once at boot: the event and sweep loops
// are started exactly once, while the boot snapshot retries until herdr answers
// so a transient outage cannot leave DB-active runs unattached forever.
func (o *Orchestrator) StartReconcile(ctx context.Context) error {
	h := o.local()
	if h == nil {
		return ErrUnavailable
	}
	gen := o.currentRuntimeGen()
	// Consume lifecycle events and watch for agents that vanish without one.
	o.startRuntimeLoops(ctx)
	snap, err := o.snapshotWithRetry(ctx, h)
	if err != nil {
		return fmt.Errorf("reconcile: snapshot: %w", err)
	}
	if !o.runtimeCurrent(gen) {
		return fmt.Errorf("reconcile: runtime backend changed")
	}
	byPane := make(map[string]herdr.Agent, len(snap.Agents))
	for _, a := range snap.Agents {
		if a.PaneID != "" {
			byPane[a.PaneID] = a
		}
	}
	// A workspace ID is normally persisted with the run, but a crash between
	// workspace.create and the UPDATE leaves it empty. Fall back to a
	// platform label only when it identifies exactly one workspace, so a
	// truncated/duplicate label can never close someone else's workspace.
	workspacesByLabel := make(map[string][]herdr.Workspace)
	for _, ws := range snap.Workspaces {
		if strings.HasPrefix(ws.Label, "task-") {
			workspacesByLabel[ws.Label] = append(workspacesByLabel[ws.Label], ws)
		}
	}
	bridges := bridgeLeftovers(ctx, o.localHost())
	active, err := o.st.ActiveRuns(ctx)
	if err != nil {
		return fmt.Errorf("reconcile: active runs: %w", err)
	}
	o.cleanBridges(ctx, o.localHost(), bridges, active)
	// Only the latest active run per task is authoritative. A crash can leave
	// more than one non-ended row (for example a start that created a run but
	// never attached). Treating every row as an independent boot candidate
	// would let an older row's missing pane fail the task and close the healthy
	// run's workspace.
	groups, taskIDs := groupActiveRuns(active)
	// Workspace IDs persisted by any active run are authoritative. Snapshot
	// them before visiting tasks so a label fallback can never close another
	// run's workspace (labels are truncated task ids and can collide).
	claimedWorkspaces := make(map[string]string, len(active))
	for _, run := range active {
		if run.WorkspaceID != "" {
			claimedWorkspaces[run.WorkspaceID] = run.ID
		}
	}
	runtimeSession := o.conf().RuntimeSession()
	live := make(map[string]bool)
	owned := workspaceOwnership{
		ids:    make(map[string]bool, len(active)),
		labels: make(map[string]bool, len(active)),
		skip:   make(map[string]bool),
	}
	for _, taskID := range taskIDs {
		if !o.runtimeCurrent(gen) {
			return fmt.Errorf("reconcile: runtime backend changed")
		}
		runs := groups[taskID]
		run := runs[len(runs)-1]
		if run.RunnerID != "" {
			// A runner's runs live in its own runtime: they are reconciled
			// when it connects (reconcileRunner), and stay as they are
			// while it is away.
			continue
		}
		o.supersedeRuns(ctx, run, runs[:len(runs)-1])

		// A run recorded under another runtime (the other backend, or a
		// herdr session renamed since) has pane and workspace ids that mean
		// nothing here or, worse, name another agent's pane: herdr and the
		// built-in host number them alike. It is lost, and nothing of it is
		// closed in this runtime.
		foreign := run.HerdrSession != "" && run.HerdrSession != runtimeSession
		agent, found := byPane[run.PaneID]
		paneLive := run.PaneID != "" && found && !foreign
		inFlightStart := o.startingFor(run.TaskID)
		attached := o.attachedRunID(run.TaskID) == run.ID
		if run.Transport != "" && !foreign && !inFlightStart && !attached && run.PaneID != "" {
			// What the runtime makes of the bridge's pane says nothing: the
			// bridge answers for its agent.
			agent, err = o.attachBridgeSession(ctx, run)
			paneLive = err == nil
		}
		switch reconcileActionFor(inFlightStart, attached, paneLive) {
		case reconcileSkipStarting:
			// A start attempt in this process owns the run until it attaches:
			// the row can legitimately have no pane (or a pane whose agent has
			// not registered yet). An attachment that won the race after the
			// snapshot is equally authoritative. Record the workspace so the
			// orphan pass cannot close it mid-start; the owning goroutine will
			// attach, deliver and transition the run.
			owned.own(run)
			o.log.Debug("reconcile: skipping run owned by the platform",
				"task", run.TaskID, "run", run.ID, "starting", inFlightStart, "attached", attached)
			continue
		case reconcilePaneLost:
			// A pane lost while the platform was down is a failure unless the
			// human already settled the task (stop/done wins over reconcile).
			reason := "agent pane was lost while the platform was down"
			var detail map[string]any
			if foreign {
				reason = fmt.Sprintf("the agent ran in %s, which this server no longer uses; retry to resume it here", runtimeLabel(run.HerdrSession))
				detail = map[string]any{"session": run.HerdrSession, "runtime_session": runtimeSession}
			}
			if !o.endLostRun(ctx, run, reason, detail) {
				continue
			}
			if foreign {
				continue
			}
			// Close this run's specific workspace instead of relying on the
			// label-based orphan pass, which treats every DB-active run as
			// owned even when its pane is gone. A label fallback is only safe
			// when no other active run claims that workspace.
			workspaceID := run.WorkspaceID
			if workspaceID == "" {
				if matches := workspacesByLabel[WorkspaceLabel(run.TaskID)]; len(matches) == 1 {
					candidate := matches[0].WorkspaceID
					owner, claimed := claimedWorkspaces[candidate]
					if (!claimed || owner == run.ID) && !owned.ids[candidate] {
						workspaceID = candidate
					} else {
						o.log.Warn("reconcile: not closing a label workspace owned by another run",
							"task", run.TaskID, "run", run.ID, "workspace", candidate)
					}
				}
			}
			if workspaceID != "" {
				closeCtx, cancel := context.WithTimeout(ctx, workspaceCloseTimeout)
				err := h.WorkspaceClose(closeCtx, workspaceID)
				cancel()
				if err != nil {
					// Leave it eligible for the label-based orphan pass below,
					// which retries within this boot.
					o.log.Warn("reconcile: close lost run workspace", "workspace", workspaceID, "err", err)
				} else {
					owned.skip[workspaceID] = true
				}
			}
			continue
		}

		task, err := o.st.GetTask(ctx, run.TaskID)
		if err != nil || task == nil {
			continue
		}
		live[agent.PaneID] = true
		owned.own(run)
		if !o.attachLiveRun(ctx, task, run, agent, func() bool { return !o.runtimeSwitching && o.runtimeGen == gen }) {
			return fmt.Errorf("reconcile: runtime backend changed")
		}
	}
	// Close platform-owned workspaces that have no live run.
	for _, ws := range orphanTaskWorkspaces(snap.Workspaces, owned) {
		closeCtx, cancel := context.WithTimeout(ctx, workspaceCloseTimeout)
		err := h.WorkspaceClose(closeCtx, ws.WorkspaceID)
		cancel()
		if err != nil {
			o.log.Warn("close orphan workspace", "workspace", ws.WorkspaceID, "err", err)
		} else {
			o.log.Info("closed orphan workspace", "workspace", ws.WorkspaceID, "label", ws.Label)
		}
	}
	o.publish(events.HerdrStatus, "", "", 0)
	o.log.Info("reconcile complete", "active_runs", len(active), "live_panes", len(live), "workspaces", len(snap.Workspaces))
	return nil
}

// supersedeRuns ends the older non-ended runs of a task whose latest run is
// run: only the latest one is authoritative.
func (o *Orchestrator) supersedeRuns(ctx context.Context, run model.Run, older []model.Run) {
	for _, old := range older {
		now := time.Now().UTC()
		old.Status = model.RunEnded
		old.EndedAt = &now
		old.ExitReason = "superseded"
		old.LastActivityAt = now
		if err := o.st.UpdateRun(ctx, old); err != nil {
			o.log.Warn("reconcile: supersede run", "task", old.TaskID, "run", old.ID, "err", err)
			continue
		}
		o.timeline(ctx, old.TaskID, old.ID, "reconcile.superseded", map[string]any{
			"by_run": run.ID,
		})
		o.publish(events.RunUpdated, old.TaskID, old.ID, 0)
	}
}

// endLostRun ends a run whose pane is gone, found by a reconcile, and fails
// its task with reason unless a person already settled it. It reports false
// when the task no longer exists.
func (o *Orchestrator) endLostRun(ctx context.Context, run model.Run, reason string, detail map[string]any) bool {
	task, err := o.st.GetTask(ctx, run.TaskID)
	if err != nil || task == nil {
		return false
	}
	now := time.Now().UTC()
	run.Status = model.RunEnded
	run.EndedAt = &now
	run.ExitReason = "pane_lost"
	run.LastActivityAt = now
	_ = o.st.UpdateRun(ctx, run)
	// No tailer is left to read the cost-state record Claude Code wrote as
	// it exited, so the run would keep its last live reading: the per-call
	// sum, without a cost. Count the log now, on its runner for a runner's
	// run.
	if run.AgentKind == transcript.AgentClaude {
		o.storeClaudeRecount(ctx, run, pricingProviderForTaskRun(*task, run))
	}
	if !task.Status.Terminal() {
		_ = o.st.SetTaskStatus(ctx, task.ID, model.TaskFailed, reason)
		o.notifyTask(task.ID, run.ID, task.Title, model.TaskFailed, reason)
		o.notifyWebhook(task.ID, run.ID, task.Title, model.TaskFailed, reason)
		o.reportSubtaskStatus(task.ID, run.ID, model.TaskFailed, reason)
	}
	o.timeline(ctx, task.ID, run.ID, "reconcile.pane_lost", detail)
	return true
}

// attachLiveRun brings a run a reconcile found alive under the orchestrator
// again: its status as the agent reads now, the task settled as a live
// settle would, the tailer and subscription started, a pending dialog read
// and a parked brief delivered. guard runs under o.mu at attach; false
// leaves the run alone and reports false.
func (o *Orchestrator) attachLiveRun(ctx context.Context, task *model.Task, run model.Run, agent herdr.Agent, guard func() bool) bool {
	if sid := sessionID(agent); sid != "" {
		run.AgentSessionID = sid
	}
	run.LastActivityAt = time.Now().UTC()
	agent.AgentStatus = o.statusOf(ctx, run.AgentKind, agent.PaneID, agent.AgentStatus)
	rs, ts := mapAgentStatus(agent.AgentStatus)
	run.Status = rs
	if ts == model.TaskReview && task.Status == model.TaskWaiting {
		// The background work is only known once the tailer has read the
		// transcript again; until then the task keeps waiting, and the
		// tailer settles it into review if the work is gone.
		ts = model.TaskWaiting
	}
	if ts == model.TaskReview && o.subtasksOpen(ctx, task.ID) {
		// The turn settled while the platform was down, with subtasks
		// still open: the task waits for them as a live settle would.
		ts = model.TaskWaiting
	}
	settled := ts == model.TaskReview && !task.Status.Settled()
	task.Status = ts
	task.UpdatedAt = time.Now().UTC()
	_ = o.st.UpdateRun(ctx, run)
	_ = o.st.SetTaskStatus(ctx, task.ID, ts, "")
	if settled {
		// The turn settled while the platform was down: that is a
		// transition into review, so the checks run now. A delivery
		// below that sends the task back to work cancels them again.
		go o.startReviewChecks(task.ID, o.checks.bump(task.ID, errChecksSuperseded))
	}
	if !o.attachGuarded(ctx, *task, run, agent.PaneID, guard) {
		return false
	}
	// Outcomes that arrived while the platform was down go out now.
	o.noteSubtaskParent(task.ID)
	o.setLastStatus(task.ID, run.ID, agent.AgentStatus)
	switch agent.AgentStatus {
	case "blocked":
		o.capturePending(ctx, task.ID, run.ID, agent.PaneID)
	case "idle", "done":
		// F4: a run that never received its initial prompt (restart while
		// starting, or parked on a first-run dialog answered in the
		// terminal) gets it now. attach seeded it; delivery moves the task
		// back to running.
		if !o.maybeDeliverInitial(ctx, task.ID) {
			// A question the runtime reads idle was parked in memory only.
			o.parkIfStillAsking(ctx, task.ID, run.ID)
		}
	}
	o.timeline(ctx, task.ID, run.ID, "reconcile.attached", map[string]any{"agent_status": agent.AgentStatus})
	return true
}

// runtimeLabel names the runtime a run's recorded session belongs to.
func runtimeLabel(session string) string {
	if session == config.HostSession {
		return "the built-in terminal host"
	}
	return fmt.Sprintf("herdr session %q", session)
}

// groupActiveRuns groups non-ended runs by task and orders each group oldest
// to newest by (attempt, started_at, id). The last element of a group is the
// authoritative run; the rest are stale rows left by a crash and must be
// superseded rather than reconciled independently.
func groupActiveRuns(runs []model.Run) (map[string][]model.Run, []string) {
	groups := make(map[string][]model.Run, len(runs))
	ids := make([]string, 0, len(runs))
	for _, run := range runs {
		if _, ok := groups[run.TaskID]; !ok {
			ids = append(ids, run.TaskID)
		}
		groups[run.TaskID] = append(groups[run.TaskID], run)
	}
	sort.Strings(ids)
	for _, id := range ids {
		group := groups[id]
		sort.Slice(group, func(i, j int) bool { return runOlder(group[i], group[j]) })
		groups[id] = group
	}
	return groups, ids
}

// runOlder orders runs by attempt, then started_at, then id. Attempts are
// numbered in start order under the task's start guard; started_at is
// wall-clock time and can step backwards (WSL2 does every 30 s), which would
// make reconcile supersede the live run in favour of the one it replaced.
func runOlder(a, b model.Run) bool {
	if a.Attempt != b.Attempt {
		return a.Attempt < b.Attempt
	}
	if !a.StartedAt.Equal(b.StartedAt) {
		return a.StartedAt.Before(b.StartedAt)
	}
	return a.ID < b.ID
}

// reconcileAction is how boot reconcile treats one DB-active run.
type reconcileAction uint8

const (
	// reconcileAttach reattaches the run to its live pane.
	reconcileAttach reconcileAction = iota
	// reconcileSkipStarting leaves the run to a start attempt (or an
	// attachment) owned by this process.
	reconcileSkipStarting
	// reconcilePaneLost ends a run whose pane no longer exists.
	reconcilePaneLost
)

// reconcileActionFor decides how boot reconcile treats an active run. An
// in-flight start always wins, even when the run row has no pane yet; a run
// that already attached in this process wins too (the snapshot may predate its
// workspace). A run left in `starting` by a previous process has no attempt and
// is reconciled normally, including pane_lost.
func reconcileActionFor(inFlightStart, attachedInMemory, paneLive bool) reconcileAction {
	if inFlightStart || attachedInMemory {
		return reconcileSkipStarting
	}
	if !paneLive {
		return reconcilePaneLost
	}
	return reconcileAttach
}

// startRuntimeLoops starts the event, sweep and recovery loops exactly once.
func (o *Orchestrator) startRuntimeLoops(ctx context.Context) {
	o.loopsOnce.Do(func() {
		go o.eventLoop(ctx)
		go o.sweepLoop(ctx)
		go o.recoverEndedTranscripts(ctx)
	})
}

// currentRuntimeGen reads the runtime generation. A reconcile captures it and
// checks it again before attaching: a backend switch bumps the generation, so
// the old client's reconcile cannot put a run into the new runtime.
func (o *Orchestrator) currentRuntimeGen() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.runtimeGen
}

func (o *Orchestrator) runtimeCurrent(gen uint64) bool {
	return o.currentRuntimeGen() == gen
}

// snapshotWithRetry fetches the boot snapshot until it succeeds or ctx is
// cancelled. A reconnecting herdr client can still be down when reconcile is
// called (or lose the server mid-boot); retrying is what keeps DB-active runs
// attached without requiring a process restart.
func (o *Orchestrator) snapshotWithRetry(ctx context.Context, h *herdr.Client) (*herdr.Snapshot, error) {
	backoff := reconcileRetryInitial
	for {
		attemptCtx, cancel := context.WithTimeout(ctx, reconcileSnapshotTimeout)
		snap, err := h.Snapshot(attemptCtx)
		cancel()
		if err == nil {
			return snap, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if o.isClosed() || errors.Is(err, herdr.ErrClosed) {
			return nil, err
		}
		o.log.Warn("reconcile: snapshot failed; retrying", "err", err, "backoff", backoff)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < reconcileRetryMax {
			backoff *= 2
			if backoff > reconcileRetryMax {
				backoff = reconcileRetryMax
			}
		}
	}
}

// workspaceOwnership is the set of workspaces currently owned by a live run.
// IDs are authoritative; labels are the fallback used to correct a run whose
// workspace ID never reached the database. skip holds workspaces already
// cleaned in this pass (the specific workspace of a just-failed run).
type workspaceOwnership struct {
	ids    map[string]bool
	labels map[string]bool
	skip   map[string]bool
}

// owns reports whether ws belongs to a live run or was already handled.
func (w workspaceOwnership) owns(ws herdr.Workspace) bool {
	return w.ids[ws.WorkspaceID] || w.labels[ws.Label] || w.skip[ws.WorkspaceID]
}

// own marks the workspace a run currently owns. A persisted workspace ID is
// authoritative; the label fallback is used only when the ID never reached the
// database. Marking both would protect duplicate-labelled workspaces belonging
// to older attempts and leave them behind.
func (w workspaceOwnership) own(run model.Run) {
	if run.WorkspaceID != "" {
		w.ids[run.WorkspaceID] = true
		return
	}
	w.labels[WorkspaceLabel(run.TaskID)] = true
}

// orphanTaskWorkspaces returns platform-created workspaces that no live run
// owns. The label prefix keeps a human's own herdr workspaces out of cleanup.
func orphanTaskWorkspaces(workspaces []herdr.Workspace, owned workspaceOwnership) []herdr.Workspace {
	out := make([]herdr.Workspace, 0)
	for _, ws := range workspaces {
		if !strings.HasPrefix(ws.Label, "task-") || owned.owns(ws) {
			continue
		}
		out = append(out, ws)
	}
	return out
}

// isClosed reports whether shutdown has detached the orchestrator state.
func (o *Orchestrator) isClosed() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.closed
}

// attachedRunID returns the run currently registered in memory for a task, or
// "" when the task has no live run. It lets reconcile recognise a start that
// attached after the boot snapshot was taken.
func (o *Orchestrator) attachedRunID(taskID string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ar, ok := o.active[taskID]; ok {
		return ar.run.ID
	}
	return ""
}

// mapAgentStatus converts a herdr lifecycle state into task/run state.
func mapAgentStatus(s string) (model.RunStatus, model.TaskStatus) {
	switch s {
	case "blocked":
		return model.RunNeedsInput, model.TaskNeedsInput
	case "working":
		return model.RunRunning, model.TaskRunning
	case "idle", "done":
		return model.RunRunning, model.TaskReview
	case "unknown":
		return model.RunRunning, model.TaskRunning
	default:
		return model.RunRunning, model.TaskRunning
	}
}

// agentStatusUnknownWarning is surfaced when herdr cannot classify a live agent
// (for example after a reconnect before launch_pending resolves).
// warningForStatus maps a herdr status onto the human warning surfaced by
// TaskView/DashboardRun. Known statuses have no warning.
func warningForStatus(status string) string {
	if m, ok := statusWarning(status); ok {
		return m.Text(nil)
	}
	return ""
}

// statusWarning is warningForStatus's message: false when there is none.
func statusWarning(status string) (i18n.Message, bool) {
	if status == "unknown" {
		return msgWarnStatusUnknown, true
	}
	return i18n.Message{}, false
}

// setLastStatus records the herdr status used by the warning banner. runID may
// be empty to target whichever run is currently attached for the task. Sweep
// calls it for every live pane observation so an `unknown` status reached
// without a status event still surfaces its warning.
func (o *Orchestrator) setLastStatus(taskID, runID, status string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ar, ok := o.active[taskID]; ok && (runID == "" || ar.run.ID == runID) {
		ar.lastStatus = status
	}
}

// taskWarning returns the warning for a task's live run, if any.
func (o *Orchestrator) taskWarning(taskID string) string {
	if m, ok := o.taskWarningMsg(taskID); ok {
		return m.Text(nil)
	}
	return ""
}

// taskWarningMsg is taskWarning's message: false when there is none.
func (o *Orchestrator) taskWarningMsg(taskID string) (i18n.Message, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ar, ok := o.active[taskID]; ok {
		return statusWarning(ar.lastStatus)
	}
	return i18n.Message{}, false
}

// liveWarnings is a dashboard run's advisory: taskWarning, and its message.
func (o *Orchestrator) liveWarnings(taskID string) (string, []*i18n.Msg) {
	var w warnings
	if m, ok := o.taskWarningMsg(taskID); ok {
		w.add(m, nil)
	}
	o.addGitWarnings(&w, taskID)
	return w.result()
}

func sessionID(a herdr.Agent) string {
	if a.Session == nil {
		return ""
	}
	return a.Session.Value
}

// attach registers a live run in memory, subscribes to its pane and starts the
// transcript tailer. Used by both start and reconcile.
func (o *Orchestrator) attach(ctx context.Context, task model.Task, run model.Run, paneID string) {
	o.attachGuarded(ctx, task, run, paneID, nil)
}

// attachCurrent attaches a reconcile run only while the runtime generation is
// still gen. A backend switch bumps it, so the old client's reconcile cannot
// register a pane that belongs to the runtime it left.
func (o *Orchestrator) attachCurrent(ctx context.Context, task model.Task, run model.Run, paneID string, gen uint64) bool {
	return o.attachGuarded(ctx, task, run, paneID, func() bool { return !o.runtimeSwitching && o.runtimeGen == gen })
}

// attachGuarded registers a live run unless the orchestrator is closing or
// guard rejects it. guard runs under o.mu, which lets start validate its
// attempt and the user's stop/done intent atomically with registration.
func (o *Orchestrator) attachGuarded(ctx context.Context, task model.Task, run model.Run, paneID string, guard func() bool) bool {
	runCtx, cancel := context.WithCancel(context.Background())
	ar := &activeRun{task: task, run: run, cancel: cancel}

	// F4: a run without a delivery marker and without durable user text never
	// received its initial prompt (restart while starting, or parked on a
	// first-run dialog). Seed it so the next idle/done event can submit it.
	// Store I/O happens outside o.mu; on a read error we deliberately do not
	// seed, because guessing wrong would duplicate a prompt.
	if run.PromptDeliveryID == "" && strings.TrimSpace(task.Prompt) != "" {
		hasText, err := o.st.RunHasUserText(ctx, run.ID)
		if err != nil {
			o.log.Warn("check run user text", "run", run.ID, "err", err)
		} else if initialPromptPending(run, hasText, task.Prompt) {
			ar.initialPrompt = runDeliveryPrompt(task, run)
		}
	}

	// Seed the turn counter on (re)attach. A restarted platform used to reset
	// it to zero, so the first follow-up reused source key user:1 and was
	// deduplicated against a durable message, hiding the user's row. A read
	// failure leaves the old zero-based behavior rather than blocking attach.
	if n, err := o.st.CountUserText(ctx, run.ID); err != nil {
		o.log.Warn("count run user text", "run", run.ID, "err", err)
	} else {
		ar.turnID = int64(n)
	}

	o.mu.Lock()
	if o.closed || (guard != nil && !guard()) {
		o.mu.Unlock()
		cancel()
		return false
	}
	var replacedPane string
	if old, ok := o.active[task.ID]; ok {
		if old.cancel != nil {
			old.cancel()
		}
		if old.run.PaneID != "" && old.run.PaneID != paneID {
			delete(o.byPane, old.run.PaneID)
			replacedPane = old.run.PaneID
		}
	}
	o.active[task.ID] = ar
	if paneID != "" {
		o.byPane[paneID] = task.ID
	}
	o.mu.Unlock()
	if replacedPane != "" {
		// A replaced attachment must not leave its old subscribe behind.
		o.unsubscribePane(replacedPane)
	}

	if err := o.subscribePane(runCtx, task.ID, run.ID, paneID); err != nil {
		o.log.Warn("subscribe pane", "pane", paneID, "err", err)
	}
	go o.tailTranscript(runCtx, ar)
	return true
}

// eventLoop consumes runtime notifications until the process stops. It
// reattaches when Settings switches backends: o.runtimeKick wakes it, and the
// old client's closed stream is ignored once o.h no longer points at it.
func (o *Orchestrator) eventLoop(ctx context.Context) {
	for {
		h := o.local()
		if h == nil {
			select {
			case <-ctx.Done():
				return
			case <-o.runtimeKick:
				continue
			}
		}
		stream := h.Events()
	read:
		for {
			select {
			case <-ctx.Done():
				return
			case <-o.runtimeKick:
				if o.local() != h {
					break read
				}
			case ev, ok := <-stream:
				if !ok {
					if o.local() != h {
						// The switch closed this client; the next loop
						// attaches to the new one.
						break read
					}
					o.onEventStreamClosed(ctx)
					select {
					case <-ctx.Done():
						return
					case <-o.runtimeKick:
						break read
					}
				}
				if ev.Event != paneStatusEvent {
					continue
				}
				var d herdr.AgentStatusEvent
				if err := json.Unmarshal(ev.Data, &d); err != nil {
					o.log.Warn("decode status event", "err", err)
					continue
				}
				if o.bridgeSession(d.PaneID) != nil {
					// Its session reports for it.
					continue
				}
				o.onAgentStatus(ctx, d)
			}
		}
	}
}

func (o *Orchestrator) onAgentStatus(ctx context.Context, d herdr.AgentStatusEvent) {
	o.applyAgentStatus(ctx, d, nil)
}

// onAgentStatusSince is onAgentStatus for a status read when the run's
// statusSeq was seq. It is dropped when another observation arrived since:
// that one is newer, and a stale "working" replayed after it would put a
// settled task back to running with nothing left to settle it again.
func (o *Orchestrator) onAgentStatusSince(ctx context.Context, d herdr.AgentStatusEvent, seq uint64) {
	o.applyAgentStatus(ctx, d, &seq)
}

func (o *Orchestrator) applyAgentStatus(ctx context.Context, d herdr.AgentStatusEvent, since *uint64) {
	o.mu.Lock()
	taskID, ok := o.byPane[d.PaneID]
	if !ok {
		o.mu.Unlock()
		return
	}
	ar, ok := o.active[taskID]
	if !ok {
		o.mu.Unlock()
		return
	}
	if since != nil && ar.statusSeq != *since {
		o.mu.Unlock()
		return
	}
	ar.statusSeq++
	taken := ar.statusSeq
	ar.lastStatus = d.AgentStatus
	if d.AgentStatus == "blocked" {
		// herdr sees the dialog now; its own path takes over.
		ar.unreported = false
	}
	if ar.answering {
		// Answering pages through the dialog, and herdr can report the
		// agent idle for a moment between pages. The answer flow reads the
		// screen and settles the task itself.
		ev := d
		ar.deferredStatus = &ev
		o.mu.Unlock()
		return
	}
	if ar.recoveringTurn != 0 && (d.AgentStatus == "idle" || d.AgentStatus == "done") {
		// A stalled prompt is still being sent and the agent reads idle while
		// it waits in the input box. Settling now would show review for a task
		// that never started; the recovery settles the turn when it ends.
		o.mu.Unlock()
		return
	}
	if ar.holdsSettle() && (d.AgentStatus == "idle" || d.AgentStatus == "done") {
		// An answered startup dialog left the agent idle before it took
		// the initial prompt. afterDialog watches the screen and replays
		// the status once the prompt went through or the watch gave up.
		o.mu.Unlock()
		return
	}
	target := ar.run.AgentName
	if target == "" {
		target = ar.run.PaneID
	}
	prev := ar.task.Status
	runID, kind := ar.run.ID, ar.run.AgentKind
	o.mu.Unlock()

	if status := o.statusOf(ctx, kind, target, d.AgentStatus); status != d.AgentStatus {
		d.AgentStatus = status
		o.mu.Lock()
		cur, ok := o.active[taskID]
		if !ok || cur.run.ID != runID || cur.statusSeq != taken {
			// A newer observation came in while the screen was read.
			o.mu.Unlock()
			return
		}
		cur.lastStatus = status
		o.mu.Unlock()
	}

	// idle/done is the signal that a blocked first-run dialog was answered (via
	// Approve, raw keys or the terminal). Confirm the dialog really closed
	// before settling the turn, then deliver the parked initial prompt instead
	// of claiming review.
	if d.AgentStatus == "idle" || d.AgentStatus == "done" {
		if status, err := o.agentStatus(ctx, target); err == nil && status == "blocked" {
			o.timeline(ctx, taskID, runID, "agent.status_ignored", map[string]any{
				"herdr": d.AgentStatus, "reason": "agent is still blocked",
			})
			o.parkNeedsInput(ctx, taskID, runID, d.PaneID)
			return
		}
		if o.hasPendingInitial(taskID) {
			// A start attempt has not returned yet; it owns the initial prompt
			// and will submit it as part of StartTask. Retry shortly as well:
			// the attempt's own post-blocked status check may already have run
			// before this event arrived, and no second idle event is guaranteed.
			if o.startingFor(taskID) {
				time.AfterFunc(time.Second, func() {
					o.maybeDeliverInitial(context.Background(), taskID)
				})
				return
			}
			if o.maybeDeliverInitial(ctx, taskID) {
				o.timeline(ctx, taskID, runID, "agent.initial_prompt", map[string]any{"herdr": d.AgentStatus})
			}
			// If delivery did not happen (agent busy or a status read failed)
			// leave the task as-is: the next idle event retries rather than
			// marking an undelivered prompt as review.
			return
		}
		// herdr reads an unreported question idle both before and after it
		// is answered, so only the screen tells whether it is still up.
		if o.unreportedFor(taskID) && o.stillUnreported(ctx, taskID, runID, target) {
			return
		}
		// A question or approval the runtime has no rule for reads idle too,
		// also as the next one after an answer: the turn is not over. The
		// wait for the prompt can have settled it to review just before.
		if prev != model.TaskStarting {
			if parked, stale := o.parkIfAsking(ctx, taskID, runID, target, taken); parked || stale {
				return
			}
		}
		// A Codex prompt whose Enter a redraw swallowed reads idle with its
		// text still in the input box. Its delivery presses Enter and
		// settles the turn; review now would be for a turn never started.
		if o.codexPromptWaiting(ctx, taskID, runID, target) {
			return
		}
	}

	// A subagent's request stays up while the main agent works.
	if d.AgentStatus == "working" && o.subagentHolds(ctx, taskID, runID, target) {
		return
	}

	if (d.AgentStatus == "idle" || d.AgentStatus == "done" || d.AgentStatus == "working") && prev == model.TaskNeedsInput {
		// A dialog was answered outside Delta Agent (keys or the terminal).
		// The agent may ask its next startup question unreported, or hold
		// a prompt typed before it started: then its turn has not begun.
		// Working is no proof either: the agent sets up behind a startup
		// dialog, and the idle after that must not settle a brief it lost.
		o.clearPending(taskID)
		if o.watchAfterDialog(taskID) {
			return
		}
	}

	rs, ts := mapAgentStatus(d.AgentStatus)
	if o.beforeStatusTransition != nil {
		o.beforeStatusTransition(taskID, d)
	}
	// The seq taken in above and this transition are not one critical
	// section, and the herdr reads between them can take a while. An
	// observation taken in meanwhile, live or replayed, is newer: this one
	// must not land after it. A newer one that a hold kept from transitioning
	// is settled by that hold (the answer flow, the stalled-prompt recovery,
	// afterDialog's replay, the initial-prompt delivery or the unreported
	// dialog), so dropping this one loses no turn end.
	if err := o.transitionAtStatusSeq(taskID, ts, rs, taken); err != nil {
		o.log.Debug("status transition ignored", "task", taskID, "status", d.AgentStatus, "err", err)
		return
	}
	if ts != prev {
		o.timeline(ctx, taskID, runID, "agent.status", map[string]any{
			"from": string(prev), "to": string(ts), "herdr": d.AgentStatus,
		})
	}
	switch d.AgentStatus {
	case "blocked":
		o.capturePending(ctx, taskID, runID, d.PaneID)
	case "idle", "done":
		o.clearPending(taskID)
	}
}

// parkNeedsInput records a live approval dialog. It handles both blocked events
// and late idle/done events that race with one.
func (o *Orchestrator) parkNeedsInput(ctx context.Context, taskID, runID, paneID string) {
	if err := o.transition(taskID, model.TaskNeedsInput, model.RunNeedsInput, ""); err != nil {
		o.log.Debug("status transition ignored", "task", taskID, "status", "blocked", "err", err)
	}
	o.capturePending(ctx, taskID, runID, paneID)
}

// capturePending reads the dialog off the pane and publishes the needs-input
// notification so the dashboard can show it immediately. A failed read keeps
// the previously cached dialog. The blocked event can arrive while the agent
// is still drawing, so a screen without recognisable options is read again
// shortly after.
func (o *Orchestrator) capturePending(ctx context.Context, taskID, runID, target string) {
	if o.refreshDialog(ctx, taskID, runID, target, true) {
		return
	}
	go func() {
		for _, wait := range []time.Duration{600 * time.Millisecond, 1500 * time.Millisecond} {
			time.Sleep(wait)
			if o.isClosed() {
				return
			}
			rctx, cancel := context.WithTimeout(context.Background(), dialogReadTimeout)
			ok := o.refreshDialog(rctx, taskID, runID, target, false)
			cancel()
			if ok {
				return
			}
		}
	}()
}

// refreshDialog re-reads the dialog of a blocked run and updates the cache.
// It publishes needs-input when the dialog changed, or always when force is
// set. It reports whether options were recognised; it does nothing while the
// run is not blocked or an answer is being sent.
func (o *Orchestrator) refreshDialog(ctx context.Context, taskID, runID, target string, force bool) bool {
	o.mu.Lock()
	cur, ok := o.active[taskID]
	if !ok || (runID != "" && cur.run.ID != runID) {
		o.mu.Unlock()
		return true
	}
	if !force && (cur.answering || cur.lastStatus != "blocked") {
		o.mu.Unlock()
		return true
	}
	kind := cur.run.AgentKind
	prevID := ""
	if cur.dialog != nil {
		prevID = cur.dialog.ID
	}
	o.mu.Unlock()

	d, text, err := o.readDialog(ctx, liveAgent{target: target, kind: kind})
	if err == nil {
		o.setPending(taskID, runID, text, d)
	}
	nextID := ""
	if d != nil {
		nextID = d.ID
	}
	if force || nextID != prevID {
		o.publish(events.TaskNeedsInput, taskID, runID, 0)
	}
	return err == nil && d != nil
}

// readPending reads the dialog of a pane outside an active-run context. Read
// errors yield an empty result.
func (o *Orchestrator) readPending(ctx context.Context, target, kind string) (string, *model.Dialog) {
	d, text, err := o.readDialog(ctx, liveAgent{target: target, kind: kind})
	if err != nil {
		return "", nil
	}
	return text, d
}

// onEventStreamClosed handles a closed Events channel. With the reconnecting
// client this happens only when the client is explicitly closed, so during
// shutdown it is expected and quiet. A close while serving means the event
// stream died unexpectedly: log it and publish herdr.status. Active runs are
// deliberately left alone; the sweep/reconnect path reconciles real state
// instead of turning a transport hiccup into permanent failures.
func (o *Orchestrator) onEventStreamClosed(ctx context.Context) {
	if ctx.Err() != nil || o.isClosed() {
		o.log.Debug("herdr event stream closed")
		return
	}
	o.mu.Lock()
	active := len(o.active)
	o.mu.Unlock()
	o.log.Warn("herdr event stream closed; sweep will reconcile active runs", "active_runs", active)
	o.publish(events.HerdrStatus, "", "", 0)
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
