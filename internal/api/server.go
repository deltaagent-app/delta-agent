// Package api exposes the orchestrator over HTTP and serves the embedded SPA.
package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"deltaagent.app/delta-agent/internal/bugreport"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
	"deltaagent.app/delta-agent/internal/worktree"
)

//go:embed all:dist
var distFS embed.FS

// Options configures the optional Phase 4 HTTP features. The zero value
// disables authentication and adds no extra allowed origins or hosts; the
// origin and host guards themselves always apply to API requests.
type Options struct {
	// Token enables single-token authentication when non-empty.
	Token string
	// TokenSHA256 enables it from the token's hex SHA-256 instead, so the
	// server never holds the plaintext. Token wins when both are set.
	TokenSHA256 string
	// AllowedOrigins lists extra origins accepted on mutating requests.
	AllowedOrigins []string
	// AllowedHosts lists extra request hosts accepted by the API. Entries may
	// be a bare host or host:port; the port is ignored. Loopback names and the
	// concrete host part of Addr are always accepted.
	AllowedHosts []string
	// Addr is the configured listen address. Its concrete host (for example
	// "machine.tailnet:8789") is implicitly allowed; wildcard binds such as
	// 0.0.0.0 and :: contribute nothing.
	Addr string
	// PublicURL is [server] public_url: its host is an allowed host and its
	// origin an allowed origin.
	PublicURL string
	// Limits overrides the plan-usage collector. serve passes the one it
	// also gives the orchestrator's queue, so both share one provider cache.
	// Tests point it at a temporary home so they never read the developer's
	// agent credentials.
	Limits *limits.Collector
	// UI overrides the files the SPA is served from, rooted at the folder
	// that holds index.html. Nil serves the embedded build in dist. Tests
	// pass a small fixture so they do not depend on `make web` having run.
	UI fs.FS
	// Checks runs the system checks `delta-agent doctor` prints, for Settings ›
	// Health. Nil serves an empty report marked unavailable.
	Checks health.Runner
	// Environment describes the installation for Report a problem: the
	// versions of Delta Agent, the runtime and each agent CLI. Nil reports
	// Delta Agent's own version and the system only.
	Environment func(context.Context) bugreport.Environment
}

// Server wires HTTP handlers to the orchestrator.
type Server struct {
	orch    *orchestrator.Orchestrator
	log     *slog.Logger
	version string
	started time.Time
	mux     *http.ServeMux

	// tokenHash is the SHA-256 of the operator's token; nil disables auth.
	// Read it through operatorHash.
	tokenHash      atomic.Pointer[[]byte]
	allowedOrigins []string
	// publicHTTPSHost is public_url's host:port when it is an https:// URL:
	// a browser that reached that name did so over HTTPS, whatever a proxy
	// in front says.
	publicHTTPSHost string
	allowedHosts    map[string]bool
	counters        httpCounters
	limits          *limits.Collector
	ui              fs.FS
	// health runs Options.Checks and keeps the last report; nil without them.
	health *healthChecks
	// environment is Options.Environment.
	environment func(context.Context) bugreport.Environment
	// signIns slows password guessing on POST /api/auth/login.
	signIns *signInLimiter
	// signInStarts bounds how fast one client starts passkey or single
	// sign-on ceremonies (POST /api/auth/passkey/options, /api/auth/oidc/start).
	signInStarts *signInStartLimiter
	// tokenGuesses bounds the wrong operator tokens one client may present,
	// on POST /api/auth/session and as a header or cookie on any request.
	tokenGuesses *tokenGuessLimiter

	// sseID is a strictly monotonic counter shared by every stream on this
	// server. It gives reconnecting clients a cursor for resync detection
	// without requiring the bus to keep a replayable log.
	sseID atomic.Uint64

	// streamsDone closes when the HTTP server starts shutting down, ending
	// every open event stream. http.Server.Shutdown does not cancel request
	// contexts, so without it one open browser tab would hold shutdown for
	// its whole grace period.
	streamsDone      chan struct{}
	closeStreamsOnce sync.Once
}

// New builds the API server with Phase 3 defaults (no authentication).
func New(o *orchestrator.Orchestrator, log *slog.Logger, version string) *Server {
	return NewWithOptions(o, log, version, Options{})
}

// NewWithOptions builds the API server with optional auth and trusted hosts/origins.
func NewWithOptions(o *orchestrator.Orchestrator, log *slog.Logger, version string, opts Options) *Server {
	if log == nil {
		log = slog.Default()
	}
	limitsCollector := opts.Limits
	if limitsCollector == nil {
		limitsCollector = NewLimitsCollector(o, version)
	}
	s := &Server{
		orch:            o,
		log:             log,
		version:         version,
		started:         time.Now(),
		mux:             http.NewServeMux(),
		allowedOrigins:  publicOrigins(opts.AllowedOrigins, opts.PublicURL),
		publicHTTPSHost: publicHTTPSHost(opts.PublicURL),
		allowedHosts:    allowedHostSet(publicHosts(opts.AllowedHosts, opts.PublicURL), opts.Addr),
		limits:          limitsCollector,
		ui:              opts.UI,
		signIns:         newSignInLimiter(),
		signInStarts:    newSignInStartLimiter(),
		tokenGuesses:    newTokenGuessLimiter(),
		streamsDone:     make(chan struct{}),
	}
	s.environment = opts.Environment
	s.setOperatorHash(operatorTokenHash(opts.Token, opts.TokenSHA256))
	if opts.Checks != nil {
		s.health = &healthChecks{run: opts.Checks, host: s.runtimeHost, hostPoll: healthHostPoll, finished: func() {
			if s.orch != nil {
				s.orch.PublishHealth()
			}
		}}
	}
	s.routes()
	return s
}

// CloseStreams ends every open event stream and refuses new ones. Register
// it with http.Server.RegisterOnShutdown: Shutdown waits for active requests
// but never cancels them, and a stream only ends when its client leaves.
// Other requests keep their context and drain as usual. Safe to call more
// than once.
func (s *Server) CloseStreams() {
	s.closeStreamsOnce.Do(func() {
		if s.streamsDone != nil {
			close(s.streamsDone)
		}
	})
}

// Handler returns the middleware-wrapped router.
func (s *Server) Handler() http.Handler { return s.logging(s.guard(s.mux)) }

