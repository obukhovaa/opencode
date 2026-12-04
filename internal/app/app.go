package app

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	agentregistry "github.com/opencode-ai/opencode/internal/agent"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/cron"
	"github.com/opencode-ai/opencode/internal/daemonmode"
	"github.com/opencode-ai/opencode/internal/db"
	"github.com/opencode-ai/opencode/internal/flow"
	"github.com/opencode-ai/opencode/internal/flowrun"
	"github.com/opencode-ai/opencode/internal/history"
	"github.com/opencode-ai/opencode/internal/hooks"
	"github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/lsp"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/permission"
	"github.com/opencode-ai/opencode/internal/pubsub"
	"github.com/opencode-ai/opencode/internal/question"
	"github.com/opencode-ai/opencode/internal/recap"
	"github.com/opencode-ai/opencode/internal/session"
	"github.com/opencode-ai/opencode/internal/task"
	"github.com/opencode-ai/opencode/internal/todo"
	"github.com/opencode-ai/opencode/internal/toolenv"
	"github.com/opencode-ai/opencode/internal/tui/theme"
)

type App struct {
	FlowRuns          *flowrun.Store
	flowEvents        *pubsub.Broker[FlowRunEvent]
	flowProjectID     string
	flowReservations  map[string]flowrun.Lease
	flowQuery         db.QuerierWithTx
	dynamicMu         sync.Mutex
	dynamicRuns       map[string]*dynamicRun
	mcpPolicyChanging bool

	Sessions      session.Service
	Messages      message.Service
	History       history.Service
	Recaps        recap.Service
	Permissions   permission.Service
	Registry      agentregistry.Registry
	MCPRegistry   agent.MCPRegistry
	Flows         flow.Service
	Crons         cron.Service
	CronScheduler *cron.Scheduler
	Todos         *todo.Store
	Questions     question.Service // nil in non-interactive mode
	AgentFactory  agent.AgentFactory
	LspService    lsp.LspService

	activeAgent agent.Service

	PrimaryAgents    map[config.AgentName]agent.Service
	PrimaryAgentKeys []config.AgentName
	ActiveAgentIdx   int

	InitialSession   *session.Session
	InitialSessionID string
	AutoApprove      bool

	// activeSessionID is the session currently visible in the TUI. Written by
	// the TUI Update loop (which uses a value receiver, so the appModel struct
	// is copied each tick), read by the cron scheduler from a separate goroutine.
	// Using atomic.Value avoids the stale-pointer problem that arises when a
	// closure captures the original *appModel pointer which bubbletea never
	// updates again after the first Update call.
	activeSessionID atomic.Value // stores string

	cliOutputSchema map[string]any

	// Per-session in-memory message queue and drain-worker lifecycle.
	ctx          context.Context
	queues       map[string][]QueuedMessage
	queueMu      sync.Mutex
	queueCancels map[string]context.CancelFunc
	queueWg      sync.WaitGroup
	drainNotify  func(DrainEvent)
}

// SetActiveSessionID is called by the TUI whenever the selected session changes.
func (app *App) SetActiveSessionID(id string) {
	app.activeSessionID.Store(id)
}

// ActiveSessionID returns the session currently visible in the TUI.
func (app *App) ActiveSessionID() string {
	v := app.activeSessionID.Load()
	if v == nil {
		return ""
	}
	return v.(string)
}

func (app *App) ActiveAgent() agent.Service {
	if len(app.PrimaryAgentKeys) == 0 {
		return app.activeAgent
	}
	name := app.PrimaryAgentKeys[app.ActiveAgentIdx]
	return app.PrimaryAgents[name]
}

// ResolveSessionAgent returns the primary agent a session should run under:
// the one persisted on the session (see session.Service.SetAgentName) when it
// is still a registered primary agent, otherwise the process-wide active
// agent. A persisted name that is no longer registered logs a warning.
func (app *App) ResolveSessionAgent(ctx context.Context, sessionID string) (config.AgentName, agent.Service) {
	if sessionID != "" && app.Sessions != nil {
		if sess, err := app.Sessions.Get(ctx, sessionID); err == nil && sess.AgentName != "" {
			name := config.AgentName(sess.AgentName)
			if ag, ok := app.PrimaryAgents[name]; ok && ag != nil {
				return name, ag
			}
			logging.Warn("Session agent is not a registered primary agent, using the active agent",
				"session_id", sessionID, "agent", sess.AgentName, "active", app.ActiveAgentName())
		}
	}
	return app.ActiveAgentName(), app.ActiveAgent()
}

// AgentForSession returns the agent a session should run under; see
// ResolveSessionAgent.
func (app *App) AgentForSession(ctx context.Context, sessionID string) agent.Service {
	_, ag := app.ResolveSessionAgent(ctx, sessionID)
	return ag
}

func (app *App) ActiveAgentName() config.AgentName {
	if len(app.PrimaryAgentKeys) == 0 {
		return config.AgentCoder
	}
	return app.PrimaryAgentKeys[app.ActiveAgentIdx]
}

func (app *App) SwitchAgent() config.AgentName {
	if len(app.PrimaryAgentKeys) <= 1 {
		return app.ActiveAgentName()
	}
	app.ActiveAgentIdx = (app.ActiveAgentIdx + 1) % len(app.PrimaryAgentKeys)
	name := app.PrimaryAgentKeys[app.ActiveAgentIdx]
	app.activeAgent = app.PrimaryAgents[name]
	return name
}

func (app *App) SwitchAgentReverse() config.AgentName {
	if len(app.PrimaryAgentKeys) <= 1 {
		return app.ActiveAgentName()
	}
	app.ActiveAgentIdx = (app.ActiveAgentIdx - 1 + len(app.PrimaryAgentKeys)) % len(app.PrimaryAgentKeys)
	name := app.PrimaryAgentKeys[app.ActiveAgentIdx]
	app.activeAgent = app.PrimaryAgents[name]
	return name
}

func (app *App) SetActiveAgent(agentID config.AgentName) error {
	for i, key := range app.PrimaryAgentKeys {
		if key == agentID {
			app.ActiveAgentIdx = i
			app.activeAgent = app.PrimaryAgents[key]
			return nil
		}
	}
	return fmt.Errorf("agent %q not found among primary agents", agentID)
}