func (s *Server) routes() {
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/openapi.json", s.handleOpenAPI)
	s.mux.HandleFunc("GET /api/docs", s.handleOpenAPIDocs)
	s.mux.HandleFunc("GET /api/health/checks", s.handleHealthChecks)
	s.mux.HandleFunc("POST /api/health/fix", s.handleHealthFix)
	s.mux.HandleFunc("GET /api/health/diagnostics", s.handleHealthDiagnostics)
	s.mux.HandleFunc("GET /api/support/report", s.handleSupportReport)
	s.mux.HandleFunc("GET /api/support/bundle", s.handleSupportBundle)
	s.mux.HandleFunc("GET /api/metrics", s.handleMetrics)
	s.mux.HandleFunc("POST /api/auth/session", s.handleAuthSession)
	s.mux.HandleFunc("GET /api/auth/status", s.handleAuthStatus)
	s.mux.HandleFunc("POST /api/auth/login", s.handleAuthLogin)
	s.mux.HandleFunc("POST /api/auth/logout", s.handleAuthLogout)
	s.mux.HandleFunc("POST /api/auth/passkey/options", s.handleAuthPasskeyOptions)
	s.mux.HandleFunc("POST /api/auth/passkey", s.handleAuthPasskey)
	s.mux.HandleFunc("POST /api/auth/oidc/start", s.handleAuthOIDCStart)
	s.mux.HandleFunc("GET /api/auth/oidc/callback", s.handleAuthOIDCCallback)
	s.mux.HandleFunc("POST /api/admin/operator-token", s.handleNewOperatorToken)
	s.mux.HandleFunc("GET /api/admin/sign-in", s.handleGetSignInSettings)
	s.mux.HandleFunc("PATCH /api/admin/sign-in", s.handleUpdateSignInSettings)
	s.mux.HandleFunc("PUT /api/admin/sign-in/oidc-secret", s.handleSetOIDCSecret)
	s.mux.HandleFunc("DELETE /api/admin/sign-in/oidc-secret", s.handleDeleteOIDCSecret)
	s.mux.HandleFunc("POST /api/admin/sign-in/oidc-check", s.handleCheckOIDC)
	s.mux.HandleFunc("GET /api/admin/voice", s.handleGetVoiceSettings)
	s.mux.HandleFunc("PATCH /api/admin/voice", s.handleUpdateVoiceSettings)
	s.mux.HandleFunc("PUT /api/admin/voice/key", s.handleSetVoiceKey)
	s.mux.HandleFunc("DELETE /api/admin/voice/key", s.handleDeleteVoiceKey)
	s.mux.HandleFunc("POST /api/admin/voice/test", s.handleTestVoice)
	s.mux.HandleFunc("GET /api/users", s.handleListUsers)
	s.mux.HandleFunc("POST /api/users", s.handleCreateUser)
	s.mux.HandleFunc("GET /api/users/directory", s.handleUserDirectory)
	s.mux.HandleFunc("PATCH /api/users/{id}", s.handleUpdateUser)
	s.mux.HandleFunc("DELETE /api/users/{id}", s.handleDeleteUser)
	s.mux.HandleFunc("GET /api/thread-agents", s.handleListThreadAgents)
	s.mux.HandleFunc("POST /api/thread-agents", s.handleCreateThreadAgent)
	s.mux.HandleFunc("PATCH /api/thread-agents/builtin", s.handleUpdateBuiltinAgent)
	s.mux.HandleFunc("GET /api/thread-agents/{agent}/choices", s.handleThreadAgentChoices)
	s.mux.HandleFunc("PATCH /api/thread-agents/{agent}", s.handleUpdateThreadAgent)
	s.mux.HandleFunc("DELETE /api/thread-agents/{agent}", s.handleDeleteThreadAgent)
	s.mux.HandleFunc("PUT /api/thread-agents/{agent}/level", s.handleSetThreadAgentLevel)
	s.mux.HandleFunc("PUT /api/thread-agents/{agent}/pause", s.handlePauseThreadAgent)
	s.mux.HandleFunc("GET /api/thread-agents/{agent}/activity", s.handleThreadAgentActivity)
	s.mux.HandleFunc("POST /api/thread-agents/links-notice/dismiss", s.handleDismissThreadAgentNotice)
	s.mux.HandleFunc("GET /api/thread-agents/{agent}/notes", s.handleListAgentNotes)
	s.mux.HandleFunc("PATCH /api/thread-agents/{agent}/notes", s.handleSwitchAgentNotes)
	s.mux.HandleFunc("DELETE /api/thread-agents/{agent}/notes", s.handleDeleteAgentNotes)
	s.mux.HandleFunc("PATCH /api/thread-agents/{agent}/notes/{note}", s.handleUpdateAgentNote)
	s.mux.HandleFunc("DELETE /api/thread-agents/{agent}/notes/{note}", s.handleDeleteAgentNote)
	s.mux.HandleFunc("GET /api/thread-agent-setups/{project}", s.handleGetThreadAgentSetup)
	s.mux.HandleFunc("PATCH /api/thread-agent-setups/{project}", s.handleUpdateThreadAgentSetup)
	s.mux.HandleFunc("DELETE /api/thread-agent-setups/{project}", s.handleDeleteThreadAgentSetup)
	s.mux.HandleFunc("POST /api/thread-agent-setups/{project}/job", s.handleStartThreadAgentSetup)
	s.mux.HandleFunc("PUT /api/thread-agent-setups/{project}/job", s.handleStopThreadAgentSetup)
	s.mux.HandleFunc("POST /api/thread-agent-setups/{project}/approve", s.handleApproveThreadAgentSetup)
	s.mux.HandleFunc("GET /api/thread-agent-groups", s.handleListThreadAgentGroups)
	s.mux.HandleFunc("POST /api/thread-agent-groups", s.handleCreateThreadAgentGroup)
	s.mux.HandleFunc("PATCH /api/thread-agent-groups/{group}", s.handleUpdateThreadAgentGroup)
	s.mux.HandleFunc("DELETE /api/thread-agent-groups/{group}", s.handleDeleteThreadAgentGroup)
	s.mux.HandleFunc("GET /api/threads", s.handleListThreads)
	s.mux.HandleFunc("POST /api/threads", s.handleCreateThread)
	s.mux.HandleFunc("GET /api/threads/{id}", s.handleGetThread)
	s.mux.HandleFunc("PATCH /api/threads/{id}", s.handleUpdateThread)
	s.mux.HandleFunc("DELETE /api/threads/{id}", s.handleDeleteThread)
	s.mux.HandleFunc("POST /api/threads/{id}/handled", s.handleHandleThread)
	s.mux.HandleFunc("POST /api/threads/{id}/read", s.handleReadThread)
	s.mux.HandleFunc("POST /api/threads/{id}/unread", s.handleUnreadThread)
	s.mux.HandleFunc("POST /api/threads/{id}/messages", s.handleStartThreadTurn)
	s.mux.HandleFunc("PUT /api/threads/{id}/turns/{turn}", s.handleStopThreadTurn)
	s.mux.HandleFunc("POST /api/threads/{id}/actions/{action}", s.handleDecideAgentAction)
	s.mux.HandleFunc("POST /api/threads/{id}/actions/{action}/undo", s.handleUndoAgentAction)
	s.mux.HandleFunc("PUT /api/threads/{id}/plans/{plan}", s.handleEditThreadPlan)
	s.mux.HandleFunc("DELETE /api/threads/{id}/plans/{plan}", s.handleDiscardThreadPlan)
	s.mux.HandleFunc("POST /api/threads/{id}/plans/{plan}/approve", s.handleApproveThreadPlan)
	s.mux.HandleFunc("POST /api/threads/{id}/plans/{plan}/starts", s.handleSetThreadPlanStarts)
	// The one route a running turn's own credential opens (turnToolsRequest).
	s.mux.HandleFunc("POST /api/agent-turn/mcp", s.handleTurnTools)
	s.mux.HandleFunc("GET /api/agent-turn/mcp", s.handleTurnTools)
	s.mux.HandleFunc("POST /api/threads/{id}/proposals", s.handleFileThreadProposals)
	s.mux.HandleFunc("GET /api/threads/{id}/files", s.handleListThreadFiles)
	s.mux.HandleFunc("POST /api/threads/{id}/files", s.handleUploadThreadFile)
	s.mux.HandleFunc("GET /api/threads/{id}/files/{file}", s.handleGetThreadFile)
	s.mux.HandleFunc("DELETE /api/threads/{id}/files/{file}", s.handleDeleteThreadFile)
	s.mux.HandleFunc("GET /api/threads/{id}/proposals", s.handleListThreadProposals)
	s.mux.HandleFunc("PUT /api/threads/{id}/sources", s.handleSetThreadSources)
	s.mux.HandleFunc("GET /api/threads/{id}/reports", s.handleListThreadReports)
	s.mux.HandleFunc("POST /api/threads/{id}/reports", s.handleCreateThreadReport)
	s.mux.HandleFunc("GET /api/threads/{id}/reports/{report}", s.handleGetThreadReport)
	s.mux.HandleFunc("DELETE /api/threads/{id}/reports/{report}", s.handleDeleteThreadReport)
	s.mux.HandleFunc("POST /api/threads/{id}/reports/{report}/job", s.handleStartThreadReportJob)
	s.mux.HandleFunc("PUT /api/threads/{id}/reports/{report}/job", s.handleStopThreadReportJob)
	s.mux.HandleFunc("POST /api/threads/{id}/reports/{report}/revisions", s.handleReviseThreadReport)
	s.mux.HandleFunc("GET /api/threads/schedules", s.handleListAgentSchedules)
	s.mux.HandleFunc("GET /api/threads/{id}/schedules", s.handleListAgentSchedules)
	s.mux.HandleFunc("POST /api/threads/{id}/schedules", s.handleCreateAgentSchedule)
	s.mux.HandleFunc("PATCH /api/threads/{id}/schedules/{schedule}", s.handleUpdateAgentSchedule)
	s.mux.HandleFunc("DELETE /api/threads/{id}/schedules/{schedule}", s.handleDeleteAgentSchedule)
	s.mux.HandleFunc("POST /api/threads/{id}/schedules/{schedule}/run", s.handleRunAgentSchedule)
	s.mux.HandleFunc("GET /api/voice", s.handleVoiceStatus)
	s.mux.HandleFunc("POST /api/voice/transcriptions", s.handleTranscribe)
	s.mux.HandleFunc("GET /api/me", s.handleGetMe)
	s.mux.HandleFunc("PATCH /api/me", s.handleUpdateMe)
	s.mux.HandleFunc("POST /api/me/password", s.handleChangeMyPassword)
	s.mux.HandleFunc("GET /api/me/sessions", s.handleListMySessions)
	s.mux.HandleFunc("POST /api/me/sessions/sign-out-others", s.handleEndOtherSessions)
	s.mux.HandleFunc("DELETE /api/me/sessions/{id}", s.handleEndMySession)
	s.mux.HandleFunc("GET /api/me/tokens", s.handleListMyTokens)
	s.mux.HandleFunc("POST /api/me/tokens", s.handleCreateMyToken)
	s.mux.HandleFunc("DELETE /api/me/tokens/{id}", s.handleRevokeMyToken)
	s.mux.HandleFunc("GET /api/me/passkeys", s.handleListMyPasskeys)
	s.mux.HandleFunc("POST /api/me/passkeys/options", s.handleMyPasskeyOptions)
	s.mux.HandleFunc("POST /api/me/passkeys", s.handleAddMyPasskey)
	s.mux.HandleFunc("PATCH /api/me/passkeys/{id}", s.handleRenameMyPasskey)
	s.mux.HandleFunc("DELETE /api/me/passkeys/{id}", s.handleDeleteMyPasskey)
	s.mux.HandleFunc("GET /api/me/identities", s.handleListMyIdentities)
	s.mux.HandleFunc("POST /api/me/identities/oidc", s.handleLinkMyIdentity)
	s.mux.HandleFunc("DELETE /api/me/identities/{id}", s.handleUnlinkMyIdentity)
	s.mux.HandleFunc("GET /api/me/secrets", s.handleListMySecrets)
	s.mux.HandleFunc("POST /api/me/secrets", s.handleCreateMySecret)
	s.mux.HandleFunc("PATCH /api/me/secrets/{id}", s.handleUpdateMySecret)
	s.mux.HandleFunc("DELETE /api/me/secrets/{id}", s.handleDeleteMySecret)
	s.mux.HandleFunc("POST /api/me/secrets-key/unlock", s.handleUnlockMySecretsKey)
	s.mux.HandleFunc("POST /api/me/secrets-key/passkey/options", s.handleSecretsKeyPasskeyOptions)
	s.mux.HandleFunc("POST /api/me/secrets-key/passkey", s.handleSecretsKeyPasskey)
	s.mux.HandleFunc("GET /api/me/notifications", s.handleMyNotifications)
	s.mux.HandleFunc("PATCH /api/me/notifications", s.handleUpdateMyNotifications)
	s.mux.HandleFunc("GET /api/me/model-preferences", s.handleModelPreferences)
	s.mux.HandleFunc("PUT /api/me/model-preferences", s.handleSetModelPreferences)
	s.mux.HandleFunc("GET /api/me/model-preferences/effective", s.handleEffectiveModelPreferences)
	s.mux.HandleFunc("GET /api/waiting", s.handleWaiting)
	s.mux.HandleFunc("POST /api/admin/backup", s.handleAdminBackup)
	s.mux.HandleFunc("GET /api/admin/backups", s.handleAdminBackups)
	s.mux.HandleFunc("GET /api/admin/backups/{name}", s.handleAdminBackupDownload)
	s.mux.HandleFunc("DELETE /api/admin/backups/{name}", s.handleAdminBackupDelete)
	s.mux.HandleFunc("GET /api/admin/export", s.handleAdminExport)
	s.mux.HandleFunc("GET /api/dashboard", s.handleDashboard)
	s.mux.HandleFunc("GET /api/limits", s.handleLimits)
	s.mux.HandleFunc("POST /api/limits/reset", s.handleRedeemLimitReset)

	s.mux.HandleFunc("GET /api/projects", s.handleListProjects)
	s.mux.HandleFunc("POST /api/projects", s.handleCreateProject)
	s.mux.HandleFunc("POST /api/projects/clone", s.handleStartClone)
	s.mux.HandleFunc("GET /api/projects/clone/options", s.handleCloneOptions)
	s.mux.HandleFunc("GET /api/projects/clone/jobs/{id}", s.handleGetCloneJob)
	s.mux.HandleFunc("DELETE /api/projects/clone/jobs/{id}", s.handleCancelCloneJob)
	s.mux.HandleFunc("POST /api/projects/sample", s.handleCreateSampleProject)
	s.mux.HandleFunc("GET /api/projects/places", s.handleProjectPlaces)
	s.mux.HandleFunc("GET /api/projects/insights", s.handleCrossProjectInsights)
	s.mux.HandleFunc("GET /api/projects/{id}", s.handleGetProject)
	s.mux.HandleFunc("PATCH /api/projects/{id}", s.handleUpdateProject)
	s.mux.HandleFunc("DELETE /api/projects/{id}", s.handleDeleteProject)
	s.mux.HandleFunc("DELETE /api/projects/{id}/sample", s.handleDeleteSampleProject)
	s.mux.HandleFunc("GET /api/projects/{id}/importable", s.handleImportable)
	s.mux.HandleFunc("POST /api/projects/{id}/import", s.handleImportInto)
	s.mux.HandleFunc("GET /api/projects/{id}/tree", s.handleProjectTree)
	s.mux.HandleFunc("GET /api/projects/{id}/file", s.handleProjectFile)
	s.mux.HandleFunc("GET /api/projects/{id}/git-status", s.handleProjectGitStatus)
	s.mux.HandleFunc("GET /api/projects/{id}/checkout", s.handleProjectCheckout)
	s.mux.HandleFunc("POST /api/projects/{id}/checkout", s.handleSwitchProjectBranch)
	s.mux.HandleFunc("POST /api/projects/{id}/pull", s.handlePullProjectBranch)
	s.mux.HandleFunc("POST /api/projects/{id}/fetch", s.handleFetchProjectBranch)
	s.mux.HandleFunc("GET /api/projects/{id}/insights", s.handleProjectInsights)
	s.mux.HandleFunc("GET /api/projects/{id}/cost-policy", s.handleProjectCostStatus)
	s.mux.HandleFunc("PUT /api/projects/{id}/cost-policy", s.handleSetProjectCostPolicy)
	s.mux.HandleFunc("GET /api/projects/{id}/sandbox", s.handleProjectSandbox)
	s.mux.HandleFunc("PUT /api/projects/{id}/sandbox", s.handleSetProjectSandbox)
	s.mux.HandleFunc("PUT /api/projects/{id}/sandbox/personal", s.handleSetProjectSandboxPersonal)
	s.mux.HandleFunc("GET /api/projects/{id}/sandbox/move", s.handlePreviewSandboxMove)
	s.mux.HandleFunc("POST /api/projects/{id}/sandbox/move", s.handleSandboxMove)
	s.mux.HandleFunc("GET /api/projects/{id}/sandbox/moves", s.handleSandboxMoves)
	s.mux.HandleFunc("GET /api/projects/{id}/container-image", s.handleProjectContainerImage)
	s.mux.HandleFunc("GET /api/projects/{id}/merged-tasks", s.handleMergedTasks)
	s.mux.HandleFunc("GET /api/spend-policy", s.handleSpendStatus)
	s.mux.HandleFunc("PUT /api/spend-policy", s.handleSetSpendPolicy)
	s.mux.HandleFunc("GET /api/fs", s.handleFS)

	s.mux.HandleFunc("GET /api/tasks", s.handleListTasks)
	s.mux.HandleFunc("POST /api/tasks", s.handleCreateTask)
	s.mux.HandleFunc("GET /api/tasks/counts", s.handleTaskCounts)
	s.mux.HandleFunc("GET /api/tasks/titles", s.handleTaskTitles)
	s.mux.HandleFunc("GET /api/tasks/{id}", s.handleGetTask)
	s.mux.HandleFunc("PATCH /api/tasks/{id}", s.handleEditTask)
	s.mux.HandleFunc("DELETE /api/tasks/{id}", s.handleDeleteTask)
	s.mux.HandleFunc("POST /api/tasks/{id}/start", s.handleStart)
	s.mux.HandleFunc("POST /api/tasks/{id}/stop", s.handleStop)
	s.mux.HandleFunc("POST /api/tasks/{id}/retry", s.handleRetry)
	s.mux.HandleFunc("GET /api/tasks/{id}/switch-options", s.handleSwitchOptions)
	s.mux.HandleFunc("POST /api/tasks/{id}/switch", s.handleSwitchTask)
	s.mux.HandleFunc("POST /api/tasks/{id}/move", s.handleMoveTask)
	s.mux.HandleFunc("POST /api/tasks/{id}/done", s.handleDone)
	s.mux.HandleFunc("GET /api/tasks/{id}/conversation", s.handleConversation)
	s.mux.HandleFunc("POST /api/tasks/{id}/messages", s.handleMessage)
	s.mux.HandleFunc("POST /api/tasks/{id}/answer", s.handleAnswer)
	s.mux.HandleFunc("POST /api/tasks/{id}/keys", s.handleKeys)
	s.mux.HandleFunc("GET /api/tasks/{id}/terminal", s.handleTerminal)
	s.mux.HandleFunc("GET /api/tasks/{id}/screen-capture", s.handleScreenCapture)
	s.mux.HandleFunc("POST /api/tasks/{id}/terminal/size", s.handleTerminalSize)
	s.mux.HandleFunc("GET /api/tasks/{id}/diff", s.handleTaskDiff)
	s.mux.HandleFunc("GET /api/tasks/{id}/kept-commits", s.handleKeptCommits)
	s.mux.HandleFunc("GET /api/tasks/{id}/kept-commits/{commit}/diff", s.handleKeptCommitDiff)
	s.mux.HandleFunc("POST /api/tasks/{id}/kept-commits/{commit}", s.handleSettleKeptCommit)
	s.mux.HandleFunc("GET /api/tasks/{id}/branch", s.handleTaskBranch)
	s.mux.HandleFunc("POST /api/tasks/{id}/merge", s.handleMerge)
	s.mux.HandleFunc("POST /api/tasks/{id}/cleanup", s.handleCleanup)
	s.mux.HandleFunc("GET /api/tasks/{id}/pr", s.handlePullRequestTarget)
	s.mux.HandleFunc("POST /api/tasks/{id}/pr", s.handlePullRequest)
	s.mux.HandleFunc("POST /api/tasks/{id}/followup", s.handleFollowup)
	s.mux.HandleFunc("POST /api/tasks/{id}/rubric", s.handleSetRubricCheck)
	s.mux.HandleFunc("POST /api/tasks/{id}/checks/run", s.handleRunChecks)
	s.mux.HandleFunc("GET /api/tasks/{id}/learnings", s.handleTaskLearnings)
	s.mux.HandleFunc("GET /api/tasks/{id}/artifacts", s.handleTaskArtifacts)
	s.mux.HandleFunc("GET /api/tasks/{id}/skills", s.handleTaskSkills)
	s.mux.HandleFunc("GET /api/tasks/{id}/handback", s.handleHandbackPreview)
	s.mux.HandleFunc("POST /api/tasks/{id}/handback", s.handleHandback)
	s.mux.HandleFunc("GET /api/tasks/{id}/secrets", s.handleTaskSecrets)
	s.mux.HandleFunc("GET /api/tasks/{id}/secrets/{name}", s.handleReadTaskSecret)
	s.mux.HandleFunc("POST /api/tasks/{id}/secrets/{name}/request", s.handleRequestTaskSecret)
	s.mux.HandleFunc("POST /api/tasks/{id}/push-request", s.handleRequestTaskPush)
	s.mux.HandleFunc("GET /api/tasks/{id}/mcp/{connection}", s.handleTaskTools)
	s.mux.HandleFunc("POST /api/tasks/{id}/mcp/{connection}", s.handleTaskTools)
	s.mux.HandleFunc("POST /api/tasks/{id}/connections/{connection}/request", s.handleRequestTaskConnection)
	s.mux.HandleFunc("GET /api/tasks/{id}/connections/{connection}/values/{variable}", s.handleReadTaskConnection)

	s.mux.HandleFunc("GET /api/templates", s.handleListTemplates)
	s.mux.HandleFunc("POST /api/templates", s.handleCreateTemplate)
	s.mux.HandleFunc("GET /api/templates/{id}", s.handleGetTemplate)
	s.mux.HandleFunc("PATCH /api/templates/{id}", s.handleUpdateTemplate)
	s.mux.HandleFunc("DELETE /api/templates/{id}", s.handleDeleteTemplate)

	s.mux.HandleFunc("GET /api/bake-offs", s.handleListBakeOffs)
	s.mux.HandleFunc("POST /api/bake-offs", s.handleCreateBakeOff)
	s.mux.HandleFunc("GET /api/bake-offs/{id}", s.handleGetBakeOff)
	s.mux.HandleFunc("POST /api/bake-offs/{id}/keep", s.handleKeepBakeOff)

	s.mux.HandleFunc("GET /api/branches", s.handleListBranches)
	s.mux.HandleFunc("POST /api/branches/merge", s.handleMergeBranch)
	s.mux.HandleFunc("GET /api/branches/pr", s.handleBranchPullRequestTarget)
	s.mux.HandleFunc("POST /api/branches/pr", s.handleBranchPullRequest)
	s.mux.HandleFunc("POST /api/branches/cleanup", s.handleCleanupBranch)
	s.mux.HandleFunc("POST /api/branches/cleanup-merged", s.handleCleanupMergedBranches)

	s.mux.HandleFunc("GET /api/pull-requests", s.handleListPullRequests)
	s.mux.HandleFunc("GET /api/pull-requests/status", s.handlePullRequestStatus)
	s.mux.HandleFunc("GET /api/pull-requests/statuses", s.handlePullRequestStatuses)

	s.mux.HandleFunc("GET /api/search", s.handleSearch)
	s.mux.HandleFunc("GET /api/queue", s.handleQueue)
	s.mux.HandleFunc("POST /api/queue/order", s.handleQueueOrder)

	// Issues: the static paths are registered next to {id}; the mux prefers
	// the more specific pattern.
	s.mux.HandleFunc("GET /api/issues", s.handleListIssues)
	s.mux.HandleFunc("POST /api/issues", s.handleCreateIssue)
	s.mux.HandleFunc("GET /api/issues/labels", s.handleIssueLabels)
	s.mux.HandleFunc("GET /api/issues/settings", s.handleGetIssueSettings)
	s.mux.HandleFunc("PATCH /api/issues/settings", s.handleUpdateIssueSettings)
	s.mux.HandleFunc("GET /api/issues/tracker", s.handleGetIssueTracker)
	s.mux.HandleFunc("PUT /api/issues/tracker", s.handlePutIssueTracker)
	s.mux.HandleFunc("DELETE /api/issues/tracker", s.handleDeleteIssueTracker)
	s.mux.HandleFunc("POST /api/issues/tracker/test", s.handleTestIssueTracker)
	s.mux.HandleFunc("POST /api/issues/tracker/sync", s.handleSyncIssueTracker)
	s.mux.HandleFunc("GET /api/issues/{id}", s.handleGetIssue)
	s.mux.HandleFunc("PATCH /api/issues/{id}", s.handleUpdateIssue)
	s.mux.HandleFunc("DELETE /api/issues/{id}", s.handleDeleteIssue)
	s.mux.HandleFunc("POST /api/issues/{id}/move", s.handleMoveIssue)
	s.mux.HandleFunc("POST /api/issues/{id}/start", s.handleStartIssue)
	s.mux.HandleFunc("POST /api/issues/{id}/accept", s.handleAcceptIssue)
	s.mux.HandleFunc("POST /api/issues/{id}/dismiss", s.handleDismissIssue)
	s.mux.HandleFunc("POST /api/issues/{id}/external", s.handleIssueExternal)
	s.mux.HandleFunc("POST /api/issues/{id}/comments", s.handleAddIssueComment)
	s.mux.HandleFunc("POST /api/issues/{id}/tasks", s.handleLinkIssueTask)
	s.mux.HandleFunc("DELETE /api/issues/{id}/tasks/{task_id}", s.handleUnlinkIssueTask)
	s.mux.HandleFunc("GET /api/issue-views", s.handleListIssueViews)
	s.mux.HandleFunc("POST /api/issue-views", s.handleCreateIssueView)
	s.mux.HandleFunc("PATCH /api/issue-views/{id}", s.handleUpdateIssueView)
	s.mux.HandleFunc("DELETE /api/issue-views/{id}", s.handleDeleteIssueView)

	s.mux.HandleFunc("GET /api/profiles", s.handleListProfiles)
	s.mux.HandleFunc("POST /api/profiles", s.handleRefusedProfileWrite)
	s.mux.HandleFunc("GET /api/profiles/{id}", s.handleGetProfile)
	s.mux.HandleFunc("PATCH /api/profiles/{id}", s.handleRefusedProfileWrite)
	s.mux.HandleFunc("DELETE /api/profiles/{id}", s.handleRefusedProfileWrite)
	s.mux.HandleFunc("GET /api/archived-agents", s.handleArchivedAgents)
	s.mux.HandleFunc("GET /api/profiles/{id}/work", s.handleProfileWork)
	s.mux.HandleFunc("GET /api/profiles/{id}/stats", s.handleProfileStats)

	s.mux.HandleFunc("GET /api/packs/export", s.handleExportPack)
	s.mux.HandleFunc("GET /api/packs/starters", s.handleListPackStarters)
	s.mux.HandleFunc("POST /api/packs/preview", s.handlePreviewPack)
	s.mux.HandleFunc("POST /api/packs/import", s.handleImportPack)

	s.mux.HandleFunc("GET /api/skills", s.handleListSkills)
	s.mux.HandleFunc("POST /api/skills", s.handleCreateSkill)
	s.mux.HandleFunc("GET /api/skills/{id}", s.handleGetSkill)
	s.mux.HandleFunc("GET /api/skills/{id}/files", s.handleSkillFiles)
	s.mux.HandleFunc("GET /api/skills/{id}/file", s.handleSkillFile)
	s.mux.HandleFunc("PATCH /api/skills/{id}", s.handleUpdateSkill)
	s.mux.HandleFunc("DELETE /api/skills/{id}", s.handleDeleteSkill)
	s.mux.HandleFunc("GET /api/skill-sources", s.handleListSkillSources)
	s.mux.HandleFunc("POST /api/skill-sources", s.handleImportSkillSource)
	s.mux.HandleFunc("POST /api/skill-sources/scan", s.handleScanSkillSource)
	s.mux.HandleFunc("POST /api/skill-sources/{id}/pull", s.handlePullSkillSource)

	s.mux.HandleFunc("GET /api/memories", s.handleListMemories)
	s.mux.HandleFunc("POST /api/memories", s.handleCreateMemory)
	s.mux.HandleFunc("GET /api/memories/{id}", s.handleGetMemory)
	s.mux.HandleFunc("PATCH /api/memories/{id}", s.handleUpdateMemory)
	s.mux.HandleFunc("DELETE /api/memories/{id}", s.handleDeleteMemory)

	s.mux.HandleFunc("GET /api/schedules", s.handleListSchedules)
	s.mux.HandleFunc("POST /api/schedules", s.handleCreateSchedule)
	s.mux.HandleFunc("POST /api/schedules/preview", s.handlePreviewSchedule)
	s.mux.HandleFunc("GET /api/schedules/{id}", s.handleGetSchedule)
	s.mux.HandleFunc("PATCH /api/schedules/{id}", s.handleUpdateSchedule)
	s.mux.HandleFunc("DELETE /api/schedules/{id}", s.handleDeleteSchedule)
	s.mux.HandleFunc("POST /api/schedules/{id}/run", s.handleRunSchedule)
	s.mux.HandleFunc("POST /api/schedules/{id}/pause", s.handlePauseSchedule)
	s.mux.HandleFunc("POST /api/schedules/{id}/resume", s.handleResumeSchedule)

	s.mux.HandleFunc("GET /api/triggers", s.handleListTriggers)
	s.mux.HandleFunc("POST /api/triggers", s.handleCreateTrigger)
	s.mux.HandleFunc("GET /api/triggers/{id}", s.handleGetTrigger)
	s.mux.HandleFunc("PATCH /api/triggers/{id}", s.handleUpdateTrigger)
	s.mux.HandleFunc("DELETE /api/triggers/{id}", s.handleDeleteTrigger)
	s.mux.HandleFunc("POST /api/triggers/{id}/rotate", s.handleRotateTrigger)
	s.mux.HandleFunc("POST /api/triggers/{id}/run", s.handleRunTrigger)
	// fire is the one route the token gate exempts (see triggerFireRequest);
	// it authenticates with the trigger's own secret.
	s.mux.HandleFunc("POST /api/triggers/{id}/fire", s.handleFireTrigger)

	s.mux.HandleFunc("POST /api/webhooks/test", s.handleWebhookTest)
	s.mux.HandleFunc("GET /api/webhooks/destinations", s.handleListWebhookDestinations)
	s.mux.HandleFunc("GET /api/webhooks/deliveries", s.handleListWebhookDeliveries)
	s.mux.HandleFunc("POST /api/webhooks/deliveries/{id}/redeliver", s.handleRedeliverWebhook)

	s.mux.HandleFunc("GET /api/push", s.handlePushInfo)
	s.mux.HandleFunc("POST /api/push/devices", s.handleSubscribePush)
	s.mux.HandleFunc("PATCH /api/push/devices/{id}", s.handleUpdatePushDevice)
	s.mux.HandleFunc("DELETE /api/push/devices/{id}", s.handleDeletePushDevice)
	s.mux.HandleFunc("POST /api/push/devices/{id}/test", s.handleTestPushDevice)
	s.mux.HandleFunc("GET /api/notifications", s.handleNotifications)
	s.mux.HandleFunc("POST /api/notifications/read", s.handleReadNotifications)
	s.mux.HandleFunc("GET /api/notifications/held", s.handleHeldNotifications)
	s.mux.HandleFunc("POST /api/notifications/held/release", s.handleReleaseHeld)
	s.mux.HandleFunc("GET /api/notifications/desktop", s.handleDesktopAlert)
	s.mux.HandleFunc("GET /api/tasks/{id}/watchers", s.handleTaskWatchers)
	s.mux.HandleFunc("PUT /api/tasks/{id}/watch", s.handleWatchTask)
	s.mux.HandleFunc("DELETE /api/tasks/{id}/watch", s.handleWatchTask)
	s.mux.HandleFunc("PUT /api/tasks/{id}/keep-open", s.handleKeepTaskOpen)

	s.mux.HandleFunc("GET /api/rubrics", s.handleListRubrics)
	s.mux.HandleFunc("POST /api/rubrics", s.handleCreateRubric)
	s.mux.HandleFunc("GET /api/rubrics/{id}", s.handleGetRubric)
	s.mux.HandleFunc("PATCH /api/rubrics/{id}", s.handleUpdateRubric)
	s.mux.HandleFunc("DELETE /api/rubrics/{id}", s.handleDeleteRubric)

	s.mux.HandleFunc("GET /api/checks", s.handleListChecks)
	s.mux.HandleFunc("POST /api/checks", s.handleCreateCheck)
	s.mux.HandleFunc("GET /api/checks/{id}", s.handleGetCheck)
	s.mux.HandleFunc("PATCH /api/checks/{id}", s.handleUpdateCheck)
	s.mux.HandleFunc("DELETE /api/checks/{id}", s.handleDeleteCheck)

	// Auto-answer rules for agent approval dialogs.
	s.mux.HandleFunc("GET /api/dialog-rules", s.handleListDialogRules)
	s.mux.HandleFunc("POST /api/dialog-rules", s.handleCreateDialogRule)
	s.mux.HandleFunc("GET /api/dialog-rules/{id}", s.handleGetDialogRule)
	s.mux.HandleFunc("PATCH /api/dialog-rules/{id}", s.handleUpdateDialogRule)
	s.mux.HandleFunc("DELETE /api/dialog-rules/{id}", s.handleDeleteDialogRule)

	// Connections and shared secrets are instance-wide and shared with every
	// project or only some; a project can opt out of each connection.
	s.mux.HandleFunc("GET /api/connections", s.handleListConnections)
	s.mux.HandleFunc("POST /api/connections", s.handleCreateConnection)
	// The catalogue of standard connections with a guided setup.
	s.mux.HandleFunc("GET /api/connections/catalog", s.handleConnectionCatalog)
	s.mux.HandleFunc("POST /api/connections/catalog/{template}", s.handleCreateConnectionFromTemplate)
	s.mux.HandleFunc("GET /api/connections/{id}", s.handleGetConnection)
	s.mux.HandleFunc("PATCH /api/connections/{id}", s.handleUpdateConnection)
	s.mux.HandleFunc("DELETE /api/connections/{id}", s.handleDeleteConnection)
	s.mux.HandleFunc("PATCH /api/projects/{id}/connections/{connection_id}", s.handleProjectConnection)
	s.mux.HandleFunc("GET /api/projects/{id}/connections/{connection_id}/tools", s.handleConnectionTools)
	s.mux.HandleFunc("PUT /api/projects/{id}/connections/{connection_id}/tools", s.handleSetConnectionTools)
	s.mux.HandleFunc("POST /api/projects/{id}/connections/{connection_id}/tools/refresh", s.handleRefreshConnectionTools)

	s.mux.HandleFunc("GET /api/secrets", s.handleListSecrets)
	s.mux.HandleFunc("GET /api/secrets-key", s.handleSecretsKey)
	s.mux.HandleFunc("POST /api/secrets", s.handleCreateSecret)
	s.mux.HandleFunc("GET /api/secrets/{id}", s.handleGetSecret)
	s.mux.HandleFunc("PATCH /api/secrets/{id}", s.handleUpdateSecret)
	s.mux.HandleFunc("DELETE /api/secrets/{id}", s.handleDeleteSecret)
	// Registry logins: instance-wide, shared like connections; the server
	// downloads private devcontainer features with them.
	// Remote runners: machines that run agents for this server.
	// The connect endpoint is a runner's own; its token opens nothing else.
	s.mux.HandleFunc("GET /api/runners", s.handleListRunners)
	s.mux.HandleFunc("POST /api/runners", s.handleCreateRunner)
	s.mux.HandleFunc("GET /api/runners/{id}", s.handleGetRunner)
	s.mux.HandleFunc("PATCH /api/runners/{id}", s.handleUpdateRunner)
	s.mux.HandleFunc("DELETE /api/runners/{id}", s.handleDeleteRunner)
	s.mux.HandleFunc("POST /api/runners/{id}/token", s.handleRotateRunnerToken)
	s.mux.HandleFunc("GET /api/runners/{id}/limits", s.handleRunnerLimits)
	s.mux.HandleFunc("GET /api/runners/{id}/agent-versions", s.handleRunnerAgentVersions)
	s.mux.HandleFunc("GET /api/runner/connect", s.handleRunnerConnect)
	s.mux.HandleFunc("GET /api/registry-logins", s.handleListRegistryLogins)
	s.mux.HandleFunc("POST /api/registry-logins", s.handleCreateRegistryLogin)
	s.mux.HandleFunc("PATCH /api/registry-logins/{id}", s.handleUpdateRegistryLogin)
	s.mux.HandleFunc("DELETE /api/registry-logins/{id}", s.handleDeleteRegistryLogin)
	s.mux.HandleFunc("POST /api/sandbox-questions/{id}/answer", s.handleAnswerSandboxQuestion)
	s.mux.HandleFunc("POST /api/secret-requests/{id}/approve", s.secretDecisionHandler(orchestrator.DecisionApprove))
	s.mux.HandleFunc("POST /api/secret-requests/{id}/deny", s.secretDecisionHandler(orchestrator.DecisionDeny))
	s.mux.HandleFunc("POST /api/secret-requests/{id}/revoke", s.secretDecisionHandler(orchestrator.DecisionRevoke))

	s.mux.HandleFunc("GET /api/learnings", s.handleListLearnings)
	s.mux.HandleFunc("POST /api/learnings/{id}/accept", s.handleAcceptLearning)
	s.mux.HandleFunc("POST /api/learnings/{id}/dismiss", s.handleDismissLearning)

	s.mux.HandleFunc("GET /api/agent-setups/current", s.handleCurrentAgentSetup)
	s.mux.HandleFunc("POST /api/agent-setups", s.handleRefusedAgentSetup)
	s.mux.HandleFunc("GET /api/agent-setups/{id}", s.handleGetAgentSetup)
	s.mux.HandleFunc("POST /api/agent-setups/{id}/apply", s.handleRefusedAgentSetup)
	s.mux.HandleFunc("POST /api/agent-setups/{id}/discard", s.handleDiscardAgentSetup)

	s.mux.HandleFunc("GET /api/artifacts", s.handleListArtifacts)
	s.mux.HandleFunc("POST /api/artifacts", s.handleCreateArtifact)
	s.mux.HandleFunc("GET /api/artifacts/{id}", s.handleGetArtifact)
	s.mux.HandleFunc("PATCH /api/artifacts/{id}", s.handleUpdateArtifact)
	s.mux.HandleFunc("DELETE /api/artifacts/{id}", s.handleDeleteArtifact)
	s.mux.HandleFunc("GET /api/artifacts/{id}/raw", s.handleArtifactRaw)
	s.mux.HandleFunc("GET /api/artifacts/{id}/revisions", s.handleListArtifactRevisions)
	s.mux.HandleFunc("GET /api/artifacts/{id}/revisions/{version}", s.handleGetArtifactRevision)
	s.mux.HandleFunc("GET /api/artifacts/{id}/revisions/{version}/raw", s.handleArtifactRevisionRaw)
	s.mux.HandleFunc("GET /api/artifacts/{id}/diff", s.handleArtifactDiff)
	s.mux.HandleFunc("POST /api/artifacts/{id}/restore", s.handleRestoreArtifact)

	s.mux.HandleFunc("POST /api/images", s.handleUploadImage)
	s.mux.HandleFunc("GET /api/images/{id}", s.handleGetImage)

	s.mux.HandleFunc("GET /api/repos", s.handleRepos)
	s.mux.HandleFunc("GET /api/agents", s.handleAgents)
	s.mux.HandleFunc("GET /api/agents/{kind}/models", s.handleAgentModels)
	s.mux.HandleFunc("GET /api/permission-modes", s.handlePermissionModes)
	s.mux.HandleFunc("GET /api/claude/accounts", s.handleListClaudeAccounts)
	s.mux.HandleFunc("POST /api/claude/accounts", s.handleCreateClaudeAccount)
	s.mux.HandleFunc("PUT /api/claude/accounts/{id}/folder", s.handleSetClaudeAccountFolder)
	s.mux.HandleFunc("DELETE /api/claude/accounts/{id}", s.handleDeleteClaudeAccount)
	// How each agent account is billed; spend limits count API-key work only.
	s.mux.HandleFunc("GET /api/agent-accounts", s.handleListAgentAccounts)
	s.mux.HandleFunc("PUT /api/agent-accounts", s.handleSetAgentAccountDefault)
	s.mux.HandleFunc("GET /api/agent-billing", s.handleListAgentBilling)
	s.mux.HandleFunc("PUT /api/agent-billing", s.handleSetAgentBilling)
	// The sign-in Delta Agent holds per agent account, for every runtime.
	s.mux.HandleFunc("GET /api/agent-logins", s.handleListAgentLogins)
	s.mux.HandleFunc("PUT /api/agent-logins", s.handleSetAgentLogin)
	s.mux.HandleFunc("DELETE /api/agent-logins", s.handleDeleteAgentLogin)
	s.mux.HandleFunc("GET /api/agent-notices", s.handleListAgentNotices)
	s.mux.HandleFunc("PUT /api/agent-notices/{id}", s.handleSetAgentNotice)
	// Pause and the emergency stop. Instance-wide or one project, named in
	// the body; never scoped by the project header.
	s.mux.HandleFunc("GET /api/pause", s.handlePauseState)
	s.mux.HandleFunc("POST /api/pause", s.handlePause)
	s.mux.HandleFunc("POST /api/resume", s.handleResume)
	s.mux.HandleFunc("GET /api/stop-all", s.handleStopAllPreview)
	s.mux.HandleFunc("POST /api/stop-all", s.handleStopAll)
	s.mux.HandleFunc("GET /api/setup", s.handleSetup)
	s.mux.HandleFunc("GET /api/settings", s.handleSettings)
	s.mux.HandleFunc("PATCH /api/settings", s.handleUpdateSettings)
	s.mux.HandleFunc("POST /api/settings/reset", s.handleResetSettings)
	s.mux.HandleFunc("GET /api/updates", s.handleUpdates)
	s.mux.HandleFunc("POST /api/updates/check", s.handleCheckUpdates)
	s.mux.HandleFunc("GET /api/updates/whats-new", s.handleWhatsNew)
	s.mux.HandleFunc("POST /api/updates/whats-new/seen", s.handleMarkWhatsNewSeen)

	s.mux.HandleFunc("GET /api/events/stream", s.handleStream)

	s.mux.Handle("GET /", s.spa())
}