func New(ctx context.Context, conn *sql.DB, cliSchema map[string]any, projectID string) (*App, error) {
	// Resolve once: session.NewService otherwise derives this internally, while
	// the durable flow store would incorrectly retain an empty project scope.
	if projectID == "" {
		projectID = db.GetProjectID(config.Get().WorkingDir)
	}
	q := db.NewQuerier(conn)
	sessions := session.NewService(q, projectID)
	messages := message.NewService(q, conn)
	files := history.NewService(q, conn)
	recaps := recap.NewService(q)
	reg := agentregistry.GetRegistry()
	perm := permission.NewPermissionService()
	lspSvc := NewLspService()
	mcpRegistry := agent.NewMCPRegistry(ctx, perm, reg)
	factory := agent.NewAgentFactory(sessions, messages, perm, files, lspSvc, reg, mcpRegistry)
	todoStore := todo.NewStore()
	factory.SetTodoStore(todoStore)
	flows := flow.NewService(sessions, messages, q, perm, factory)

	// Hook registry: reads the `hooks` block from .opencode.json on
	// every event fire (via config.Get()). The getter indirection
	// keeps internal/hooks decoupled from internal/config — same
	// pattern as bridge late-injection.
	if cwd, cwdErr := os.Getwd(); cwdErr == nil {
		hookReg := hooks.NewRegistry(func() map[string][]hooks.MatcherGroup {
			c := config.Get()
			if c == nil {
				return nil
			}
			return c.Hooks
		}, cwd)
		factory.SetHookRegistry(hookReg)
	} else {
		logging.Warn("Hook registry not installed: could not resolve project root", "error", cwdErr)
	}

	// Initialize cron service (unless disabled)
	var cronSvc cron.Service
	if os.Getenv("OPENCODE_DISABLE_CRON") == "" {
		cronSvc = cron.NewService(q)
		cronAdapter := cron.NewToolServiceAdapter(cronSvc)
		schedHelper := cron.NewScheduleHelper()
		factory.SetCronServices(cronAdapter, schedHelper)
	}

	// Initialize question service if enabled.
	// Three triggers (any one of them enables Questions):
	//   1. OPENCODE_ENABLE_QUESTION_TOOL env var (legacy TUI path)
	//   2. cfg.Router.QuestionMode is non-empty in .opencode.json (chat
	//      bridge needs Questions live to route platform-native UI back
	//      to agents — per the bridge-http-api + chat-bridge specs the
	//      questionMode field is the canonical gate for the in-process
	//      bridge, replacing the legacy env var)
	// The service must be injected into the factory before
	// InitPrimaryAgents so agents see the tool during tool resolution.
	var questionSvc question.Service
	appCfg := config.Get()
	enabledByEnv := os.Getenv("OPENCODE_ENABLE_QUESTION_TOOL") == "1" || os.Getenv("OPENCODE_ENABLE_QUESTION_TOOL") == "true"
	enabledByRouter := appCfg != nil && appCfg.Router != nil && appCfg.Router.QuestionMode != "" && appCfg.Router.QuestionMode != "disabled"
	if enabledByEnv || enabledByRouter {
		questionSvc = question.NewService()
		factory.SetQuestionService(questionSvc)
	}

	app := &App{
		FlowRuns:      flowrun.New(conn, q, projectID, string(config.Get().SessionProvider.Type)),
		flowProjectID: projectID,
		Sessions:      sessions,
		Messages:      messages,
		History:       files,
		Recaps:        recaps,
		Permissions:   perm,
		Registry:      reg,
		LspService:    lspSvc,
		PrimaryAgents: make(map[config.AgentName]agent.Service),
		MCPRegistry:   mcpRegistry,
		AgentFactory:  factory,
		Flows:         flows,
		flowQuery:     q,
		Crons:         cronSvc,
		Todos:         todoStore,
		Questions:     questionSvc,
		ctx:           ctx,
		queues:        make(map[string][]QueuedMessage),
		queueCancels:  make(map[string]context.CancelFunc),
	}

	session.SetDeleteHandler(sessions, app.handleSessionDelete)

	// Install the global background-task registry. EnqueueTaskCompletion
	// (used by bash run_in_background, task async, monitor, and the cron
	// migration) writes synthetic Assistant(ToolCall)+Tool(ToolResult) pairs
	// via the message service and auto-resumes the bound session if idle.
	// Output files live under `<data.dir>/tasks/`; orphans from prior runs
	// are swept at boot before any session activates.
	task.ResetGlobalRegistry()
	dataDir := func() string {
		if c := config.Get(); c != nil {
			return c.Data.Directory
		}
		return ""
	}
	taskReg := task.NewRegistry(dataDir)
	task.SetGlobalRegistry(taskReg)
	taskReg.SweepOrphans(dataDir())
	task.SetDeps(&taskDeps{app: app})

	app.initTheme()
	// start lsp in background
	go lspSvc.Init(ctx)

	if setter, ok := factory.(interface {
		SetTurnAdmission(func(context.Context, string) error)
	}); ok {
		setter.SetTurnAdmission(app.admitSessionTurn)
	}
	if setter, ok := factory.(interface{ SetFlowSubmitter(tools.FlowSubmitter) }); ok {
		setter.SetFlowSubmitter(app.submitOrdinaryFlow)
	}
	primaryAgents, err := factory.InitPrimaryAgents(ctx, cliSchema)
	if err != nil {
		return nil, err
	}
	for _, primaryAgent := range primaryAgents {
		app.PrimaryAgents[primaryAgent.AgentID()] = primaryAgent
		app.PrimaryAgentKeys = append(app.PrimaryAgentKeys, primaryAgent.AgentID())
	}
	// Default to coder agent if it exists, otherwise fall back to the first agent
	if _, ok := app.PrimaryAgents[config.AgentCoder]; ok {
		for i, key := range app.PrimaryAgentKeys {
			if key == config.AgentCoder {
				app.ActiveAgentIdx = i
				app.activeAgent = app.PrimaryAgents[key]
				break
			}
		}
	} else if len(primaryAgents) > 0 {
		app.activeAgent = primaryAgents[0]
	}

	// Create and start the cron scheduler after primary agents are ready
	if cronSvc != nil {
		taskTool := agent.NewAgentTool(sessions, perm, reg, factory, "", nil)
		taskRunner := cron.NewTaskToolRunner(taskTool)
		busyChecker := cron.NewAppBusyChecker(
			func(sessionID string) bool {
				activeAgent := app.ActiveAgent()
				if activeAgent == nil {
					return false
				}
				return activeAgent.IsSessionBusy(sessionID)
			},
			func(sessionID string) bool {
				activeAgent := app.ActiveAgent()
				if activeAgent == nil {
					return true
				}
				return activeAgent.TryLockSession(sessionID)
			},
			func(sessionID string) {
				activeAgent := app.ActiveAgent()
				if activeAgent == nil {
					return
				}
				activeAgent.UnlockSession(sessionID)
			},
		)
		// The TUI wires the active-session provider via
		// scheduler.SetActiveSessionProvider once it has been constructed.
		scheduler := cron.NewScheduler(cronSvc, messages, sessions, perm, busyChecker, nil, taskRunner)
		app.CronScheduler = scheduler

		// Pin scheduling to a single opencode process per database. Without
		// this, two processes (e.g. `opencode serve` + `opencode` TUI) tick
		// every second and race on ClaimForFiring; whichever wins runs the
		// job, which means a TUI process can claim a cron whose session is
		// bridge-bound and then defer it forever (no bridge resolver in this
		// process) or pop a permission dialog the chat user cannot see.
		// First process to start wins; followers retry every 5s and take
		// over on leader exit. Construction failure is non-fatal so a
		// misconfigured deployment still falls back to the legacy
		// every-process-ticks behaviour rather than disabling cron outright.
		cfg := config.Get()
		if cfg != nil {
			lock, err := cron.NewLeaderLock(cfg.SessionProvider.Type, cfg.Data.Directory, projectID, conn)
			if err != nil {
				logging.Warn("Cron leader lock disabled (continuing without single-process pinning)", "error", err)
			} else {
				scheduler.SetLeaderLock(lock)
			}
		}

		scheduler.Start(ctx)
	}

	return app, nil
}