// --- helpers ---------------------------------------------------------------

func (s *Server) writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	if v == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.log.Warn("encode response", "err", err)
	}
}

type errBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		// Hint says in plain words what a raw error (an internal or runtime
		// failure) means and what to do; Message keeps the raw error.
		Hint string `json:"hint,omitempty"`
		// HintMsg is Hint as the panel's catalogue words it.
		HintMsg *i18n.Msg `json:"hint_msg,omitempty"`
		// Details carries what a client needs to resolve the error, for
		// the few codes that document it (file_sheet_required).
		Details any `json:"details,omitempty"`
	} `json:"error"`
}

// writeCodedError answers with a specific machine code, for failures the
// generic classifier would report as internal errors.
func (s *Server) writeCodedError(w http.ResponseWriter, code int, name, message string) {
	var body errBody
	body.Error.Code = name
	body.Error.Message = message
	s.writeJSON(w, code, body)
}

func (s *Server) writeError(w http.ResponseWriter, err error) {
	code, status := errorStatus(err)
	var body errBody
	body.Error.Code = code
	body.Error.Message = err.Error()
	body.Error.Hint, body.Error.HintMsg = errorHint(code, err)
	var noChoice *orchestrator.ChoiceError
	if errors.As(err, &noChoice) && noChoice.Reason == orchestrator.ChoiceNoHeadroom {
		body.Error.Details = noChoice // which subscriptions, and when they reset
	}
	s.writeJSON(w, status, body)
}

// errorStatus maps an orchestrator, store or runtime error to the API's
// error code and HTTP status.
func errorStatus(err error) (string, int) {
	code, status := "internal_error", http.StatusInternalServerError
	var queueFull *orchestrator.QueueFullError
	var usageExhausted *orchestrator.UsageExhaustedError
	var projectCost *orchestrator.ProjectCostError
	var blockedChoice *orchestrator.PreferenceError
	var chatChoice *orchestrator.ChatChoiceError
	var noChoice *orchestrator.ChoiceError
	var taskInUse *orchestrator.TaskInUseError
	var worktreeExists *orchestrator.WorktreeExistsError
	var consent *orchestrator.ConsentError
	var duplicate *orchestrator.DuplicateNameError
	var paused *orchestrator.PausedError
	var runnerOffline *orchestrator.RunnerOfflineError
	var runnerUnsupported *orchestrator.RunnerUnsupportedError
	var moveSourceAway *orchestrator.MoveSourceAwayError
	var startRefused *orchestrator.StartRefusedError
	var moduleOff *orchestrator.ModuleOffError
	var report *orchestrator.ReportError
	var setup *orchestrator.ThreadAgentSetupError
	var plan *orchestrator.ThreadPlanError
	if c, st, ok := signInError(err); ok {
		code, status = c, st
	}
	switch {
	case status != http.StatusInternalServerError:
	case errors.Is(err, orchestrator.ErrNotFound), errors.Is(err, store.ErrNotFound):
		code, status = "not_found", http.StatusNotFound
	case errors.Is(err, orchestrator.ErrInvalid):
		code, status = "invalid_input", http.StatusBadRequest
	case errors.Is(err, orchestrator.ErrSignedInSession):
		code, status = "session_required", http.StatusForbidden
	case errors.Is(err, orchestrator.ErrConfirmation):
		code, status = "confirmation_required", http.StatusBadRequest
	case errors.Is(err, orchestrator.ErrHumanGate):
		code, status = "human_gate", http.StatusForbidden
	case errors.Is(err, orchestrator.ErrUnauthorized):
		code, status = "unauthorized", http.StatusUnauthorized
	case errors.Is(err, orchestrator.ErrPayloadTooLarge):
		code, status = "payload_too_large", http.StatusRequestEntityTooLarge
	case errors.Is(err, orchestrator.ErrOffline):
		code, status = "network_offline", http.StatusConflict
	case errors.Is(err, orchestrator.ErrVoiceOff):
		code, status = "voice_off", http.StatusConflict
	case errors.Is(err, orchestrator.ErrVoiceMoved):
		code, status = "voice_moved", http.StatusConflict
	case errors.Is(err, orchestrator.ErrVoiceBusy):
		code, status = "voice_busy", http.StatusTooManyRequests
	case errors.Is(err, orchestrator.ErrVoiceFailed):
		code, status = "voice_failed", http.StatusBadGateway
	case errors.As(err, &paused):
		code, status = "paused", http.StatusConflict
	case errors.As(err, &runnerOffline):
		code, status = "runner_offline", http.StatusConflict
	case errors.As(err, &runnerUnsupported):
		code, status = "runner_unsupported", http.StatusConflict
	case errors.As(err, &startRefused):
		code, status = "start_refused", http.StatusConflict
	case errors.As(err, &moveSourceAway):
		code, status = "move_source_away", http.StatusConflict
	case errors.As(err, &queueFull):
		code, status = "queue_full", http.StatusConflict
	case errors.As(err, &usageExhausted):
		code, status = "usage_exhausted", http.StatusConflict
	case errors.Is(err, orchestrator.ErrProjectCostPolicyChanged):
		code, status = "project_cost_policy_changed", http.StatusConflict
	case errors.Is(err, orchestrator.ErrSpendPolicyChanged):
		code, status = "spend_policy_changed", http.StatusConflict
	case errors.Is(err, orchestrator.ErrModelPreferencesChanged):
		code, status = "model_preferences_changed", http.StatusConflict
	case errors.As(err, &blockedChoice):
		code, status = "blocked_by_preferences", http.StatusConflict
	case errors.As(err, &chatChoice):
		code, status = chatChoice.Code, http.StatusConflict
	case errors.As(err, &noChoice):
		code, status = noChoice.Reason, http.StatusConflict
	case errors.As(err, &projectCost):
		code, status = projectCost.Hold.Reason, http.StatusConflict
	case errors.As(err, &taskInUse):
		code, status = "task_in_use", http.StatusConflict
	case errors.As(err, &worktreeExists):
		code, status = "worktree_exists", http.StatusConflict
	case errors.As(err, &consent):
		code, status = consent.Code, http.StatusForbidden
	case errors.As(err, &duplicate):
		code, status = "duplicate_name", http.StatusConflict
	case errors.Is(err, orchestrator.ErrTaskNotLive):
		code, status = "task_not_live", http.StatusConflict
	case errors.Is(err, orchestrator.ErrSecretUnreadable):
		code, status = "secret_unreadable", http.StatusConflict
	case errors.Is(err, orchestrator.ErrSecretsLocked):
		code, status = "secrets_locked", http.StatusServiceUnavailable
	case errors.Is(err, orchestrator.ErrKeptCommitChanged):
		code, status = "kept_commit_changed", http.StatusConflict
	case errors.Is(err, orchestrator.ErrCheckoutBusy):
		code, status = "checkout_busy", http.StatusConflict
	case errors.Is(err, worktree.ErrSignInNoAnswer):
		code, status = "sign_in_no_answer", http.StatusBadGateway
	case errors.Is(err, worktree.ErrInspection):
		code, status = "worktree_exists", http.StatusConflict
	case errors.Is(err, worktree.ErrExists):
		code, status = "worktree_exists", http.StatusConflict
	case errors.Is(err, worktree.ErrDirty):
		code, status = "worktree_dirty", http.StatusConflict
	case errors.Is(err, worktree.ErrConflict):
		code, status = "merge_conflict", http.StatusConflict
	case errors.Is(err, worktree.ErrUnmerged):
		code, status = "branch_unmerged", http.StatusConflict
	case errors.Is(err, worktree.ErrCheckedOut):
		code, status = "branch_checked_out", http.StatusConflict
	case errors.Is(err, worktree.ErrSameBranch), errors.Is(err, worktree.ErrBranchMissing):
		code, status = "illegal_transition", http.StatusConflict
	case errors.Is(err, worktree.ErrNotRepository):
		code, status = "not_a_repository", http.StatusConflict
	case errors.Is(err, worktree.ErrDiverged):
		code, status = "branch_diverged", http.StatusConflict
	case errors.Is(err, worktree.ErrWrongBranch):
		code, status = "wrong_branch", http.StatusConflict
	case errors.Is(err, worktree.ErrRepositoryChanged):
		code, status = "repository_changed", http.StatusConflict
	case errors.Is(err, worktree.ErrBundle):
		code, status = "bundle_unusable", http.StatusConflict
	case errors.Is(err, orchestrator.ErrNoBranch):
		code, status = "no_branch", http.StatusConflict
	case errors.Is(err, worktree.ErrNoRemote):
		code, status = "no_remote", http.StatusConflict
	case errors.Is(err, orchestrator.ErrForgeConnection):
		code, status = "forge_connection", http.StatusConflict
	case errors.Is(err, worktree.ErrGHMissing):
		code, status = "gh_missing", http.StatusConflict
	case errors.Is(err, worktree.ErrGHAuth):
		code, status = "gh_unauthenticated", http.StatusConflict
	case errors.Is(err, worktree.ErrGLabMissing):
		code, status = "glab_missing", http.StatusConflict
	case errors.Is(err, worktree.ErrGLabAuth):
		code, status = "glab_unauthenticated", http.StatusConflict
	case errors.Is(err, worktree.ErrAzMissing):
		code, status = "az_missing", http.StatusConflict
	case errors.Is(err, worktree.ErrAzAuth):
		code, status = "az_unauthenticated", http.StatusConflict
	case errors.Is(err, worktree.ErrProviderUnknown):
		code, status = "provider_unknown", http.StatusConflict
	case errors.Is(err, worktree.ErrNoUpstream):
		code, status = "no_upstream", http.StatusConflict
	case errors.Is(err, worktree.ErrPullFailed):
		code, status = "pull_failed", http.StatusBadGateway
	case errors.Is(err, worktree.ErrClone):
		code, status = "clone_failed", http.StatusBadGateway
	case errors.Is(err, worktree.ErrRemoteUnread):
		code, status = "remote_unread", http.StatusBadGateway
	case errors.Is(err, worktree.ErrPushFailed):
		code, status = "push_failed", http.StatusBadGateway
	case errors.Is(err, worktree.ErrPRFailed):
		code, status = "pr_failed", http.StatusBadGateway
	case errors.Is(err, orchestrator.ErrDialogChanged):
		code, status = "dialog_changed", http.StatusConflict
	case errors.Is(err, orchestrator.ErrRubricIncomplete):
		code, status = "rubric_incomplete", http.StatusConflict
	case errors.Is(err, orchestrator.ErrParentBusy):
		code, status = "parent_busy", http.StatusConflict
	case errors.Is(err, orchestrator.ErrParentNotLive):
		code, status = "parent_not_live", http.StatusConflict
	case errors.Is(err, orchestrator.ErrAlreadyHandedBack):
		code, status = "already_handed_back", http.StatusConflict
	case errors.Is(err, orchestrator.ErrActionRole):
		code, status = "role_forbidden", http.StatusForbidden
	case errors.Is(err, orchestrator.ErrAgentUnavailable):
		code, status = "agent_unavailable", http.StatusForbidden
	case errors.Is(err, orchestrator.ErrAgentPaused):
		code, status = "agent_paused", http.StatusConflict
	case errors.Is(err, orchestrator.ErrAgentBound):
		code, status = "agent_bound", http.StatusForbidden
	case errors.Is(err, orchestrator.ErrProjectArchived):
		code, status = "project_archived", http.StatusConflict
	case errors.As(err, &moduleOff):
		code, status = "module_off", http.StatusConflict
	case errors.As(err, &report):
		code, status = report.Code, http.StatusConflict
	case errors.As(err, &setup):
		code, status = setup.Code, http.StatusConflict
	case errors.As(err, &plan):
		code, status = plan.Code, http.StatusConflict
	case errors.Is(err, orchestrator.ErrProposalChanged):
		code, status = "proposal_changed", http.StatusConflict
	case errors.Is(err, orchestrator.ErrProposalIssueGone):
		code, status = "issue_deleted", http.StatusGone
	case errors.Is(err, orchestrator.ErrConflict):
		code, status = "illegal_transition", http.StatusConflict
	case errors.Is(err, orchestrator.ErrTrackerFailed):
		code, status = "tracker_failed", http.StatusBadGateway
	case errors.Is(err, orchestrator.ErrFetchFailed):
		code, status = "fetch_failed", http.StatusBadGateway
	case errors.Is(err, orchestrator.ErrResizeUnsupported):
		code, status = "resize_unsupported", http.StatusNotImplemented
	case errors.Is(err, orchestrator.ErrRunnerVersionsUnavailable):
		code, status = "unavailable", http.StatusServiceUnavailable
	case errors.Is(err, orchestrator.ErrUpdatesUnavailable):
		code, status = "updates_unavailable", http.StatusServiceUnavailable
	case errors.Is(err, orchestrator.ErrUnavailable):
		code, status = "herdr_unavailable", http.StatusServiceUnavailable
	default:
		if c, st, ok := herdrErrorStatus(err); ok {
			code, status = c, st
		}
	}
	return code, status
}