// handleSessionDelete is session.Service's single delete hook: flow
// bookkeeping (handleFlowSessionDelete), then, only if that succeeds, release
// the root's maxParallelTasks limiter (agent.ForgetSessionTaskLimit). The
// limiter is keyed by root ID, so only a whole-tree delete drops it.
func (app *App) handleSessionDelete(ctx context.Context, request session.DeleteRequest, mutate func(db.Querier) error) error {
	if err := app.handleFlowSessionDelete(ctx, request, mutate); err != nil {
		return err
	}
	if request.Tree {
		rootID := request.RootSessionID
		if rootID == "" {
			rootID = request.SessionID
		}
		agent.ForgetSessionTaskLimit(rootID)
	}
	return nil
}

// initTheme sets the application theme based on the configuration
func (app *App) initTheme() {
	cfg := config.Get()
	if cfg == nil || cfg.TUI.Theme == "" {
		return
	}

	err := theme.SetTheme(cfg.TUI.Theme)
	if err != nil {
		logging.Warn("Failed to set theme from config, using default theme", "theme", cfg.TUI.Theme, "error", err)
	} else {
		logging.Debug("Set theme from config", "theme", cfg.TUI.Theme)
	}
}

// Shutdown performs a clean shutdown of the application
func (app *App) Shutdown() {
	app.ShutdownFlows(5 * time.Second)
	app.ShutdownQueues()
	if app.CronScheduler != nil {
		app.CronScheduler.Stop()
	}
	// Reset the task registry singleton so a fresh test run / embedded
	// re-init (rare) sees a clean slate. Production processes shut down the
	// whole binary so this is mostly defensive.
	task.ResetGlobalRegistry()
	if app.Messages != nil {
		app.Messages.Shutdown()
	}
	tools.CleanupTempDir()
	app.shutdownMCP(5 * time.Second)
	app.LspService.Shutdown(context.Background())
}

// shutdownMCP closes the pooled MCP clients, giving stdio servers up to
// budget to exit or be signalled (see mcpClientPool).
func (app *App) shutdownMCP(budget time.Duration) {
	if app.MCPRegistry == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	app.MCPRegistry.Shutdown(ctx)
}

// ForceShutdown performs an aggressive shutdown for non-interactive mode
func (app *App) ForceShutdown() {
	app.ShutdownFlows(time.Second)
	logging.Info("Starting force shutdown")
	if app.CronScheduler != nil {
		app.CronScheduler.Stop()
	}
	if app.Messages != nil {
		app.Messages.Shutdown()
	}
	tools.CleanupTempDir()
	app.shutdownMCP(time.Second)
	app.LspService.ForceShutdown()
	app.forceKillAllChildProcesses()
	logging.Info("Force shutdown completed")
}