// herdrErrorStatus classifies errors that came from herdr rather than from the
// lifecycle state machine. Without this, an unreachable session or a rejected
// agent operation surfaces as an opaque 500.
func herdrErrorStatus(err error) (code string, status int, ok bool) {
	var apiErr *herdr.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case "not_found", "pane_not_found":
			return "not_found", http.StatusNotFound, true
		case "agent_blocked", "agent_not_ready", "agent_prompt_stalled", "agent_pane_busy":
			// The agent cannot accept this action in its current state. The
			// specific code tells the UI whether to show the agent's dialog or
			// offer a retry.
			return apiErr.Code, http.StatusConflict, true
		default:
			return "herdr_error", http.StatusBadGateway, true
		}
	}
	if isHerdrTransportError(err) {
		return "herdr_unavailable", http.StatusServiceUnavailable, true
	}
	return "", 0, false
}

// isHerdrTransportError reports whether err is a socket-level failure talking
// to herdr. The client wraps dial and read failures, so match the underlying
// net/syscall errors rather than their messages.
func isHerdrTransportError(err error) bool {
	if errors.Is(err, herdr.ErrClosed) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr)
}

// maxJSONBody caps a JSON request body. A route that takes a larger document
// passes its own limit to decodeLimit.
const maxJSONBody = 1 << 20

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	return decodeLimit(w, r, dst, maxJSONBody)
}

// decodeLimit decodes one JSON request body of at most limit bytes. An empty
// body leaves dst untouched. A body over the limit answers 413
// payload_too_large naming the limit, not the parse error a cut-off document
// would give.
func decodeLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	return decodeBody(w, r, dst, limit, false)
}

// decodeStrict is decodeLimit for a route that accepts only the fields dst
// names: any other member, a forged status or owner say, answers 400
// invalid_json instead of being ignored.
func decodeStrict(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	return decodeBody(w, r, dst, limit, true)
}

func decodeBody(w http.ResponseWriter, r *http.Request, dst any, limit int64, strict bool) bool {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	if strict {
		dec.DisallowUnknownFields()
	}
	err := dec.Decode(dst)
	if err == nil || errors.Is(err, io.EOF) {
		return true
	}
	var body errBody
	status := http.StatusBadRequest
	body.Error.Code = "invalid_json"
	body.Error.Message = "could not parse request body: " + err.Error()
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
		status = http.StatusRequestEntityTooLarge
		body.Error.Code = "payload_too_large"
		body.Error.Message = "request body is larger than " + strconv.FormatInt(limit>>10, 10) + " KiB"
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
	return false
}

// decodeSecret is decodeStrict for a body with secret values. What the parser
// says of a wrong body can quote it, so the answer does not have that.
func decodeSecret(w http.ResponseWriter, r *http.Request, dst any) bool {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if err == nil || errors.Is(err, io.EOF) {
		return true
	}
	var body errBody
	status := http.StatusBadRequest
	body.Error.Code, body.Error.Message = "invalid_json", "could not parse the request body, or it has a field that does not belong here"
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
		status = http.StatusRequestEntityTooLarge
		body.Error.Code, body.Error.Message = "payload_too_large", "request body is larger than "+strconv.Itoa(maxJSONBody>>10)+" KiB"
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
	return false
}