// taskDeps adapts the App's session-aware services into the small Deps
// interface required by internal/task. This adapter exists to avoid an
// import cycle between internal/task and internal/message / internal/llm/agent:
// task can't import message (message → tools, tools → task would cycle), so
// the adapter translates the task package's message-shape-agnostic
// SyntheticPair into the concrete message.CreateMessageParams shape on the
// way through.
type taskDeps struct {
	app *App
}

func (d *taskDeps) WritePair(ctx context.Context, sessionID string, p task.SyntheticPair) error {
	assistant := message.CreateMessageParams{
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.ToolCall{
				ID:       p.AssistantToolCallID,
				Name:     p.AssistantToolName,
				Input:    p.AssistantInput,
				Type:     "tool_use",
				Finished: true,
			},
		},
		Synthetic: true,
	}
	tool := message.CreateMessageParams{
		Role: message.Tool,
		Parts: []message.ContentPart{
			message.ToolResult{
				Type:       message.ToolResultTypeText,
				ToolCallID: p.ToolToolCallID,
				Name:       p.ToolName,
				Content:    p.ToolContent,
			},
		},
		Synthetic: true,
	}
	_, _, err := d.app.Messages.CreatePair(ctx, sessionID, assistant, tool)
	return err
}

func (d *taskDeps) IsSessionBusy(sessionID string) bool {
	if d.app.FlowBusy(sessionID) {
		return true
	}
	if d.app.FlowRuns != nil && d.app.Sessions != nil && d.app.flowQuery != nil {
		// Flow-step completion belongs to its runner, even between turns. Never
		// restart a finished step as an unrelated ordinary agent turn.
		_, owned, err := d.app.SessionFlowConversation(context.Background(), sessionID)
		if owned || err != nil {
			return true
		}
	}
	// Process-wide truth: the session may be run by a per-step flow agent
	// instance the active/primary agent knows nothing about (GENAI-239).
	return agent.SessionBusy(sessionID)
}

// ResumeSession kicks off a fresh agent.Run with empty content on the bound
// session. The empty content signals the agent that the next turn's input is
// the just-written synthetic ToolResult. The call is fire-and-forget — we
// drain the events channel in a goroutine so the agent's panic-recover path
// can complete and release the busy lock. requester (the spawning turn's,
// carried on the task) keeps the resumed turn's telemetry attributed, and
// jobArgs keep its MCP flowArgHeaders stamped.
func (d *taskDeps) ResumeSession(sessionID, requester string, jobArgs map[string]any) {
	if d.IsSessionBusy(sessionID) {
		return
	}
	ag := d.app.AgentForSession(context.Background(), sessionID)
	if ag == nil {
		return
	}
	if !daemonmode.Process.Start() {
		return
	}
	go func() {
		defer daemonmode.Process.Done()
		defer logging.RecoverPanic("task.ResumeSession", nil)
		ctx := tools.WithRequester(context.Background(), requester)
		ctx = tools.WithJobArgs(ctx, jobArgs)
		events, err := ag.Run(ctx, sessionID, "", 0)
		if err != nil {
			logging.Warn("task: auto-resume run failed", "session", sessionID, "err", err)
			return
		}
		// Drain the channel — Run sends exactly one terminal event then
		// closes. We don't care about the result here; downstream consumers
		// (TUI, bridge) observe via the message broker.
		for range events {
		}
	}()
}

// forceKillAllChildProcesses kills all child processes of the current process
func (app *App) forceKillAllChildProcesses() {
	currentPID := os.Getpid()

	cmd := exec.Command("pgrep", "-P", strconv.Itoa(currentPID))
	cmd.Env = toolenv.Environ()
	output, err := cmd.Output()
	if err != nil {
		return
	}

	pidStrings := strings.FieldsSeq(string(output))
	for pidStr := range pidStrings {
		if pid, err := strconv.Atoi(pidStr); err == nil {
			process, err := os.FindProcess(pid)
			if err == nil {
				logging.Debug("Force killing child process", "pid", pid)
				process.Kill()
			}
		}
	}
}