func queryInt(r *http.Request, key string, def int) int {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

// statusClientClosedRequest is nginx's 499: the client went away before the
// response was ready. net/http has no constant for it.
const statusClientClosedRequest = 499

func (s *Server) logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(sw, r)
		status := sw.status
		// The UI aborts a fetch that a newer one supersedes. The handler's
		// queries then fail with context.Canceled and writeError answers 500
		// to a client that is no longer reading. Record that as the client's
		// doing, not a server fault. net/http cancels the request context
		// only after this handler returns, so a done context here means the
		// client left.
		if status >= http.StatusInternalServerError && r.Context().Err() != nil {
			status = statusClientClosedRequest
		}
		s.counters.observe(r.Method, status)
		s.log.Info("http", "method", r.Method, "path", r.URL.Path, "status", status, "dur_ms", time.Since(start).Milliseconds())
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection underneath: a
// runner's connect request is hijacked (runners.go).
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// --- static ----------------------------------------------------------------

// UIEmbedded reports whether this binary carries the web UI: a plain
// `go build` without `make web` first serves "UI not built" instead.
func UIEmbedded() bool {
	_, err := fs.Stat(distFS, "dist/index.html")
	return err == nil
}

// Block external subresources (including remote Markdown images and embedded
// artifact scripts) in pages opened from a server in offline mode.
const offlineCSP = "default-src 'self' data: blob: 'unsafe-inline'; connect-src 'self'; form-action 'self'; base-uri 'self'; object-src 'none'"

const immutableAssetCache = "public, max-age=31536000, immutable"

func (s *Server) spa() http.Handler {
	sub := s.ui
	if sub == nil {
		dist, err := fs.Sub(distFS, "dist")
		if err != nil {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "UI not built", http.StatusInternalServerError)
			})
		}
		sub = dist
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			var body errBody
			body.Error.Code = "not_found"
			body.Error.Message = "no such endpoint: " + r.URL.Path
			s.writeJSON(w, http.StatusNotFound, body)
			return
		}
		if s.orch != nil && s.orch.Offline() {
			w.Header().Set("Content-Security-Policy", offlineCSP)
			w.Header().Set("X-DNS-Prefetch-Control", "off")
		}
		clean := strings.TrimPrefix(r.URL.Path, "/")
		if clean == "" || clean == "index.html" {
			serveIndex(w, r, sub)
			return
		}
		if info, err := fs.Stat(sub, clean); err == nil && info.Mode().IsRegular() {
			// Vite's content-hashed assets never change under the same name.
			// The service worker and app manifest keep their names across
			// builds: revalidate them so a new build installs on the next visit.
			switch {
			case strings.HasPrefix(clean, "assets/"):
				w.Header().Set("Cache-Control", immutableAssetCache)
			case clean == "sw.js" || clean == "manifest.webmanifest":
				w.Header().Set("Cache-Control", "no-cache")
			}
			serveUIFile(w, r, sub, clean)
			return
		}
		// SPA fallback for client routes.
		serveIndex(w, r, sub)
	})
}

func serveIndex(w http.ResponseWriter, r *http.Request, sub fs.FS) {
	data, encoding, err := readUIFile(sub, "index.html", acceptEncoding(r))
	if err != nil {
		http.Error(w, "UI not built. Run `make web`.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	writeUIFile(w, r, "index.html", data, encoding)
}

func serveUIFile(w http.ResponseWriter, r *http.Request, sub fs.FS, name string) {
	data, encoding, err := readUIFile(sub, name, acceptEncoding(r))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	writeUIFile(w, r, name, data, encoding)
}

// readUIFile returns the pre-compressed sibling the client accepts, if the
// build wrote one (web/scripts/compress.mjs), else the file itself.
func readUIFile(sub fs.FS, name, accept string) ([]byte, string, error) {
	if acceptsEncoding(accept, "br") {
		if data, err := fs.ReadFile(sub, name+".br"); err == nil {
			return data, "br", nil
		}
	}
	if acceptsEncoding(accept, "gzip") {
		if data, err := fs.ReadFile(sub, name+".gz"); err == nil {
			return data, "gzip", nil
		}
	}
	data, err := fs.ReadFile(sub, name)
	return data, "", err
}

func writeUIFile(w http.ResponseWriter, r *http.Request, name string, data []byte, encoding string) {
	h := w.Header()
	h.Add("Vary", "Accept-Encoding")
	if encoding != "" {
		h.Set("Content-Encoding", encoding)
	}
	if h.Get("Content-Type") == "" {
		// Use the original name, not the compressed bytes, for the type.
		if contentType := mime.TypeByExtension(path.Ext(name)); contentType != "" {
			h.Set("Content-Type", contentType)
		} else if encoding != "" {
			h.Set("Content-Type", "application/octet-stream")
		}
	}
	sum := sha256.Sum256(data)
	h.Set("ETag", `"`+hex.EncodeToString(sum[:12])+`"`)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

func acceptEncoding(r *http.Request) string {
	return strings.Join(r.Header.Values("Accept-Encoding"), ",")
}

// acceptsEncoding reports whether Accept-Encoding allows codings such as br
// or gzip: named with q > 0, or covered by "*" with q > 0.
func acceptsEncoding(header, coding string) bool {
	wildcard := false
	for _, part := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(part, ";")
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		q := 1.0
		for _, param := range strings.Split(params, ";") {
			key, value, ok := strings.Cut(param, "=")
			if ok && strings.EqualFold(strings.TrimSpace(key), "q") {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil {
					q = parsed
				}
			}
		}
		if name == coding {
			return q > 0
		}
		if name == "*" {
			wildcard = q > 0
		}
	}
	return wildcard
}

// --- handlers --------------------------------------------------------------

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	h := s.orch.Health(r.Context())
	body := map[string]any{
		"ok":              h.OK,
		"version":         s.version,
		"herdr":           h,
		"db":              map[string]any{"ok": true, "path": s.orch.DBPath(), "external_writes": s.orch.ExternalDBWrites()},
		"uptime_seconds":  int(time.Since(s.started).Seconds()),
		"sse_subscribers": s.orch.Bus().Subscribers(),
		"dropped_events":  s.orch.Bus().Dropped(),
	}
	// scripts/server.sh names the server through this. The server is
	// non-dumpable, so /proc/<pid>/fd is closed even to its own user and
	// ss -p and lsof cannot say which process owns the listening port.
	if sameHostPeer(r) {
		body["pid"] = os.Getpid()
	}
	s.writeJSON(w, http.StatusOK, body)
}

// sameHostPeer reports whether r was sent from this machine: a loopback peer,
// or one whose address is the local address it connected to, which is how a
// local client that dialled one of this host's LAN or tailnet addresses
// arrives. A reverse proxy on this host is a local peer too.
func sameHostPeer(r *http.Request) bool {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := peer.Addr().Unmap()
	if ip.IsLoopback() {
		return true
	}
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || local == nil {
		return false
	}
	self, err := netip.ParseAddrPort(local.String())
	if err != nil {
		return false
	}
	return self.Addr().Unmap() == ip
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	d, err := s.orch.Dashboard(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	d.Health = s.health.summary()
	s.writeJSON(w, http.StatusOK, d)
}

// handleLimits reports the plan usage limits of the configured agents. The
// collector caches its snapshot, so the dashboard's poll does not hammer the
// providers, and a missing credential or service becomes a per-provider
// explanation rather than an endpoint error.
func (s *Server) handleLimits(w http.ResponseWriter, r *http.Request) {
	if s.orch != nil && s.orch.Offline() {
		s.writeJSON(w, http.StatusOK, limits.Snapshot{Offline: true, Providers: []limits.Provider{}, GeneratedAt: time.Now().UTC()})
		return
	}
	if r.URL.Query().Get("refresh") == "1" || r.URL.Query().Get("refresh") == "true" {
		snap := s.limits.Refresh(r.Context())
		if s.orch != nil {
			s.orch.PutUsageSnapshot(snap)
		}
		s.writeJSON(w, http.StatusOK, snap)
		return
	}
	snap := s.limits.Snapshot(r.Context())
	if s.orch != nil {
		s.orch.PutUsageSnapshot(snap)
	}
	s.writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.CreateTaskInput
	if !decode(w, r, &in) {
		return
	}
	// The selected project scopes the task and supplies its working directory.
	if strings.TrimSpace(in.ProjectID) == "" {
		in.ProjectID = projectID(r)
	}
	if !s.projectAllowed(w, r, in.ProjectID) {
		return
	}
	t, err := s.orch.CreateTaskAs(r.Context(), requestCaller(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, t)
}

func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var statuses []model.TaskStatus
	for _, v := range strings.Split(q.Get("status"), ",") {
		if v = strings.TrimSpace(v); v != "" {
			statuses = append(statuses, model.TaskStatus(v))
		}
	}
	filter := taskListFilter(r, statuses)
	tasks, err := s.orch.ListTasks(r.Context(), filter)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

// handleTaskCounts answers how many tasks match the list filters (repo,
// profile, agent kind, text) per status and in total, ignoring status and
// paging. The Tasks page pages its rows and keeps its segment counts honest
// with this separate read. The count of review is what a person has to review,
// so it leaves out questions about the code; TaskCounts.Questions has those.
func (s *Server) handleTaskCounts(w http.ResponseWriter, r *http.Request) {
	counts, err := s.orch.CountTasks(r.Context(), taskFilterFromQuery(r, nil))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, counts)
}

// handleTaskTitles answers the titles of up to 500 task ids, for rows that
// carry only a task id. Unknown ids are left out.
func (s *Server) handleTaskTitles(w http.ResponseWriter, r *http.Request) {
	seen := make(map[string]bool)
	ids := make([]string, 0)
	for _, part := range strings.Split(r.URL.Query().Get("ids"), ",") {
		id := strings.TrimSpace(part)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
		if len(ids) > 500 {
			s.writeError(w, fmt.Errorf("%w: at most 500 task ids", orchestrator.ErrInvalid))
			return
		}
	}
	titles, err := s.orch.TaskTitles(r.Context(), projectID(r), ids)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"titles": titles})
}

func (s *Server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.orch.GetTaskFor(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

// handleEditTask edits a queued task, or renames a task in any other status.
func (s *Server) handleEditTask(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.EditTaskInput
	if !decode(w, r, &in) {
		return
	}
	t, err := s.orch.EditTaskAs(r.Context(), requestCaller(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

// handleDeleteTask removes a queued or terminal task.
func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	res, err := s.orch.DeleteTaskAs(r.Context(), requestCaller(r), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

// handleStart starts a task now. The optional body {"force": true} starts a
// queued task whose account is out of plan usage; without it that start is
// refused with 409 usage_exhausted.
func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.StartOptions
	if !decode(w, r, &in) {
		return
	}
	t, err := s.orch.StartTaskWithOptions(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	t, err := s.orch.StopTaskAs(r.Context(), requestCaller(r), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleRetry(w http.ResponseWriter, r *http.Request) {
	t, err := s.orch.RetryTaskAs(r.Context(), requestCaller(r), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

// handleSwitchOptions lists the subscriptions and usage state a task that
// hit a usage limit may switch to.
func (s *Server) handleSwitchOptions(w http.ResponseWriter, r *http.Request) {
	opts, err := s.orch.TaskSwitchOptionsAs(r.Context(), requestCaller(r), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, opts)
}

// handleSwitchTask switches a task that hit a usage limit to another
// subscription, model and effort and starts it again.
func (s *Server) handleSwitchTask(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.SwitchTaskInput
	if !decode(w, r, &in) {
		return
	}
	t, err := s.orch.SwitchTaskAs(r.Context(), requestCaller(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

// handleMoveTask moves a stopped, failed or done task to another machine
// and starts it there.
func (s *Server) handleMoveTask(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.MoveTaskInput
	if !decode(w, r, &in) {
		return
	}
	t, err := s.orch.MoveTaskAs(r.Context(), requestCaller(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleDone(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.MarkDoneOptions
	if !decode(w, r, &in) {
		return
	}
	t, err := s.orch.MarkDoneWithOptions(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleConversation(w http.ResponseWriter, r *http.Request) {
	var (
		msgs   []model.Message
		cursor int64
		err    error
	)
	if r.URL.Query().Get("last_reply") == "true" {
		msgs, cursor, err = s.orch.LastReply(r.Context(), r.PathValue("id"))
	} else {
		msgs, cursor, err = s.orch.Conversation(r.Context(), r.PathValue("id"),
			int64(queryInt(r, "after_seq", 0)), queryInt(r, "limit", 500))
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"messages": msgs, "cursor": cursor})
}

func (s *Server) handleMessage(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text        string   `json:"text"`
		ArtifactIDs []string `json:"artifact_ids"`
		ImageIDs    []string `json:"image_ids"`
	}
	if !decode(w, r, &body) {
		return
	}
	if _, err := s.orch.SendMessageAs(r.Context(), requestCaller(r), r.PathValue("id"), body.Text, body.ArtifactIDs, body.ImageIDs); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeTask(w, r, r.PathValue("id"))
}

// handleAnswer answers the dialog an agent is blocked on with the option the
// user picked. A dialog that changed since the UI read it is refused with
// 409 dialog_changed and nothing is sent.
func (s *Server) handleAnswer(w http.ResponseWriter, r *http.Request) {
	var body orchestrator.DialogAnswer
	if !decode(w, r, &body) {
		return
	}
	if err := s.orch.AnswerDialog(r.Context(), r.PathValue("id"), body); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeTask(w, r, r.PathValue("id"))
}

func (s *Server) handleKeys(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Keys []string `json:"keys"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.orch.SendKeys(r.Context(), r.PathValue("id"), body.Keys); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeTask(w, r, r.PathValue("id"))
}

// writeTask returns the fresh TaskView after a mutation. Plan §7: mutating
// endpoints answer with the updated task rather than an acknowledgement, so the
// UI can render the new state without a follow-up fetch.
func (s *Server) writeTask(w http.ResponseWriter, r *http.Request, id string) {
	t, err := s.orch.GetTask(r.Context(), id)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleTerminal(w http.ResponseWriter, r *http.Request) {
	text, source, err := s.orch.Terminal(r.Context(), r.PathValue("id"), queryInt(r, "lines", 200))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"text": text, "source": source})
}

// handleScreenCapture returns the latest run's screen with its ANSI styling,
// the agent's version and what the dialog parser made of it, for a bug
// report about a screen Delta Agent cannot read.
func (s *Server) handleScreenCapture(w http.ResponseWriter, r *http.Request) {
	capture, err := s.orch.CaptureScreen(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, capture)
}

// handleTerminalSize resizes the latest run's pane to {rows, cols} so a view
// of the terminal can match its own size. Last writer wins across clients.
func (s *Server) handleTerminalSize(w http.ResponseWriter, r *http.Request) {
	var body orchestrator.TerminalSize
	if !decode(w, r, &body) {
		return
	}
	size, err := s.orch.SetTerminalSize(r.Context(), r.PathValue("id"), body)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, size)
}

func (s *Server) handleRepos(w http.ResponseWriter, r *http.Request) {
	repos, err := s.orch.Repos(r.Context())
	if err == nil {
		repos, err = s.reachableRepos(r, repos)
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"repos": repos})
}

// handleAgents lists the configured agents (what tasks may use) and every
// built-in platform with whether it is configured, for the settings page.
func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]any{
		"agents":    s.orch.Agents(),
		"platforms": s.orch.AgentPlatforms(),
	})
}

// handleAgentModels returns the model and effort menu for one agent kind.
// ?account= names the Claude account whose settings supply the defaults and
// limit the models. ?project= names the project whose directory supplies the
// OpenCode default and Claude's project settings. ?runner= names the remote
// runner the task would run on. What the signed-in person blocked is marked,
// for work in that project; an agent's token gets no marks.
func (s *Server) handleAgentModels(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	models, err := s.orch.AgentModelsFor(r.Context(), orchestrator.AgentModelsQuery{
		Kind: r.PathValue("kind"), Account: query.Get("account"),
		ProjectID: query.Get("project"), RunnerID: query.Get("runner"),
		Owner: callerOf(r).threadOwner(),
	})
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, models)
}

// handlePermissionModes returns the permission modes with each agent CLI's
// mapping, and what the cli mode currently means per agent.
func (s *Server) handlePermissionModes(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, s.orch.PermissionModes(r.Context()))
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	view := s.orch.Settings(r.Context())
	if callerOf(r).role() != userauth.RoleAdmin {
		// Who answered an agent's sensitive proposal is for admins.
		view.History = slices.DeleteFunc(view.History, func(e model.TimelineEvent) bool { return strings.HasPrefix(e.Type, "agent_action.") })
	}
	s.writeJSON(w, http.StatusOK, view)
}
