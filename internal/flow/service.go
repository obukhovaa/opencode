package flow

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	agentregistry "github.com/opencode-ai/opencode/internal/agent"
	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/contextfile"
	"github.com/opencode-ai/opencode/internal/db"
	"github.com/opencode-ai/opencode/internal/langfuse"
	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/opencode-ai/opencode/internal/llm/provider"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/llm/tools/shell"
	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/permission"
	"github.com/opencode-ai/opencode/internal/pubsub"
	"github.com/opencode-ai/opencode/internal/question"
	"github.com/opencode-ai/opencode/internal/session"
)

type FlowStatus string

const (
	FlowStatusRunning         FlowStatus = "running"
	FlowStatusCompleted       FlowStatus = "completed"
	FlowStatusFailed          FlowStatus = "failed"
	FlowStatusPostponed       FlowStatus = "postponed"
	FlowStatusWaitingForInput FlowStatus = "waiting_for_input"
	// FlowStatusRetrying is an IN-FLIGHT signal, never a persisted row: the
	// step declared an output schema, the agent's turn ended without a
	// struct_output call, and the engine is spending its one bounded
	// re-prompt. Emitted so an orchestrator (c2-agent, a k8s Job tailing
	// /event) can see the recovery happen instead of inferring it from a gap
	// in the timing. The API runner translates it into flow.step.retrying.
	FlowStatusRetrying FlowStatus = "retrying"
)

type FlowState struct {
	SessionID      string
	RootSessionID  string
	FlowID         string
	StepID         string
	Status         FlowStatus
	Args           map[string]any
	Output         string
	IsStructOutput bool
	Iteration      int
	CreatedAt      int64
	UpdatedAt      int64
	// WaitingTarget carries the resolved interaction.target peers when
	// Status == FlowStatusWaitingForInput. It is emitted exactly once per
	// interactive step, immediately after the bridge bind succeeds and
	// before agent.Run begins. Consumers (API runner) translate this into
	// the flow.waiting_for_input SSE event.
	WaitingTarget []bridge.PeerRef
	// Model is the id of the model the step's agent runs on, set on every
	// state published after NewAgent (see withStepModel); empty on states
	// published before it and on rows read back from the database.
	Model string
	// BestEffort mirrors Step.BestEffort on every state the step publishes.
	BestEffort bool
}

// stepModelKey carries the step's resolved model id on runStep's ctx from
// NewAgent on, so every state built from that ctx — including those built by
// handleStepError, the transient-postpone park and the struct_output retry
// signal — reports it without each call site threading it through.
type stepModelKey struct{}

func withStepModel(ctx context.Context, model models.ModelID) context.Context {
	return context.WithValue(ctx, stepModelKey{}, string(model))
}

// stepModelFrom returns the model withStepModel recorded on ctx, or "".
func stepModelFrom(ctx context.Context) string {
	model, _ := ctx.Value(stepModelKey{}).(string)
	return model
}

// AgentProvider interface removed — use agentpkg.AgentFactory directly.

// RunOptions configures one Service.RunWithOptions call.
type RunOptions struct {
	PromptShell func(context.Context, string) (string, error)
	// Scoped storage and conversation ancestry for session-owned flow runs.
	Querier                 db.QuerierWithTx
	SessionRootID           string
	RuntimeJobArgs          map[string]any
	ConversationInteraction bool
	BeforeResolvedStep      func(context.Context, Step, string, map[string]any) error
	ResolveStepPrompt       func(context.Context, Step) (string, error)

	// Definition and RootSessionID attach a durable dynamic plan to a chat root.
	Definition         *Flow
	DefinitionSnapshot func() *Flow
	RootSessionID      string
	BeforeStep         func(context.Context, *Step, map[string]any) (context.Context, error)
	MaxParallel        int
	Attended           bool

	// Fresh is the hard reset: every flow_states row and the whole session
	// tree are deleted before the flow starts from step 0 (`fresh` on
	// POST /flow/run, `-D` on the CLI).
	Fresh bool
	// RecoverRunning tells the runtime that no other process owns this
	// flow's `running` rows: the process that was executing them is dead —
	// an orchestrator watched its pod get OOM-killed, evicted or deadline-
	// killed mid-step — so they are crash-recovery work. The gate then
	// skips the replay-only path it takes for a `running` row (which
	// assumes a live owner) and resumes each running step in its own
	// session, with its persisted args and iteration, so pushed-but-
	// unfinished work is continued rather than lost (GENAI-352; openspec
	// flow-runtime-resume).
	RecoverRunning bool
	// StartAt names the step this invocation enters first, instead of the
	// flow's first step. Every step the flow reaches before it must have an
	// entry in DoneSteps; those steps are recorded as completed with the
	// supplied outputs and never run. Refused when the flow has work to
	// resume (unless Fresh) and with RecoverRunning. See the
	// flow-start-at-step spec.
	StartAt string
	// DoneSteps supplies, per step id, the output of a step StartAt treats as
	// done: a JSON object for a step that declares output.schema (merged into
	// args like its struct_output would be), text otherwise.
	DoneSteps map[string]any
	// PresentSteps supplies, per interactive step id, an output and a
	// question about it that the step asks on its first entry in this
	// invocation, with no model call; only the question is posted. Accepting
	// completes the step with that output; any other answer runs the step's
	// agent as usual, told the output, the question and the answer. A first
	// entry that resumes the step's unfinished row from an earlier
	// invocation (running, postponed, waiting_for_input, failed and resumed,
	// or a self-loop's pending iteration) asks nothing and runs the agent.
	PresentSteps map[string]PresentedStep
}

type Service interface {
	pubsub.Suscriber[FlowState]
	Run(ctx context.Context, sessionPrefix string, flowID string, args map[string]any, fresh bool) (<-chan agentpkg.AgentEvent, <-chan *FlowState, error)
	// RunWithOptions is Run with the full option set; Run is the
	// back-compat shim passing RunOptions{Fresh: fresh}.
	RunWithOptions(ctx context.Context, sessionPrefix string, flowID string, args map[string]any, opts RunOptions) (<-chan agentpkg.AgentEvent, <-chan *FlowState, error)
}

type service struct {
	*pubsub.Broker[FlowState]
	sessions    session.Service
	messages    message.Service
	querier     db.QuerierWithTx
	permissions permission.Service
	agents      agentpkg.AgentFactory

	interactiveHook InteractiveHook // nil → uses nopInteractiveHook (fail-fast)
	promptResolver  PromptResolver  // nil → uses the global Langfuse prompt client
	supersedeWait   time.Duration   // how long a re-entered step waits for the pass it replaced
}

// PromptResolver resolves a step's langfusePromptPath to prompt text.
//
// An interface rather than a direct call into internal/langfuse so the flow
// engine's tests can drive prompt-referencing steps without a Langfuse
// backend, mirroring InteractiveHook. Production wiring needs no injection:
// the default resolver reads the process-global prompt client.
type PromptResolver interface {
	ResolvePrompt(ctx context.Context, path, label string) (string, error)
}

// SetPromptResolver overrides the Langfuse-backed prompt resolver.
//
// Tests only, and it must be called before the service starts running steps:
// promptResolverOrDefault reads the field from every runStep goroutine and
// this write is unsynchronised. Production needs no injection at all — the
// default resolver reads the process-global client that cmd/root.go,
// cmd/serve.go and cmd/acp.go initialise. There is deliberately no exported
// setter interface (the InteractiveHookSetter analogue) because nothing
// outside this package has any reason to swap the resolver.
func (s *service) SetPromptResolver(r PromptResolver) {
	s.promptResolver = r
}

// langfusePromptResolver adapts the global Langfuse prompt client to
// PromptResolver.
type langfusePromptResolver struct{}

func (langfusePromptResolver) ResolvePrompt(ctx context.Context, path, label string) (string, error) {
	resolved, err := langfuse.GetPrompts().Resolve(ctx, path, label)
	if err != nil {
		return "", err
	}
	// Log the version here rather than in resolveStepPrompt: it is the one
	// place that has it, and without it "which prompt produced this run" is
	// unanswerable for a feature whose whole point is editing prompts out
	// of band.
	logging.Info("Resolved flow step prompt from Langfuse",
		"path", resolved.Path, "label", resolved.Label, "version", resolved.Version)
	return resolved.Text, nil
}

func (s *service) promptResolverOrDefault() PromptResolver {
	if s.promptResolver != nil {
		return s.promptResolver
	}
	return langfusePromptResolver{}
}

// resolveStepPrompt returns the step's prompt text: the inline one verbatim,
// or the Langfuse-managed one fetched by path.
//
// The error path is deliberately terminal — there is no fall back to an
// inline default, because a step that declares a reference has no inline
// prompt to fall back to (validateStepPromptSource guarantees it). Running
// the agent on an empty prompt would burn a model call and produce output
// that routes the flow somewhere arbitrary. Resilience lives one level down
// instead, in the prompt client's serve-stale-on-error cache.
func (s *service) resolveStepPrompt(ctx context.Context, step Step) (string, error) {
	if opts, ok := ctx.Value(sessionRunOptionsKey{}).(RunOptions); ok && opts.ResolveStepPrompt != nil {
		return opts.ResolveStepPrompt(ctx, step)
	}
	// Trimmed, to agree with validateStepPromptSource: it treats a
	// whitespace-only path as absent, so an untrimmed check here would send
	// "  " to the client and fail the step at run time over a key
	// validation had already decided was not a reference.
	path := strings.TrimSpace(step.LangfusePromptPath)
	if path == "" {
		return step.Prompt, nil
	}
	text, err := s.promptResolverOrDefault().ResolvePrompt(ctx, path, step.LangfusePromptLabel)
	if err != nil {
		return "", fmt.Errorf("step %q: resolving langfusePromptPath %q: %w", step.ID, path, err)
	}
	logging.Debug("Resolved flow step prompt from Langfuse",
		"step", step.ID, "path", step.LangfusePromptPath, "label", step.LangfusePromptLabel, "prompt_length", len(text))
	return text, nil
}

// SetInteractiveHook installs the chat-bridge hook used by
// interactive: true steps. cmd/serve.go injects the bridge service's
// implementation; tests and headless flows that never enter interactive
// steps can leave this unset.
func (s *service) SetInteractiveHook(h InteractiveHook) {
	s.interactiveHook = h
}

// interactiveHookOrNop returns the configured hook or a fail-fast stub.
// The flow engine calls this every time an interactive step starts.
func (s *service) interactiveHookOrNop() InteractiveHook {
	if s.interactiveHook != nil {
		return s.interactiveHook
	}
	return nopInteractiveHook{}
}

// SetInteractiveHook on the Service interface (for callers that hold
// only the interface). Forwards to the concrete service. Use this from
// cmd/serve.go where we have a flow.Service interface but need to wire
// the bridge hook.
type InteractiveHookSetter interface {
	SetInteractiveHook(h InteractiveHook)
}

func NewService(
	sessions session.Service,
	messages message.Service,
	querier db.QuerierWithTx,
	permissions permission.Service,
	agents agentpkg.AgentFactory,
) Service {
	return &service{
		Broker:      pubsub.NewBroker[FlowState](),
		sessions:    sessions,
		messages:    messages,
		querier:     querier,
		permissions: permissions,
		agents:      agents,

		supersedeWait: defaultSupersedeWait,
	}
}

type stepWork struct {
	step     Step
	args     map[string]any
	prevStep *FlowState
	postpone bool
	// cycle set to true when the routing rule that produced this stepWork
	// declared `cycle: true`. It bypasses the diamond-convergence guard so
	// legitimate re-entries (e.g. verify → implement → verify) admit the
	// second implement schedule instead of dropping it as convergence.
	cycle bool
	// fallback set to true when this stepWork was enqueued by a failing
	// step's `fallback.to`. Like cycle it bypasses the convergence guard
	// (an escalation target may legitimately have run before in this
	// invocation) and gets the cycle iteration bump, but it is tracked
	// separately so Run can bound it: rule cycles are bounded by the
	// author's own `${step.iteration}` / `maxIterations` predicates,
	// whereas a fallback edge has no predicate — the only thing that stops
	// `a --fallback--> b --cycle--> a` with an always-failing `a` is the
	// per-run FlowSpec.MaxFallbackEntries cap enforced in Run.
	fallback bool
	// resumed is set by the resume planner (collectResumableSteps) on work
	// that continues the step's own unfinished row from an earlier run: a
	// running, waiting_for_input or failed row it re-enters, a postponed
	// row, or the next iteration of a completed self-loop. A presented step
	// so marked runs its agent instead of asking again (CD-5359).
	//
	// It is decided here, and not from the row runStep reads at its
	// entry-time write, because the planner walks the rows as they stood
	// before this run wrote anything. By the time runStep reads, the
	// initial-state loop in RunWithOptions has already set every initial
	// step's row to `running`, so that read cannot tell a resumed step from
	// step 0 of a new run or of a restart.
	resumed   bool
	iteration int
}

func (s *service) Run(ctx context.Context, sessionPrefix string, flowID string, args map[string]any, fresh bool) (<-chan agentpkg.AgentEvent, <-chan *FlowState, error) {
	return s.RunWithOptions(ctx, sessionPrefix, flowID, args, RunOptions{Fresh: fresh})
}

// RunWithOptions executes flowID for sessionPrefix. See RunOptions.
func (s *service) RunWithOptions(ctx context.Context, sessionPrefix string, flowID string, args map[string]any, opts RunOptions) (<-chan agentpkg.AgentEvent, <-chan *FlowState, error) {
	if opts.Querier != nil {
		local := *s
		local.querier = opts.Querier
		opts.Querier = nil
		return local.RunWithOptions(ctx, sessionPrefix, flowID, args, opts)
	}
	ctx = context.WithValue(ctx, sessionRunOptionsKey{}, opts)
	fresh := opts.Fresh
	f := opts.Definition
	var err error
	if f == nil {
		f, err = Get(flowID)
	} else {
		err = validateFlow(f)
	}
	if err != nil {
		return nil, nil, err
	}
	if f.Disabled {
		return nil, nil, fmt.Errorf("%w: %s", ErrFlowDisabled, flowID)
	}

	if errArgs := validateArgs(args, f.Spec.Args); errArgs != nil {
		return nil, nil, fmt.Errorf("invalid flow args: %w", errArgs)
	}

	start, err := planStart(f, args, opts)
	if err != nil {
		return nil, nil, err
	}
	if start != nil && len(start.presented) > 0 && s.agents.QuestionService() == nil {
		return nil, nil, fmt.Errorf("%w: presentSteps needs the question service, which is not enabled", ErrInvalidStartOptions)
	}
	if start != nil {
		ctx = withPresentations(ctx, start.presented)
	}

	// The run's own args, as the caller supplied them, ride on ctx for every
	// step: MCP flowArgHeaders are stamped from them, never from step args
	// (which struct output can grow) or persisted rows.
	if opts.RuntimeJobArgs != nil {
		ctx = tools.WithJobArgs(ctx, opts.RuntimeJobArgs)
	} else {
		ctx = tools.WithJobArgs(ctx, args)
	}
	ctx = context.WithValue(ctx, dynamicAttendedKey{}, opts.Attended)
	if opts.DefinitionSnapshot != nil {
		ctx = context.WithValue(ctx, dynamicDefinitionKey{}, opts.DefinitionSnapshot)
	}

	if sessionPrefix == "" {
		var prefixErr error
		sessionPrefix, prefixErr = resolveSessionPrefix(f.Spec.Session.Prefix, args)
		if prefixErr != nil {
			return nil, nil, fmt.Errorf("resolving session prefix: %w", prefixErr)
		}
	}
	// Session IDs travel as single URL path segments downstream
	// (`GET /session/{sessionID}` and friends), so the "/" in a
	// namespaced custom-path flow ID must not leak into them. All
	// session-ID construction sites in this function use the folded
	// form; shared (slash-free) flow IDs pass through unchanged.
	sessionFlowID := sessionSafeFlowID(flowID)
	rootSessionID := fmt.Sprintf("%s-%s-%s", sessionPrefix, sessionFlowID, f.Spec.Steps[0].ID)
	if opts.RootSessionID != "" {
		rootSessionID = opts.RootSessionID
	}

	ctx = tools.WithFlowAgentScope(ctx, rootSessionID)
	existingStates, err := s.querier.ListFlowStatesByRootSession(ctx, rootSessionID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, fmt.Errorf("checking existing flow states: %w", err)
	}

	agentEvents := make(chan agentpkg.AgentEvent, 100)
	flowStates := make(chan *FlowState, 100)

	runLock, err := acquireRunOwnership(rootSessionID)
	if err != nil {
		replayOnly := !opts.Fresh && !opts.RecoverRunning
		hasLiveRow := false
		for _, row := range existingStates {
			if row.Status == string(FlowStatusRunning) {
				hasLiveRow = true
			}
		}
		if !replayOnly || !hasLiveRow {
			return nil, nil, fmt.Errorf("flow has a live owner: %w", err)
		}
	}
	handedOff := false
	defer func() {
		if !handedOff {
			_ = runLock.Release()
		}
	}()

	if fresh {
		if err := s.querier.DeleteFlowStatesByRootSession(ctx, rootSessionID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			logging.Warn("Failed to delete existing flow states", "error", err)
		}
		// Wipe the entire session tree in one shot. The first step is the
		// flow root, so DeleteTree removes every step session that shares
		// its root_session_id (plus FK-cascaded messages, files, recaps).
		if err := s.sessions.DeleteTree(ctx, rootSessionID); err != nil {
			logging.Debug("Could not delete session tree during fresh start", "session_id", rootSessionID, "error", err)
		}
		existingStates = nil
	}

	// A start-at run lays down its own done rows, so it must not land on
	// top of work a resume would continue: the two would disagree about
	// which steps ran. Fresh clears that work above; otherwise refuse.
	if start.startsAtStep() && hasResumableWork(existingStates, f, f.Spec.Session.ResumeOnFailure) {
		return nil, nil, fmt.Errorf("%w: startAt %q: the flow has work to resume; pass fresh to discard it", ErrInvalidStartOptions, start.startAt)
	}

	hasRunning := false
	for _, es := range existingStates {
		if es.Status == string(FlowStatusRunning) {
			hasRunning = true
			break
		}
	}
	// A `running` row normally means another process is executing the flow
	// right now (cross-process replay): fan the rows out and let it finish.
	// RecoverRunning is the caller asserting that owner is dead, so the
	// rows fall through to the resume gate below, where hasResumableWork
	// treats them as in-flight and the planner re-enters each running step
	// with its persisted args and iteration in its own session.
	if hasRunning && opts.RecoverRunning {
		logging.Info("Recovering running step(s) left by a dead process",
			"flow", flowID, "existing_steps", len(existingStates))
	}
	if hasRunning && !opts.RecoverRunning {
		go func() {
			defer close(agentEvents)
			defer close(flowStates)
			for _, es := range existingStates {
				state := dbFlowStateToFlowState(es, f.Spec.Steps)
				flowStates <- state
				s.Publish(pubsub.UpdatedEvent, *state)
			}
		}()
		return agentEvents, flowStates, nil
	}

	nextSteps := make(chan stepWork, len(f.Spec.Steps))
	var wg sync.WaitGroup
	startedSteps := &sync.Map{}

	// Resume vs restart gate. The discriminating property is whether
	// any existing flow_states row represents work still in flight —
	// crash recovery (`running`), explicit pause (`postponed`,
	// `waiting_for_input`), or opt-in retry-from-failure (`failed` when
	// flow.session.resume_on_failure is true). The gate ALSO walks the
	// rules of completed rows (using their persisted args+iteration) to
	// detect self-loop crash recovery — iter N completed with a
	// self-route but iter N+1's running row never landed. If nothing is
	// in flight and no completed row's rule walk produces a pending
	// target, the prior run terminated cleanly and a re-trigger must
	// re-execute the flow from step 0 against the current world.
	// Per-step sessions are NOT touched here — only `fresh=true` deletes
	// them (handled above). Step sessions persist across the restart so
	// the agent retains cumulative LLM context. See
	// openspec/specs/flow-runtime-resume for the full contract.
	var initialWork []stepWork
	if start.startsAtStep() {
		initialWork, err = s.recordCarriedSteps(ctx, f, start, sessionPrefix, sessionFlowID, rootSessionID, startedSteps, flowStates)
		if err != nil {
			return nil, nil, err
		}
	} else if !fresh && hasResumableWork(existingStates, f, f.Spec.Session.ResumeOnFailure) {
		stateMap := make(map[string]*FlowState, len(existingStates))
		for _, es := range existingStates {
			state := dbFlowStateToFlowState(es, f.Spec.Steps)
			stateMap[state.StepID] = state
		}
		visited := make(map[string]bool)
		logging.Info("Resuming flow from previous state",
			"flow", flowID,
			"existing_steps", len(existingStates),
			"resume_on_failure", f.Spec.Session.ResumeOnFailure)
		initialWork = s.collectResumableSteps(ctx, f, f.Spec.Steps[0], copyArgs(args), nil, stateMap, visited, startedSteps, flowStates)
		// Safety net: the gate uses each row's persisted args+iteration,
		// while collectResumableSteps walks rules with the CURRENT caller
		// args. A self-loop whose predicate depends on a caller arg that
		// changed between runs can produce a gate=true / planner=empty
		// mismatch — without this fallback the flow would close its
		// channels with no agent calls, silently no-op'ing the re-trigger.
		// Fall back to restart-from-step-0 to keep the runtime making
		// forward progress instead of returning the cited regression
		// shape ("zero LLM calls on retrigger").
		if len(initialWork) == 0 {
			logging.Warn("Resume planner produced no work; falling back to restart from step 0",
				"flow", flowID,
				"existing_steps", len(existingStates),
				"resume_on_failure", f.Spec.Session.ResumeOnFailure)
			// collectResumableSteps' skip-completed path stored every
			// visited completed step in `startedSteps` so downstream
			// convergence doesn't re-run a cached step. On fallback we
			// want a true restart from step 0, so swap in a fresh map —
			// the scheduler goroutine hasn't started yet and captures
			// `startedSteps` by closure, so reassignment is safe.
			startedSteps = &sync.Map{}
			initialWork = []stepWork{{step: f.Spec.Steps[0], args: copyArgs(args), iteration: 1}}
		}
	} else {
		// `fresh=true` zeroed existingStates above, so a non-empty slice
		// here implies fresh=false: this branch is the re-trigger
		// restart path. First-ever runs (empty slice) skip the log.
		if len(existingStates) > 0 {
			logging.Info("Restarting flow from step 0 (no in-progress state)",
				"flow", flowID,
				"existing_steps", len(existingStates),
				"resume_on_failure", f.Spec.Session.ResumeOnFailure)
		}
		initialWork = []stepWork{{step: f.Spec.Steps[0], args: copyArgs(args), iteration: 1}}
	}

	for _, w := range initialWork {
		stepSessionID := fmt.Sprintf("%s-%s-%s", sessionPrefix, sessionFlowID, w.step.ID)
		argsJSON, _ := marshalPersistedArgs(w.args)
		if existingFS, getErr := s.querier.GetFlowState(ctx, stepSessionID); getErr == nil {
			output := sql.NullString{}
			isStructOutput := false
			if existingFS.Status == string(FlowStatusPostponed) {
				output = existingFS.Output
				isStructOutput = existingFS.IsStructOutput
			}
			if _, err := s.querier.UpdateFlowState(ctx, db.UpdateFlowStateParams{
				Status:         string(FlowStatusRunning),
				Args:           sql.NullString{String: string(argsJSON), Valid: true},
				Output:         output,
				IsStructOutput: isStructOutput,
				Iteration:      int64(w.iteration),
				SessionID:      stepSessionID,
			}); err != nil {
				logging.Warn("Failed to update initial flow state", "session_id", stepSessionID, "error", err)
			}
		} else {
			if _, err := s.createStepRow(ctx, w.step, w.prevStep, db.CreateFlowStateParams{
				SessionID:      stepSessionID,
				RootSessionID:  rootSessionID,
				FlowID:         f.ID,
				StepID:         w.step.ID,
				Status:         string(FlowStatusRunning),
				Args:           sql.NullString{String: string(argsJSON), Valid: true},
				IsStructOutput: false,
				Iteration:      int64(w.iteration),
			}); err != nil {
				logging.Warn("Failed to create initial flow state", "session_id", stepSessionID, "error", err)
			}
		}
	}

	for _, w := range initialWork {
		wg.Add(1)
		nextSteps <- w
	}

	// Per-run count of fallback-origin arrivals per target step id, read
	// and written only by the scheduler goroutine below (the single
	// consumer of nextSteps), so no locking is needed — unlike
	// startedSteps, nothing touches it before that goroutine starts.
	var stepSlots chan struct{}
	if opts.MaxParallel > 0 {
		stepSlots = make(chan struct{}, opts.MaxParallel)
	}
	fallbackEntries := make(map[string]int, len(f.Spec.Steps))
	maxFallbackEntries := f.Spec.EffectiveMaxFallbackEntries()
	passes := stepPasses{}

	go func() {
		for work := range nextSteps {
			stepSessionID := fmt.Sprintf("%s-%s-%s", sessionPrefix, sessionFlowID, work.step.ID)
			// Diamond-convergence guard: a step scheduled by multiple upstream
			// paths runs at most once per invocation. Three exemptions:
			//   1. Self-loops (step routes to itself, non-postpone): arrive
			//      sequentially, the prior iteration's completion is what
			//      enqueues the next iteration.
			//   2. Postponed re-entry: postpone is an explicit external
			//      re-schedule, not a race.
			//   3. Explicit cycle rules (Rule.Cycle == true): the flow author
			//      declared "this route is a legitimate cycle back to a step
			//      that may have run before" — e.g. verify → implement →
			//      verify cycles. Without this the guard would silently drop
			//      the second `implement` schedule as diamond convergence
			//      (pre-fix bug: CD-4497 openspec-verify emitted verified=false,
			//      routed back to implement, engine dropped it → flow closed
			//      with drift unhealed; see openspec/specs/flow-runtime-cycles).
			//   4. Fallback arrivals (stepWork.fallback): an escalation the
			//      author asked for, never a racing duplicate — but its
			//      target can have run before in this invocation. Bounded
			//      separately by the maxFallbackEntries cap below, because
			//      unlike a cycle rule a fallback edge carries no predicate
			//      that could ever stop it.
			isSelfLoop := work.prevStep != nil && work.prevStep.StepID == work.step.ID
			bypass := isSelfLoop || work.postpone || work.cycle || work.fallback
			if !bypass {
				if _, loaded := startedSteps.LoadOrStore(work.step.ID, true); loaded {
					logging.Debug("Step already started, skipping (diamond convergence)", "step", work.step.ID)
					wg.Done() // balance the Add from sender
					continue
				}
			}

			// Cycle back-edge iteration bump. A rule marked cycle:true
			// carries the intent "re-enter a step that may have already
			// completed in this session" (verify → implement → verify …).
			// The default cross-step scheduling (see runStep line ~766)
			// resets nextIteration to 1 because most cross-step routes
			// are fresh entries — but for a cycle re-entry that resets
			// the target's own ${step.iteration}, so cap rules like
			// `${step.iteration} < 3` on the back-edge never fire and
			// the cycle runs unbounded. Look up the target step's prior
			// flow_state row (if any) and bump iteration to prior+1, so
			// the target's rules see the true cycle depth. On first-ever
			// entry (no row yet), the DB lookup misses and iteration
			// stays at whatever the sender set (typically 1). See
			// TestMultiStepCycle_IterationIncrements + the CD-4497
			// verify-loop postmortem in openspec/specs/flow-runtime-cycles.
			//
			// Fallback arrivals get the same bump: a fallback target that
			// already ran is being re-entered exactly like a cycle target,
			// and its own `${step.iteration}` predicates should see the true
			// depth (TestRunStep_FallbackReentersAfterCycle pins iteration 2
			// on the second escalation). A first-ever fallback entry still
			// starts at 1 because there is no prior row.
			if work.cycle || work.fallback {
				if fs, dbErr := s.querier.GetFlowState(ctx, stepSessionID); dbErr == nil && fs.Iteration >= 1 {
					work.iteration = int(fs.Iteration) + 1
				}
			}

			// Fallback re-entry cap — see FlowSpec.MaxFallbackEntries for the
			// contract. Counted per target step, per run, for fallback-origin
			// arrivals only; an admitted arrival counts, so with cap N the
			// step runs via fallback at most N times and the (N+1)th arrival
			// is refused here. The refusal is a real step failure (failed
			// flow state + error event), not a debug-log drop, and it never
			// enqueues more work — that is what terminates the loop.
			if work.fallback {
				fallbackEntries[work.step.ID]++
				if n := fallbackEntries[work.step.ID]; n > maxFallbackEntries {
					s.refuseFallbackEntry(ctx, f, work, stepSessionID, rootSessionID, n, maxFallbackEntries, agentEvents, flowStates)
					wg.Done() // balance the Add from sender
					continue
				}
			}

			// Going back while the step still runs: a cycle re-entry from
			// another step replaces every pass of the step that has not
			// ended. They share one agent session, so without this the new
			// pass is refused with ErrSessionBusy. A self-loop is exempt: it
			// is enqueued by the pass it follows, which has already reported
			// its outcome. So is a postponed entry: it only parks the step
			// and runs no agent.
			var earlier []*stepPass
			if work.cycle && !work.postpone && !isSelfLoop {
				earlier = passes.unfinished(stepSessionID)
			}
			for _, p := range earlier {
				if p.supersede() {
					logging.Info("Flow step entered again while running; stopping its earlier pass",
						"step", work.step.ID, "stopped_iteration", p.iteration)
				}
				// The earlier pass may not have written its row yet.
				work.iteration = max(work.iteration, p.iteration+1)
			}
			if len(earlier) > 0 {
				s.recordReentry(ctx, work, stepSessionID)
			}
			passCtx, pass := newStepPass(ctx, work.iteration)
			passes.add(stepSessionID, pass)

			go func(ctx context.Context, w stepWork, sessID string) {
				defer wg.Done()
				defer pass.finish()
				// Before taking a slot: the earlier pass may hold the last one.
				if len(earlier) > 0 {
					if waitErr := waitForPasses(ctx, w.step.ID, sessID, earlier, s.supersedeWait); waitErr != nil {
						if stepPassSuperseded(ctx) {
							return
						}
						s.ensureStepEntryRow(ctx, f, w.step, sessID, rootSessionID, w.args, w.iteration, w.prevStep)
						s.handleStepError(ctx, w.step, sessID, rootSessionID, f.ID, w.args, w.iteration, waitErr, &wg, agentEvents, flowStates, nextSteps, f)
						return
					}
				}
				if stepSlots != nil {
					select {
					case stepSlots <- struct{}{}:
						defer func() { <-stepSlots }()
					case <-ctx.Done():
						return
					}
				}
				if stepPassSuperseded(ctx) {
					return
				}
				stepCtx := context.WithValue(ctx, stepEntryKey{}, StepEntry{SessionID: sessID, Iteration: w.iteration})
				if opts.BeforeStep != nil {
					var hookErr error
					stepCtx, hookErr = opts.BeforeStep(stepCtx, &w.step, w.args)
					if hookErr != nil {
						s.ensureStepEntryRow(ctx, f, w.step, sessID, rootSessionID, w.args, w.iteration, w.prevStep)
						s.handleStepError(ctx, w.step, sessID, rootSessionID, f.ID, w.args, w.iteration, hookErr, &wg, agentEvents, flowStates, nextSteps, f)
						return
					}
				}
				runDefinition := f
				if opts.DefinitionSnapshot != nil {
					runDefinition = opts.DefinitionSnapshot()
				}
				s.runStep(stepCtx, runDefinition, w.step, sessID, rootSessionID, w.args, w.prevStep, &wg, agentEvents, flowStates, nextSteps, w.postpone, w.resumed, w.iteration)
			}(passCtx, work, stepSessionID)
		}
	}()

	handedOff = true
	go func() {
		wg.Wait()
		_ = runLock.Release()
		close(nextSteps)
		close(agentEvents)
		close(flowStates)
	}()

	return agentEvents, flowStates, nil
}

func (s *service) runStep(
	ctx context.Context,
	f *Flow,
	step Step,
	sessionID string,
	rootSessionID string,
	args map[string]any,
	prevState *FlowState,
	wg *sync.WaitGroup,
	agentEvents chan<- agentpkg.AgentEvent,
	flowStates chan<- *FlowState,
	nextSteps chan<- stepWork,
	postpone bool,
	resumed bool,
	iteration int,
) {
	if iteration < 1 {
		iteration = 1
	}
	stepVars := map[string]any{"iteration": iteration}

	// Everything below up to the entry-time write can fail without a model
	// call (agent id/model templating, NewAgent with its Langfuse-managed
	// agent prompt, the step's own Langfuse prompt). handleStepError records
	// such a failure by UPDATE-ing the step's row, so the row — and the
	// session it references — must exist before the first of them runs.
	if entryErr := s.ensureStepEntryRow(ctx, f, step, sessionID, rootSessionID, args, iteration, prevState); entryErr != nil {
		if db.IsForeignKeyViolation(entryErr, "fk_flow_states_session") {
			entryErr = fmt.Errorf("session %s no longer exists (deleted by a concurrent run sharing this session id?): %w", sessionID, entryErr)
		}
		s.handleStepError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration, fmt.Errorf("persisting flow state: %w", entryErr), wg, agentEvents, flowStates, nextSteps, f)
		return
	}

	// Agent id and model override both come from the step spec with
	// ${args.*}/${step.*} substitution, but they fail differently — see
	// resolveStepAgent / resolveStepModelOverride. Errors go through
	// handleStepError so the step's `fallback.to` fires like any other
	// pre-run failure.
	agentID, err := resolveStepAgent(step, args, stepVars)
	if err != nil {
		s.handleStepError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration, err, wg, agentEvents, flowStates, nextSteps, f)
		return
	}
	// An active model pool replaces the step's model override and records
	// its pick in args.pool.<step id> before anything renders the prompt.
	pick, err := resolveStepModelPool(step, args, stepVars, rootSessionID)
	if err != nil {
		s.handleStepError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration, err, wg, agentEvents, flowStates, nextSteps, f)
		return
	}
	recordPoolPick(args, step.ID, pick)
	var modelOverride agentpkg.ModelOverride
	if pick != nil {
		logging.Info("Model pool pick", "step", step.ID, "model", pick.Model, "effort", pick.Effort,
			"bucket", pick.Bucket, "shadow", pick.Shadow, "shadow_model", pick.ShadowModel)
		modelOverride = agentpkg.ModelOverride{Model: pick.Model, ReasoningEffort: pick.Effort}
	} else if modelOverride, err = resolveStepModelOverride(step, args, stepVars); err != nil {
		s.handleStepError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration, err, wg, agentEvents, flowStates, nextSteps, f)
		return
	}

	if options, ok := ctx.Value(sessionRunOptionsKey{}).(RunOptions); ok && options.BeforeResolvedStep != nil {
		if err := options.BeforeResolvedStep(ctx, step, agentID, args); err != nil {
			s.handleStepError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration, err, wg, agentEvents, flowStates, nextSteps, f)
			return
		}
	}
	var outputSchema map[string]any
	if step.Output != nil {
		outputSchema = step.Output.Schema
	}
	// Resolve interaction.target peers BEFORE NewAgent so the system
	// prompt's "## Reviewer details" section can include the mention
	// handle + channel + peerId. The actual bridge bind happens later
	// (after session resolution) — see OnInteractiveStepStart below —
	// but the resolver itself is pure and side-effect-free, so running
	// it twice (once here, once in the bind block) is safe. We could
	// hoist the second call out too, but that would tangle the bind
	// error-path with this one; better to keep both calls explicit.
	var boundPeers []bridge.PeerRef
	if step.Interactive {
		peers, resolveErr := resolveInteractionTarget(step.Interaction, args)
		if resolveErr != nil {
			s.handleStepError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration,
				fmt.Errorf("interactive step %q: %w", step.ID, resolveErr),
				wg, agentEvents, flowStates, nextSteps, f)
			return
		}
		boundPeers = peers
	}
	// Pass step.Interactive so the agent's system prompt gets the
	// multi-turn-friendly variant (see prompt.GetAgentPrompt). The
	// in-memory AgentInfo.Interactive + BoundPeers flow through to
	// prompt-shape selection. step.Context and the ${flow.id}/${flow.step}
	// template values ride the same per-call path — populated explicitly
	// from f.ID and step.ID because NewAgent is context-free and the
	// FlowIDContextKey/FlowStepIDContextKey ctx values are set later, on
	// the Run context, for telemetry only.
	// denyTools rides the ctx from here on: NewAgent builds the step's tool
	// set without the denied tools, subagents inherit the list through the
	// tool-call ctx, and the agent loop refuses a denied call at dispatch.
	ctx = tools.WithDeniedTools(ctx, step.DenyTools)
	// The listing scope follows the same path, resolved from the args as they
	// stand now so a team set by an earlier step applies from here on. It is
	// set even when unscoped, so a flow started from a scoped agent's tool
	// does not inherit that agent's scope.
	ctx = tools.WithListingScope(ctx, resolveStepListingScope(args))
	agentSvc, err := s.agents.NewAgent(ctx, agentID, outputSchema, step.ID, step.Interactive, boundPeers,
		step.Context, contextfile.TemplateVars{FlowID: f.ID, FlowStep: step.ID}, modelOverride)
	if err != nil {
		s.handleStepError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration, err, wg, agentEvents, flowStates, nextSteps, f)
		return
	}
	ctx = withStepModel(ctx, agentSvc.Model().ID)

	sess, err := s.resolveSession(ctx, step, sessionID, rootSessionID, prevState)
	if err != nil {
		s.handleStepError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration, fmt.Errorf("resolving session: %w", err), wg, agentEvents, flowStates, nextSteps, f)
		return
	}
	if attended, _ := ctx.Value(dynamicAttendedKey{}).(bool); attended {
		s.permissions.RemoveUnattendedSession(sess.ID)
		// Revoke the standalone runner's per-step auto-approval before linking
		// the TUI root. The root's own user-selected approval policy is preserved.
		if sess.ID != rootSessionID {
			s.permissions.RemoveAutoApproveSession(sess.ID)
			s.permissions.LinkSession(sess.ID, conversationRoot(ctx, rootSessionID))
		}
		s.permissions.MarkInteractiveSession(sess.ID)
		defer s.permissions.RemoveInteractiveSession(sess.ID)
	} else {
		s.permissions.AutoApproveSession(sess.ID)
		s.permissions.MarkUnattendedSession(sess.ID)
	}

	status := FlowStatusRunning
	if prevState != nil && postpone {
		status = FlowStatusPostponed
	}

	// Resolve the prompt source (inline, or fetched from Langfuse) BEFORE
	// substitution, so a managed prompt goes through exactly the same
	// ${args.…} / shell-markup / previous-output pipeline as an inline one.
	//
	// Skipped when the step is about to be parked: that path returns below
	// without ever using the prompt, so a fetch here buys nothing and can
	// only do harm — an unreachable Langfuse would route a postpone into
	// handleStepError and fail the flow on an attempt that does no model
	// work at all. The attempt that actually runs resolves it.
	stepPrompt := step.Prompt
	if status != FlowStatusPostponed {
		resolved, resolveErr := s.resolveStepPrompt(ctx, step)
		if resolveErr != nil {
			s.handleStepError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration, resolveErr, wg, agentEvents, flowStates, nextSteps, f)
			return
		}
		stepPrompt = resolved
	}

	// Only the template's own !`cmd` spans run; substituted values and command
	// output are never rescanned, so args can neither form nor alter a command.
	var prompt string
	if strings.Contains(stepPrompt, "!`") {
		render := func(text string) string { return substitutePrompt(text, args, stepVars) }
		if options, ok := ctx.Value(sessionRunOptionsKey{}).(RunOptions); ok && options.PromptShell != nil {
			var expansionErr error
			prompt, expansionErr = shell.ExpandMarkupAroundWithRunner(stepPrompt, render, func(command string) (string, error) { return options.PromptShell(ctx, command) })
			if expansionErr != nil {
				s.handleStepError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration, expansionErr, wg, agentEvents, flowStates, nextSteps, f)
				return
			}
		} else {
			prompt = shell.ExpandMarkupAround(ctx, stepPrompt, config.WorkingDirectory(), render)
		}
		logging.Debug("Flow step prompt after shell markup expansion", "step", step.ID, "prompt_length", len(prompt))
	} else {
		prompt = substitutePrompt(stepPrompt, args, stepVars)
	}
	// NOTE: Structured output referenced via template variables if needed
	if prevState != nil && prevState.Output != "" && !prevState.IsStructOutput {
		prompt = fmt.Sprintf("Previous step (%s) output:\n%s\n\n%s", prevState.StepID, prevState.Output, prompt)
	}

	// A superseded pass must not put its args and iteration back on the row the
	// newer pass owns. Parking is this pass's outcome; running is not.
	if stepPassSuperseded(ctx) || (status == FlowStatusPostponed && !settleStepPass(ctx, step.ID)) {
		return
	}

	argsJSON, _ := marshalPersistedArgs(args)
	existingFS, getErr := s.querier.GetFlowState(ctx, sessionID)

	// existingFS is this attempt's inbound row, captured here BEFORE the
	// entry-time write below blanks its output. On a resumed postpone that
	// write runs with status=running (the resume stepWork carries
	// postpone=false), so this is the only place the previous iteration's
	// struct output still exists — hand it to a park or the await is lost
	// (GENAI-230). Decided next to the read rather than at the park sites so
	// there is no window in which a caller could mistake the post-write row
	// for the snapshot.
	//
	// Hand it over ONLY when this attempt is the resume of this step's own
	// park, which is exactly the shape collectResumableSteps builds
	// (prevStep = the postponed row for the same step). Carrying
	// unconditionally would re-assert an unrelated earlier output — a step
	// re-entered through nextSteps or an in-process self-loop still has its
	// previous iteration's row — and a carried output that declares no build
	// reads downstream as "the await is over" rather than "no signal",
	// completing the very job this fix exists to keep alive. Carrying nothing
	// degrades to that "no signal" state, which is the safe side.
	var priorRow *db.FlowState
	if getErr == nil && prevState != nil &&
		prevState.StepID == step.ID && prevState.Status == FlowStatusPostponed {
		priorRow = &existingFS
	}

	var updatedAt int64
	if getErr == nil {
		output := sql.NullString{}
		isStructOutput := false
		if status == FlowStatusPostponed {
			output = existingFS.Output
			isStructOutput = existingFS.IsStructOutput
		}
		if state, stateErr := s.querier.UpdateFlowState(ctx, db.UpdateFlowStateParams{
			Status:         string(status),
			Args:           sql.NullString{String: string(argsJSON), Valid: true},
			Output:         output,
			IsStructOutput: isStructOutput,
			Iteration:      int64(iteration),
			SessionID:      sessionID,
		}); stateErr == nil {
			updatedAt = state.UpdatedAt
		} else {
			err = stateErr
		}
	} else {
		if state, stateErr := s.querier.CreateFlowState(ctx, db.CreateFlowStateParams{
			SessionID:      sessionID,
			RootSessionID:  rootSessionID,
			FlowID:         f.ID,
			StepID:         step.ID,
			Status:         string(status),
			Args:           sql.NullString{String: string(argsJSON), Valid: true},
			IsStructOutput: false,
			Iteration:      int64(iteration),
		}); stateErr == nil {
			updatedAt = state.CreatedAt
		} else {
			err = stateErr
		}
	}
	if err != nil {
		if db.IsForeignKeyViolation(err, "fk_flow_states_session") {
			// The step session was created moments ago (ensureStepEntryRow or
			// resolveSession), so a missing parent row means something deleted
			// it in between — in practice a concurrent run sharing this session
			// ID whose fresh start wiped the tree. Name that instead of surfacing a raw FK
			// error; do not re-create and retry, which would hide a collision
			// that is still corrupting the other run's state.
			err = fmt.Errorf("session %s no longer exists (deleted by a concurrent run sharing this session id?): %w", sessionID, err)
		}
		s.handleStepError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration, fmt.Errorf("persisting flow state: %w", err), wg, agentEvents, flowStates, nextSteps, f)
		return
	}

	runningState := &FlowState{
		SessionID:     sessionID,
		RootSessionID: rootSessionID,
		FlowID:        f.ID,
		StepID:        step.ID,
		Status:        status,
		Args:          copyArgs(args),
		Iteration:     iteration,
		UpdatedAt:     updatedAt,
		Model:         stepModelFrom(ctx),
		BestEffort:    step.BestEffort,
	}
	if status == FlowStatusPostponed && getErr == nil {
		runningState.Output = existingFS.Output.String
		runningState.IsStructOutput = existingFS.IsStructOutput
	}
	flowStates <- runningState
	s.Publish(pubsub.UpdatedEvent, *runningState)

	if status == FlowStatusPostponed {
		logging.Info("Step postponed for next execution", "step", step.ID)
		return
	}

	// Inject flow context for downstream telemetry (Langfuse trace naming + metadata)
	ctx = context.WithValue(ctx, tools.FlowIDContextKey, f.ID)
	ctx = context.WithValue(ctx, tools.FlowStepIDContextKey, step.ID)
	ctx = context.WithValue(ctx, tools.FlowStepIterationContextKey, iteration)
	suppliedArgs, _ := tools.JobArgsFromContext(ctx)
	ctx = withFlowArgs(ctx, withSuppliedTelemetryArgs(args, suppliedArgs))

	// DEBUG: trace interactive step path. Remove after diagnosing
	// flow.waiting_for_input non-emission.
	logging.Info("flow: step pre-interactive check",
		"step", step.ID, "interactive", step.Interactive,
		"has_interaction_block", step.Interaction != nil,
		"target", func() string {
			if step.Interaction != nil {
				return step.Interaction.Target
			}
			return ""
		}(),
		"hook_registered", s.interactiveHook != nil,
	)
	// Interactive bind: per the flow-api spec, on entering an interactive
	// step we resolve interaction.target from args and call the bridge's
	// InteractiveHook BEFORE agent.Run. Failure here fails the step fast.
	// The bind is automatically reversed in deferred Unbind below. Session-owned
	// bridge runs already have a durable conversation binding; rebinding each
	// step would steal that binding and lose subsequent replies.
	if step.Interactive && !conversationOwnsInteraction(ctx) {
		// Mark the session as interactively bound so the question tool
		// won't auto-approve away the human's chance to answer (see
		// permission.Service.MarkInteractiveSession + question tool's
		// auto-approve short-circuit guard).
		//
		// The mark MUST precede the bind and outlive the unbind: a pool
		// pod's bridge refuses any inbound for a bound session that is not
		// marked, and the bind is what makes the orchestrator
		// start forwarding. Binding first would refuse the step's first
		// legitimate reply.
		s.permissions.MarkInteractiveSession(sess.ID)
		// boundPeers was already resolved above (before NewAgent) so the
		// system prompt could include the "## Reviewer details" section.
		// Re-using the slice here keeps the bind call wire-compatible
		// without paying the resolve cost twice.
		if err := s.interactiveHookOrNop().OnInteractiveStepStart(ctx, sess.ID, boundPeers); err != nil {
			s.permissions.RemoveInteractiveSession(sess.ID)
			bindErr := fmt.Errorf("interactive step %q bind: %w", step.ID, err)
			// Park here rather than leaving it to handleStepError, which passes
			// priorRow=nil. That is correct only for call sites BEFORE the
			// entry-time write; this one is after it, so the row the park would
			// read for itself is already blanked and the await would be lost
			// (GENAI-230) — the same shape the doneRetry park guards.
			//
			// The bind error is a chat-platform error, not an LLM one, but it
			// reaches isTransientProviderError through the same message-substring
			// surface: a Slack rate limit arrives as "slack rate limit exceeded,
			// retry after 30s" (slack-go), which matches the "rate limit"
			// signature. Parking an interactive step over a chat-side rate limit
			// is the right outcome — it is exactly the transient-and-will-clear
			// case — but it must not cost the step's output on the way.
			if stepPostponesOnProviderError(step) && isTransientProviderError(bindErr) &&
				s.postponeStepForTransientError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration, bindErr, priorRow, flowStates) {
				return
			}
			s.handleStepError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration,
				bindErr, wg, agentEvents, flowStates, nextSteps, f)
			return
		}
		// Defer unbind so any return path (success, error, panic) unwinds
		// the binding. Use a fresh ctx so a cancelled parent doesn't
		// short-circuit the Unbind call. The marker is cleared only after
		// the unbind, mirroring the mark-before-bind order above.
		defer func() {
			unbindCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := s.interactiveHookOrNop().OnInteractiveStepComplete(unbindCtx, sess.ID); err != nil {
				logging.Warn("interactive step unbind failed", "step", step.ID, "err", err)
			}
			s.permissions.RemoveInteractiveSession(sess.ID)
		}()
		// Per the flow-api spec, emit the waiting_for_input transition
		// AFTER the bind succeeds and BEFORE agent.Run. The API runner
		// translates this FlowState into the flow.waiting_for_input SSE
		// event. We DO NOT persist this state — it's an in-flight signal
		// only, not a step terminal status.
		waitingState := &FlowState{
			SessionID:     sess.ID,
			RootSessionID: rootSessionID,
			FlowID:        f.ID,
			StepID:        step.ID,
			Status:        FlowStatusWaitingForInput,
			Args:          args,
			Iteration:     iteration,
			UpdatedAt:     time.Now().Unix(),
			WaitingTarget: boundPeers,
			Model:         stepModelFrom(ctx),
			BestEffort:    step.BestEffort,
		}
		flowStates <- waitingState
		s.Publish(pubsub.UpdatedEvent, *waitingState)
	}

	var result agentpkg.AgentEvent
	maxAttempts := 1
	retryDelay := 0
	if step.Fallback != nil {
		maxAttempts = 1 + step.Fallback.Retry
		retryDelay = step.Fallback.Delay
	}

	// A presented step (RunOptions.PresentSteps) asks its question before
	// any model call, on the session the bind above made interactive, so
	// the bridge relays it like the agent's own question. Accepting the
	// supplied output completes the step with it and no attempt runs; any
	// other answer hands the step to its agent with what was shown and
	// answered. Taken once per run: a later entry of the step runs as usual.
	//
	// An entry that resumes the step's own unfinished row from an earlier
	// run (resumed, see stepWork) runs the agent instead of asking. The
	// person may already have declined the output there and the agent begun
	// revising it; its session holds the revision prompt and their answer,
	// and asking the original question again would let an accept complete
	// the step with the output they asked to change (CD-5359). That entry
	// still takes the presentation: it is the step's first entry in this
	// run, so a self-loop or cycle back into the step later in the run must
	// run the agent too, as it would have had the earlier run not been
	// interrupted.
	if step.Interactive {
		if p, ok := takePresentation(ctx, step.ID); ok && resumed {
			logging.Info("Presented step resumes unfinished work; running its agent instead of asking again", "step", step.ID)
		} else if ok {
			answers, askErr := s.agents.QuestionService().Ask(ctx, sess.ID, []question.Prompt{p.question})
			if askErr != nil && ctx.Err() != nil {
				if interruptedByShutdown(ctx) {
					logging.Info("Flow step interrupted by process shutdown; leaving it running for recovery", "step", step.ID)
					return
				}
				// The run is unwinding. Record the failure on a fresh deadline,
				// as the failure path below does: with the cancelled ctx the
				// write fails, the row stays `running`, and the next trigger
				// replays it instead of running the flow.
				writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				s.handleStepError(writeCtx, step, sessionID, rootSessionID, f.ID, args, iteration,
					fmt.Errorf("presenting step %q: %w", step.ID, ctx.Err()), wg, agentEvents, flowStates, nextSteps, f)
				cancelWrite()
				return
			}
			if askErr == nil && p.accepted(answers) {
				logging.Info("Presented output accepted; step completes with no model call", "step", step.ID)
				result = presentedResult(p)
				maxAttempts = 0
			} else {
				logging.Info("Presented output not accepted; running the step's agent", "step", step.ID)
				prompt = presentedRevisionPrompt(p, answers, askErr != nil, prompt)
			}
		}
	}

	var lastErr error
	// structOutputRetried caps the missing-struct_output re-prompt at exactly
	// ONE per step — it is declared outside the fallback-attempt loop on
	// purpose, so a step with `fallback.retry` cannot multiply it.
	structOutputRetried := false
	// exhausted is the LAST turn-exhaustion this step suffered, held outside
	// the loop because lastErr is not a reliable carrier: every subsequent
	// attempt overwrites it (a provider error, an ErrSessionBusy lost to the
	// slot-release race, a step-timeout), and with it would go the only copy
	// of the cut-off run's report — the thing the fallback step needs most.
	// Holding it here also makes the two exemptions below ("did this step run
	// out of turns at any point?") independent of how the final attempt
	// happened to end, which is the question they actually mean to ask.
	var exhausted *turnsExhaustedError
	exhaustedAttempts := 0
	inputAttempts := stepInputAttempts{delivery: stepDeliveryFromContext(ctx)}
	for attempt := 0; attempt < maxAttempts; attempt++ {
		// A retry would run on the session the newer pass is waiting for.
		if stepPassSuperseded(ctx) {
			return
		}
		// The prompt a retry re-sends. Identical to the first attempt's
		// except after a turn exhaustion, where re-sending it verbatim is
		// actively misleading: the session tail is the forced max-turns
		// wrap-up ("Call struct_output now, do not reply with prose") plus
		// the document the agent dutifully produced, so the original prompt
		// arriving unchanged reads as "do the whole task again" and invites
		// either a redo or an immediate re-emission of the same document —
		// which lands as a NON-exhausted success and completes the step with
		// the same unfinished work, one attempt later. The nudge is what
		// makes "the agent continues where it stopped" true rather than
		// merely hoped for; cf. structOutputRetryPrompt, which exists for
		// the same reason on the re-prompt path.
		attemptPrompt := prompt
		if attempt > 0 {
			logging.Info("Retrying step", "step", step.ID, "attempt", attempt+1, "max", maxAttempts)
			if exhausted != nil {
				attemptPrompt = turnsExhaustedRetryPrompt(prompt)
			}
			if retryDelay > 0 {
				select {
				case <-ctx.Done():
					lastErr = ctx.Err()
					goto doneRetry
				case <-time.After(time.Duration(retryDelay) * time.Second):
				}
			}
		}

		{
			// Flow steps are non-interactive: RunWith holds the turn open
			// at the end of each agentic cycle until pending background
			// tasks (bash run_in_background, task async, monitor) reach
			// terminal state, so the step's struct_output reflects the
			// post-completion state rather than the immediate ack. See
			// openspec/specs/flow-runtime-resume.
			//
			// stepCtx applies the precedence chain:
			//   Step.Timeout > OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT > ctx unwrapped.
			//
			// An interactive step whose turn the person stopped
			// (agent.ErrTurnStopped) waits for their next message and runs
			// again on the same session inside runStepTurns: the stop is
			// neither a failed attempt nor a result.
			runOpts := agentpkg.RunOptions{NonInteractive: true}
			// Per-step compaction-threshold override. Nil / zero leaves the
			// agent runtime on its global default (AutoCompactionThreshold).
			// Range validation (must be in (0, 1]) happens inside
			// effectiveCompactionThreshold — the flow layer just forwards.
			if step.Compact != nil && step.Compact.Threshold > 0 {
				runOpts.CompactionThreshold = step.Compact.Threshold
			}
			attachments := inputAttempts.prepare(&runOpts)
			var runErr error
			result, runErr = s.runStepTurns(ctx, step, agentSvc, sess.ID, attemptPrompt, runOpts, nil, attachments...)
			if runErr != nil {
				lastErr = runErr
				continue
			}
			if result.Type == agentpkg.AgentEventTypeError {
				lastErr = result.Error
				continue
			}

			// Recover a missing struct_output on an INTERACTIVE step before it
			// becomes a failure: the agent produced NOTHING (no struct_output
			// and no prose), so give it ONE bounded re-prompt. Two reasons this
			// lives inside the attempt loop rather than on the failure path
			// below:
			//
			//  1. Bridge lifetime. The interactive unbind is a `defer` on
			//     runStep's return, so at this point the session is still bound
			//     to its peers and still flagged interactive for the question
			//     tool. A re-prompt here can still talk to the human; one
			//     issued after unbind could not.
			//  2. The non-interactive equivalent already exists — the
			//     last-ditch forceStructOutputTurn on the failure path below —
			//     and forcing tool_choice=struct_output there is right for a
			//     step with nobody to ask. It is wrong for an interactive step,
			//     where forcing makes `question` unreachable. See
			//     retryStructOutputTurn.
			//
			// Turn exhaustion is excluded: a re-prompt on a run that is out
			// of turn budget has nothing to spend. (On the inner-loop
			// max-turns gate the agent runtime has additionally already paid
			// for its own forced struct_output wrap-up turn; the outer-cycle
			// cap has not, but it is out of budget just the same. See
			// AgentEvent.TurnsExhausted.)
			//
			// A schema-REJECTED struct_output counts as missing here (see
			// usableStructOutput): the rejection text is not a document any
			// downstream step can read, so it is worth the same re-prompt as an
			// empty turn.
			if step.Output != nil && step.Output.Schema != nil && step.Interactive &&
				usableStructOutput(result) == nil &&
				result.Message.Content().Text == "" &&
				!structOutputRetried && !result.TurnsExhausted && ctx.Err() == nil {
				// The retrying transition and the one-per-step budget are both
				// spent from inside onStarted, i.e. only once the re-prompt
				// really reached the provider. retryStructOutputTurn can return
				// without issuing any model call (ErrSessionBusy outliving its
				// short retry budget, or a start error), and claiming a
				// re-prompt that never happened would put a flow.step.retrying
				// on the wire and "(re-prompted once…)" in the step error for a
				// turn nobody paid for.
				retried, ok := s.retryStructOutputTurn(ctx, agentSvc, sess.ID, step, func() {
					structOutputRetried = true
					s.publishStructOutputRetry(ctx, sess.ID, rootSessionID, f.ID, step, args, iteration,
						retryReasonNoStructOutput, flowStates)
				})
				if ok {
					logging.Info("struct_output re-prompt rescued an interactive step", "step", step.ID)
					result = retried
				}
			}

			// Validate output when the step defines an output schema, against
			// the (possibly re-prompted) result. Two severity levels:
			//  1. Agent produced NOTHING (no struct output AND no text) — treat as
			//     retryable failure. Catches transient model issues (empty API
			//     responses reported as end_turn). The error carries the agent's
			//     last words so the failure explains itself — see
			//     missingStructOutputError.
			//  2. Agent produced text but didn't call struct_output — log a warning
			//     but proceed. The text is stored as output and unconditional routing
			//     rules still work. Conditional rules referencing output fields will
			//     evaluate to false (missing key), same as pre-validation behavior.
			//
			// "No struct output" means no USABLE one: a schema-rejected result
			// is not a document (usableStructOutput), so it must not short-
			// circuit this validation into reporting success.
			if step.Output != nil && usableStructOutput(result) == nil {
				textOutput := result.Message.Content().Text
				if textOutput == "" {
					lastErr = &missingStructOutputError{
						StepID:         step.ID,
						TurnsExhausted: result.TurnsExhausted,
						Retried:        structOutputRetried,
						SchemaRejected: schemaRejectedStructOutput(result),
					}
					logging.Warn("Empty agent response for step with output schema",
						"step", step.ID,
						"attempt", attempt+1,
						"max_attempts", maxAttempts,
						"turns_exhausted", result.TurnsExhausted,
						"struct_output_retried", structOutputRetried,
						"schema_rejected", schemaRejectedStructOutput(result),
						"finish_reason", result.Message.FinishReason())
					continue
				}
				logging.Warn("Step has output schema but agent returned text instead of struct_output — proceeding with text fallback",
					"step", step.ID,
					"text_length", len(textOutput))
			}

			// Turn-budget exhaustion as a routable outcome (GENAI-296). The
			// run produced a usable document, but the agent runtime forced it
			// at the max-turns gate — the work behind it was cut off, not
			// finished. Steps that opt in via fallback.on_turns_exhausted
			// treat that as a failure so it consumes the retry budget (a
			// retry re-enters THIS session with a fresh turn budget, same pod
			// and same working tree) and, once spent, routes to fallback.to.
			// Without the opt-in this stays a completion, as it always was.
			//
			// Placed last on purpose: an exhausted run that produced neither a
			// document nor prose is already handled above as a
			// missingStructOutputError, which carries its own TurnsExhausted
			// flag and gets the re-prompt treatment. Everything that reaches
			// here still has something to show — a document, or prose the
			// branch above waved through with a "text fallback" warning — and
			// turnsExhaustedOutcome carries whichever it is onto the error.
			if te := turnsExhaustedOutcome(step, result, exhaustedAttempts+1); te != nil {
				exhaustedAttempts++
				exhausted = te
				lastErr = te
				logging.Warn("Step exhausted its turn budget with work left incomplete",
					"step", step.ID,
					"attempt", attempt+1,
					"max_attempts", maxAttempts,
					"max_turns", step.MaxTurns,
					"has_struct_output", te.StructOutput != "")
				// Put the retry on the wire. Without this the step stays
				// `running` for up to (N+1) full turn budgets with no signal
				// that anything went wrong — an orchestrator watching the
				// SSE stream sees dead air between flow.step.started and a
				// flow.step.failed that arrives hours later. This is the same
				// in-flight, non-persisted transition the re-prompt paths
				// publish; only the reason string is new.
				if attempt+1 < maxAttempts {
					s.publishStructOutputRetry(ctx, sess.ID, rootSessionID, f.ID, step, args, iteration,
						retryReasonTurnsExhausted, flowStates)
				}
				continue
			}

			lastErr = nil
			break
		}
	}
doneRetry:
	if stepPassSuperseded(ctx) {
		return
	}

	if lastErr != nil {
		// A transient provider error (rate limit / HTTP-2 stream reset) that
		// survived the in-call and fallback.retry budgets parks an opted-in
		// step (resume_after) for timed auto-resume instead of failing the
		// flow — the endpoint is expected to recover. Past the age cap it
		// declines to park and we fall through to terminal failure. See
		// postponeStepForTransientError.
		//
		// priorRow is the pre-write snapshot captured at the entry-time write
		// (see its declaration in runStep); without it the park would persist
		// the blanked row and lose the awaited build (GENAI-230).
		//
		// A step that ran out of turns at ANY point must not park, even when
		// the final attempt died on a genuinely transient provider error.
		// Parking resumes in a fresh workspace, and this step is by
		// definition one that left a half-finished tree behind — the resume
		// would come back to find it gone, which is the exact loss
		// on_turns_exhausted exists to prevent. Note this asymmetry is NEW
		// with the opt-in and not merely theoretical: under `accept` an
		// exhausted run completed immediately and made no further provider
		// calls, so it could never draw a 429; the retries the opt-in buys
		// are fresh chances to draw one, on the heaviest request of the job.
		// Better to fail and route to the salvage step, which runs here, in
		// this process, on this pod, with the tree still on disk.
		if stepPostponesOnProviderError(step) && exhausted == nil && isTransientProviderError(lastErr) &&
			s.postponeStepForTransientError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration, lastErr, priorRow, flowStates) {
			return
		}

		// Last-ditch forcing wrap-up (empty / errored shapes): before recording
		// terminal failure, give a schema-bearing non-interactive step one
		// bounded forced struct_output turn — but only while the parent ctx is
		// still alive (a forced turn could not otherwise run) and the error is
		// not a transient provider error (handled above). The bounded ctx keeps
		// a step that already exhausted its step-scoped budget from re-hanging
		// for another full Step.Timeout. On success we publish a fresh Response
		// event so a completed step never carries an error type downstream.
		//
		// Turn exhaustion is excluded (errTurnsExhausted, plus the `exhausted`
		// carrier): the run is out of turn budget, so a second forced turn has
		// nothing new to spend and would just burn a request. On the
		// inner-loop max-turns gate the agent runtime has already forced
		// struct_output once for a schema-bearing run; the outer-cycle cap has
		// not, but the budget argument holds for both. See
		// AgentEvent.TurnsExhausted.
		//
		// The `exhausted == nil` half is load-bearing beyond saving a request,
		// and testing lastErr alone would not give it: this path sets
		// lastErr = nil on success, so a step that exhausted on attempt 1 and
		// then lost attempt 2 to an unrelated error (ErrSessionBusy from the
		// slot-release race, say) would have its exhaustion forgiven by a
		// forced wrap-up and COMPLETE — silently green, which is what the
		// operator opted out of.
		if !step.Interactive && step.Output != nil && step.Output.Schema != nil &&
			ctx.Err() == nil && !isTransientProviderError(lastErr) &&
			exhausted == nil && !errTurnsExhausted(lastErr) {
			boundedCtx, cancelBounded := context.WithTimeout(ctx, forceStructOutputMaxWait)
			// Same contract as the interactive re-prompt above: the retrying
			// transition and the "was a re-prompt spent" flag are set from
			// inside onStarted, so neither claims a turn forceStructOutputTurn
			// never managed to issue.
			forced := s.forceStructOutputTurn(boundedCtx, agentSvc, sess.ID, step, func() {
				structOutputRetried = true
				s.publishStructOutputRetry(ctx, sess.ID, rootSessionID, f.ID, step, args, iteration,
					retryReasonRunFailed, flowStates)
			})
			cancelBounded()
			if forced != nil {
				logging.Info("Last-ditch forced struct_output rescued a failing step", "step", step.ID)
				result = agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeResponse, StructOutput: forced, Done: true}
				lastErr = nil
			}
		}
	}

	// Report the exhaustion, not whatever the last attempt tripped over on the
	// way out. A step that exhausted on attempt 1 and then lost attempt 2 to an
	// ErrSessionBusy or a step-timeout would otherwise be recorded as "session
	// is currently processing another request" — which tells an operator
	// nothing about the half-finished checkout, and drops the cut-off run's
	// report on the floor because the merge below matches on the error type.
	// Exhaustion is the load-bearing fact of such a step, so it wins.
	if lastErr != nil && exhausted != nil && !errors.Is(lastErr, exhausted) {
		logging.Warn("Reporting turn exhaustion over the final attempt's error",
			"step", step.ID, "final_attempt_error", lastErr.Error())
		lastErr = exhausted
	}

	// Surface the agent's own last words in the step error. The failing turn
	// itself said nothing — that is the failure — so the prose that explains it
	// ("I have no tool that can list this client's products…") sits one turn
	// back in the session and is otherwise discarded. Resolved once here rather
	// than per attempt so a fallback.retry step pays for at most one read.
	var missingStruct *missingStructOutputError
	if errors.As(lastErr, &missingStruct) {
		missingStruct.Retried = structOutputRetried
		missingStruct.LastAssistant = s.lastAssistantText(ctx, sess.ID)
	}

	if lastErr != nil {
		if interruptedByShutdown(ctx) {
			logging.Info("Flow step interrupted by process shutdown; leaving it running for recovery", "step", step.ID, "error", lastErr)
			return
		}
		if !settleStepPass(ctx, step.ID) {
			return
		}
		// When the parent ctx is cancelled (graceful shutdown, ctx-cancelled
		// retry-delay path above) the failure-state UPDATE would also fail
		// the SQL call immediately, leaving the flow_state row stuck on
		// `running` from the entry-time write at line ~425. Subsequent
		// inspection / resume can't then tell apart "agent still working"
		// from "agent gave up". Persist with a fresh deadline so the
		// terminal status lands regardless of how this run is unwinding.
		writeCtx := ctx
		if ctx.Err() != nil {
			var cancelWrite context.CancelFunc
			writeCtx, cancelWrite = context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelWrite()
		}
		if state, updateErr := s.querier.UpdateFlowState(writeCtx, db.UpdateFlowStateParams{
			Status:         string(FlowStatusFailed),
			Args:           sql.NullString{String: string(argsJSON), Valid: true},
			Output:         sql.NullString{String: lastErr.Error(), Valid: true},
			IsStructOutput: false,
			Iteration:      int64(iteration),
			SessionID:      sessionID,
		}); updateErr != nil {
			logging.Warn("Failed to persist step failure state", "session_id", sessionID, "error", updateErr)
			updatedAt = time.Now().Unix()
		} else {
			updatedAt = state.UpdatedAt
		}

		failedState := &FlowState{
			SessionID:     sessionID,
			RootSessionID: rootSessionID,
			FlowID:        f.ID,
			StepID:        step.ID,
			Status:        FlowStatusFailed,
			Args:          args,
			Output:        lastErr.Error(),
			Iteration:     iteration,
			UpdatedAt:     updatedAt,
			Model:         stepModelFrom(ctx),
			BestEffort:    step.BestEffort,
		}
		flowStates <- failedState
		s.Publish(pubsub.UpdatedEvent, *failedState)

		if step.Fallback != nil && step.Fallback.To != "" {
			fallbackStep := findStep(f.Spec.Steps, step.Fallback.To)
			if fallbackStep != nil {
				// A turn-exhausted run reported a real document before it was
				// cut off. Merge it into the args the fallback step inherits so
				// a salvage step knows what the run had already done (which
				// repos, which links, what it was mid-way through) instead of
				// starting from the inbound args alone. Other failures have no
				// document to merge and are unaffected.
				//
				// Merged into the fallback step's OWN copy, never into `args`.
				// `args` is the map failedState above still holds by reference
				// and already handed to the flowStates channel and the pubsub
				// broker — mutating it here would be an unsynchronised write
				// against a value other goroutines can be reading (a fatal
				// `concurrent map read and map write`, not a recoverable flow
				// error), and would retroactively change an event already on
				// the wire to advertise args the step never actually ran with.
				// The completion path merges BEFORE it builds its state, which
				// is why it can share the map safely; this one cannot.
				fallbackArgs := copyArgs(args)
				if exhausted != nil {
					mergeStructOutputIntoArgs(fallbackArgs, exhausted.StructOutput)
				}
				wg.Add(1)
				// fallback: true — see the comment at the handleStepError
				// fallback site for why a fallback bypasses the guard and
				// how Run bounds it.
				nextSteps <- stepWork{step: *fallbackStep, args: fallbackArgs, prevStep: failedState, iteration: 1, fallback: true}
			}
		}
		return
	}

	// Forcing wrap-up turn (openspec force-struct-output-final-turn): a
	// non-interactive schema-bearing step whose agent ended with prose and no
	// struct_output gets ONE bounded forced attempt to emit struct_output
	// before we accept the text fallback below. Conditional routing rules key
	// off struct_output fields, so leaving prose here would strand the flow.
	// Best-effort — on any failure we keep the prose (graceful degradation).
	//
	// The Schema != nil guard mirrors the struct_output tool-injection
	// condition (agent tools.go): the tool is only added when Output.Schema is
	// set, so with Output present but Schema nil the tool is absent from the
	// request and forcing tool_choice on it would 400. Such a config
	// (`output:` with no `schema:`) then behaves like a plain no-schema step —
	// no force attempt, prose accepted as-is.
	if !step.Interactive && step.Output != nil && step.Output.Schema != nil &&
		usableStructOutput(result) == nil &&
		result.Message.Content().Text != "" {
		if forced := s.forceStructOutputTurn(ctx, agentSvc, sess.ID, step, nil); forced != nil {
			logging.Info("Forcing wrap-up turn produced struct_output", "step", step.ID)
			// Copy only the struct output; keep the original prose Message on
			// the event for any consumer that inspects it.
			result.StructOutput = forced
		}
	}

	// From here on the pass reports its completion and follows its rules, or,
	// superseded, does neither.
	if !settleStepPass(ctx, step.ID) {
		return
	}

	var output string
	isStructOutput := false
	// usableStructOutput, not result.StructOutput: a schema-rejected result
	// must fall through to the prose branch rather than be published as the
	// step's structured output with IsStructOutput=true.
	if su := usableStructOutput(result); su != nil {
		output = su.Content
		isStructOutput = true
		// Minify
		var buf bytes.Buffer
		if err := json.Compact(&buf, []byte(output)); err == nil {
			output = buf.String()
		}
		var structData map[string]any
		if err := json.Unmarshal([]byte(output), &structData); err == nil {
			mergeOutputArgs(args, structData)
		}
	} else {
		output = result.Message.Content().Text
	}

	// Resolve next steps and pre-check maxIterations BEFORE publishing the
	// completed state. This way a max-iter exhaustion produces a single
	// terminal `failed` event (no `completed → failed` flip on the wire).
	if snapshot, ok := ctx.Value(dynamicDefinitionKey{}).(func() *Flow); ok {
		f = snapshot()
	}
	nextResolved := resolveNextSteps(step.Rules, f.Spec.Steps, args, stepVars)
	for _, rs := range nextResolved {
		isSelfRoute := rs.step.ID == step.ID && !rs.postpone
		if isSelfRoute && step.MaxIterations > 0 && iteration+1 > step.MaxIterations {
			lastErr = fmt.Errorf("step %q exceeded maxIterations (%d)", step.ID, step.MaxIterations)
			s.handleStepError(ctx, step, sessionID, rootSessionID, f.ID, args, iteration, lastErr, wg, agentEvents, flowStates, nextSteps, f)
			return
		}
	}

	if state, updateErr := s.querier.UpdateFlowState(ctx, db.UpdateFlowStateParams{
		Status:         string(FlowStatusCompleted),
		Args:           sql.NullString{String: string(argsJSON), Valid: true},
		Output:         sql.NullString{String: output, Valid: output != ""},
		IsStructOutput: isStructOutput,
		Iteration:      int64(iteration),
		SessionID:      sessionID,
	}); updateErr != nil {
		logging.Warn("Failed to persist step completion state", "session_id", sessionID, "error", updateErr)
		updatedAt = time.Now().Unix()
	} else {
		updatedAt = state.UpdatedAt
	}

	completedState := &FlowState{
		SessionID:      sessionID,
		RootSessionID:  rootSessionID,
		FlowID:         f.ID,
		StepID:         step.ID,
		Status:         FlowStatusCompleted,
		Args:           args,
		Output:         output,
		IsStructOutput: isStructOutput,
		Iteration:      iteration,
		UpdatedAt:      updatedAt,
		Model:          stepModelFrom(ctx),
		BestEffort:     step.BestEffort,
	}
	flowStates <- completedState
	s.Publish(pubsub.UpdatedEvent, *completedState)

	result.FlowStepID = step.ID
	agentEvents <- result

	for _, rs := range nextResolved {
		var nextIteration int
		switch {
		case rs.step.ID == step.ID && !rs.postpone:
			// In-process self-route: bump for the next pass.
			nextIteration = iteration + 1
		case rs.step.ID == step.ID && rs.postpone:
			// Postpone-self: carry iteration so the persisted `postponed`
			// row records the iteration that decided to postpone, and resume
			// continues at that iteration.
			nextIteration = iteration
		default:
			// Different target: a fresh step starts at iteration 1.
			nextIteration = 1
		}
		wg.Add(1)
		nextSteps <- stepWork{step: rs.step, args: copyArgs(args), prevStep: completedState, postpone: rs.postpone, cycle: rs.cycle, iteration: nextIteration}
	}
}

// isTransientProviderError reports whether err is a transient LLM-provider /
// gateway failure worth parking the whole step for (postpone-and-auto-resume)
// rather than failing the flow: one the provider already retried as transient
// (provider.IsRetriedTransientError, whose signature list this used to keep
// as a copy), or a peer-initiated HTTP/2 RST_STREAM whose per-call retry
// budget was exhausted. Matching is on the surfaced message: the typed
// provider error is wrapped by the agent runtime before it reaches the flow
// layer, so string signatures are the reliable surface.
func isTransientProviderError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	// Peer-initiated HTTP/2 RST_STREAM whose per-call retry budget was
	// exhausted (e.g. "stream error: stream ID 147; INTERNAL_ERROR; received
	// from peer"). Require both markers so we don't match unrelated errors —
	// same shape as provider.isRetryableRSTStreamError.
	if strings.Contains(msg, "stream error") && strings.Contains(msg, "received from peer") {
		return true
	}
	return provider.IsRetriedTransientError(err)
}

// stepPostponesOnProviderError reports whether the step opted into
// postpone-and-auto-resume on a transient provider error, which it does by
// declaring resume_after (the same field that drives the orchestrator's timed
// resume). Without it, transient failures stay terminal.
func stepPostponesOnProviderError(step Step) bool {
	return step.ResumeAfter != nil && strings.TrimSpace(*step.ResumeAfter) != ""
}

// maxTransientPostponeAge bounds how long a step may keep parking-and-resuming
// on transient provider errors before it is failed terminally. The orchestrator
// has a resume-chain loop-breaker, but it only fires for TeamCity build-await
// chains (match_key prefix), NOT for a work-item job that keeps transient-
// postponing — so this is the backstop that keeps a persistently-throttled
// endpoint from parking a step forever. Measured against the step's flow_states
// row created_at, which is stable across resume (the row is UPDATEd, not
// recreated), so it survives the park→resume cycle without a per-resume counter.
const maxTransientPostponeAge = 2 * time.Hour

// forceStructOutputMaxWait bounds the last-ditch forcing wrap-up turn issued on
// the failure path (empty or errored run). It is deliberately short — a single
// forced struct_output turn — so a step that already exhausted its step-scoped
// budget cannot re-hang for another full Step.Timeout.
const forceStructOutputMaxWait = 2 * time.Minute

// postponeStepForTransientError parks a step that failed with a transient
// provider error instead of failing it: it persists the flow_state row as
// `postponed` and emits the postponed state, so the orchestrator's postpone
// sweep re-enters the step after its resume_after. No AgentEvent error is
// emitted and no fallback is routed — this is a pause, not a failure. Returns
// false WITHOUT parking when the step has been retrying past
// maxTransientPostponeAge, so the caller fails it terminally instead.
//
// priorRow is the flow_states row as it stood when this attempt began, captured
// by the caller BEFORE the entry-time `running` write cleared output (see the
// preserve-if-postponed branch in runStep). It is the only surviving record of
// the struct output the step carried into the attempt, and a park must keep it:
// the postponed row's output is what tells the orchestrator the step is still
// awaiting a TeamCity build. Losing it made the orchestrator read the park as
// "nothing left to await", abandon the build match_key and complete the job
// silently (GENAI-230). nil means the caller has no snapshot, in which case the
// row read here is used — correct for the callers that run before that write.
func (s *service) postponeStepForTransientError(
	ctx context.Context,
	step Step,
	sessionID string,
	rootSessionID string,
	flowID string,
	args map[string]any,
	iteration int,
	cause error,
	priorRow *db.FlowState,
	flowStates chan<- *FlowState,
) bool {
	if iteration < 1 {
		iteration = 1
	}

	// A cancelled parent ctx (graceful shutdown) would fail the SQL write
	// immediately and strand the row on `running`; persist with a fresh
	// deadline so the postponed status lands regardless. Mirrors the failed-
	// state write path.
	writeCtx := ctx
	if ctx.Err() != nil {
		var cancelWrite context.CancelFunc
		writeCtx, cancelWrite = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelWrite()
	}

	existingFS, getErr := s.querier.GetFlowState(writeCtx, sessionID)
	// Age backstop for the park→resume→park chain (see maxTransientPostponeAge).
	if getErr == nil && existingFS.CreatedAt > 0 {
		if age := time.Since(time.Unix(existingFS.CreatedAt, 0)); age > maxTransientPostponeAge {
			logging.Warn("Transient-postpone age cap exceeded; failing step terminally instead of re-parking",
				"step", step.ID, "age", age.Round(time.Second), "cap", maxTransientPostponeAge, "error", cause)
			return false
		}
	}

	// Carry the attempt's inbound output onto the park. Prefer the caller's
	// pre-write snapshot; fall back to the row read above, which is still intact
	// for the callers that fire before the entry-time write.
	carryOutput, carryIsStruct := sql.NullString{}, false
	switch {
	case priorRow != nil:
		carryOutput, carryIsStruct = priorRow.Output, priorRow.IsStructOutput
	case getErr == nil:
		carryOutput, carryIsStruct = existingFS.Output, existingFS.IsStructOutput
	}

	// Superseded: nothing to park, and the caller must not fail the step either.
	if !settleStepPass(ctx, step.ID) {
		return true
	}

	logging.Warn("Flow step hit a transient provider error; postponing for timed auto-resume",
		"step", step.ID, "resume_after", *step.ResumeAfter,
		"carried_output_bytes", len(carryOutput.String), "error", cause)

	argsJSON, _ := marshalPersistedArgs(args)
	var updatedAt int64
	// Update the entry-time `running` row to `postponed`. handleStepError (the
	// other caller) can fire from the pre-persist setup paths where that row
	// doesn't exist yet, so create it if it's missing rather than silently
	// no-op'ing the UPDATE. Mirrors the entry-time Get-or-Create write.
	if getErr == nil {
		if state, updateErr := s.querier.UpdateFlowState(writeCtx, db.UpdateFlowStateParams{
			Status:         string(FlowStatusPostponed),
			Args:           sql.NullString{String: string(argsJSON), Valid: true},
			Output:         carryOutput,
			IsStructOutput: carryIsStruct,
			Iteration:      int64(iteration),
			SessionID:      sessionID,
		}); updateErr != nil {
			logging.Warn("Failed to persist step postpone state", "session_id", sessionID, "error", updateErr)
			updatedAt = time.Now().Unix()
		} else {
			updatedAt = state.UpdatedAt
		}
	} else {
		if state, createErr := s.createStepRow(writeCtx, step, nil, db.CreateFlowStateParams{
			SessionID:      sessionID,
			RootSessionID:  rootSessionID,
			FlowID:         flowID,
			StepID:         step.ID,
			Status:         string(FlowStatusPostponed),
			Args:           sql.NullString{String: string(argsJSON), Valid: true},
			Output:         carryOutput,
			IsStructOutput: carryIsStruct,
			Iteration:      int64(iteration),
		}); createErr != nil {
			logging.Warn("Failed to persist step postpone state", "session_id", sessionID, "error", createErr)
			updatedAt = time.Now().Unix()
		} else {
			updatedAt = state.CreatedAt
		}
	}

	// The emitted state — not the row — is what every consumer reads (cmd/flow.go
	// and the API's flow handler build their payload from this channel value and
	// never re-query), so the carry has to land here too. IsStructOutput must
	// travel with Output: with the flag false the orchestrator stores the JSON as
	// a plain string, its map assertion fails, and the park looks output-less all
	// over again. Mirrors the rule-driven postpone in runStep.
	postponedState := &FlowState{
		SessionID:      sessionID,
		RootSessionID:  rootSessionID,
		FlowID:         flowID,
		StepID:         step.ID,
		Status:         FlowStatusPostponed,
		Args:           args,
		Output:         carryOutput.String,
		IsStructOutput: carryIsStruct,
		Iteration:      iteration,
		UpdatedAt:      updatedAt,
		Model:          stepModelFrom(ctx),
		BestEffort:     step.BestEffort,
	}
	flowStates <- postponedState
	s.Publish(pubsub.UpdatedEvent, *postponedState)
	return true
}

func (s *service) handleStepError(
	ctx context.Context,
	step Step,
	sessionID string,
	rootSessionID string,
	flowID string,
	args map[string]any,
	iteration int,
	err error,
	wg *sync.WaitGroup,
	agentEvents chan<- agentpkg.AgentEvent,
	flowStates chan<- *FlowState,
	nextSteps chan<- stepWork,
	f *Flow,
) {
	// The process is going down under this step: a failed row would be
	// terminal, and recovery (RecoverRunning) resumes only `running` rows.
	if interruptedByShutdown(ctx) {
		logging.Info("Flow step interrupted by process shutdown; leaving it running for recovery", "step", step.ID, "error", err)
		return
	}
	if !settleStepPass(ctx, step.ID) {
		return
	}
	// A transient provider error (rate limit / stream reset) on an opted-in
	// step parks it for timed auto-resume rather than failing the flow — unless
	// it has been retrying past the age cap, in which case fail terminally.
	//
	// nil priorRow: this is safe only because every caller that can reach here
	// with a transient provider error runs BEFORE runStep's entry-time `running`
	// write, so the row the park reads for itself still carries the output.
	// Passing nil keeps this already-wide signature from growing another
	// parameter.
	//
	// The two call sites that sit past that write must NOT rely on this: the
	// maxIterations site raises a synthetic message that no transient signature
	// can match, and the interactive-bind site parks itself with the snapshot
	// before falling through here. A new post-write caller has to do the same or
	// it silently reintroduces GENAI-230.
	if stepPostponesOnProviderError(step) && isTransientProviderError(err) &&
		s.postponeStepForTransientError(ctx, step, sessionID, rootSessionID, flowID, args, iteration, err, nil, flowStates) {
		return
	}

	logging.Error("Flow step failed", "step", step.ID, "error", err)

	if iteration < 1 {
		iteration = 1
	}

	// Land the failed row even while the parent ctx is unwinding, so
	// inspection never finds the step stuck on `running`.
	writeCtx := ctx
	if ctx.Err() != nil {
		var cancelWrite context.CancelFunc
		writeCtx, cancelWrite = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelWrite()
	}
	argsJSON, _ := marshalPersistedArgs(args)
	failedOutput := sql.NullString{String: err.Error(), Valid: true}
	var updatedAt int64
	state, persistErr := s.querier.UpdateFlowState(writeCtx, db.UpdateFlowStateParams{
		Status:         string(FlowStatusFailed),
		Args:           sql.NullString{String: string(argsJSON), Valid: true},
		Output:         failedOutput,
		IsStructOutput: false,
		Iteration:      int64(iteration),
		SessionID:      sessionID,
	})
	if errors.Is(persistErr, sql.ErrNoRows) {
		// No row to update: the entry row could not be written (see
		// ensureStepEntryRow). Insert the failed row directly. The session is
		// deliberately not re-created here — if it is missing, a concurrent
		// run's fresh start deleted it, and writing into that run's tree would
		// corrupt its state; the FK refusal is the right outcome then.
		state, persistErr = s.querier.CreateFlowState(writeCtx, db.CreateFlowStateParams{
			SessionID:      sessionID,
			RootSessionID:  rootSessionID,
			FlowID:         flowID,
			StepID:         step.ID,
			Status:         string(FlowStatusFailed),
			Args:           sql.NullString{String: string(argsJSON), Valid: true},
			Output:         failedOutput,
			IsStructOutput: false,
			Iteration:      int64(iteration),
		})
	}
	if persistErr != nil {
		// Publishing below does not depend on this write: the failed state
		// reaches the flowStates channel (and so the API's flow.failed) even
		// when persistence is unavailable.
		logging.Warn("Failed to persist step error state", "session_id", sessionID, "error", persistErr)
		updatedAt = time.Now().Unix()
	} else {
		updatedAt = state.UpdatedAt
	}

	failedState := s.publishStepFailure(&FlowState{
		SessionID:     sessionID,
		RootSessionID: rootSessionID,
		FlowID:        flowID,
		StepID:        step.ID,
		Status:        FlowStatusFailed,
		Args:          args,
		Output:        err.Error(),
		Iteration:     iteration,
		UpdatedAt:     updatedAt,
		Model:         stepModelFrom(ctx),
		BestEffort:    step.BestEffort,
	}, err, agentEvents, flowStates)

	if step.Fallback != nil && step.Fallback.To != "" {
		fallbackStep := findStep(f.Spec.Steps, step.Fallback.To)
		if fallbackStep != nil {
			wg.Add(1)
			// Fallback runs as iteration 1 of the fallback step — distinct
			// step ID, distinct flow_states row.
			//
			// fallback: true so the fallback bypasses the diamond-convergence
			// guard in Run. A fallback is an escalation the author asked
			// for, never a racing duplicate schedule — but its target can
			// legitimately have run before in this invocation (escalated
			// step → cycle rule back to the standard step → fails again →
			// same escalated step). Without the bypass the second arrival
			// is dropped as convergence and the run ends `completed` with
			// nothing salvaged. The cycle iteration bump in Run then also
			// gives the fallback step its true ${step.iteration}. See
			// TestRunStep_FallbackReentersAfterCycle. The flag is distinct
			// from cycle so Run can cap fallback re-entries per step
			// (FlowSpec.MaxFallbackEntries) — see TestRun_MutualFallbackTerminates.
			nextSteps <- stepWork{step: *fallbackStep, args: copyArgs(args), prevStep: failedState, iteration: 1, fallback: true}
		}
	}
}

// publishStepFailure fans a terminal step failure out to every consumer
// the orchestrator relies on: the flowStates channel, the pubsub broker
// and an error AgentEvent tagged with the step id. The caller has already
// persisted the row; this only publishes. Returns the state so callers can
// hand it on as the fallback step's prevStep.
func (s *service) publishStepFailure(failed *FlowState, err error, agentEvents chan<- agentpkg.AgentEvent, flowStates chan<- *FlowState) *FlowState {
	flowStates <- failed
	s.Publish(pubsub.UpdatedEvent, *failed)
	// A best-effort step's failure must not fail the run, and consumers that
	// fail a run on any error agent event (session-owned runs) cannot tell
	// it apart, so it gets none; its failed state still says what happened.
	if failed.BestEffort {
		return failed
	}
	agentEvents <- agentpkg.AgentEvent{
		Type:       agentpkg.AgentEventTypeError,
		Error:      err,
		FlowStepID: failed.StepID,
	}
	return failed
}

// refuseFallbackEntry is Run's response to a fallback arrival that would
// exceed FlowSpec.MaxFallbackEntries: the target step is NOT run and no
// further fallback is enqueued, but the refusal is recorded as a failed flow
// state on the target step's own row (created if this is the step's first
// arrival, i.e. maxFallbackEntries is 0) and published like any other step
// failure, so the run terminates `failed` with the limit named in the error.
func (s *service) refuseFallbackEntry(
	ctx context.Context,
	f *Flow,
	work stepWork,
	sessionID string,
	rootSessionID string,
	entries int,
	limit int,
	agentEvents chan<- agentpkg.AgentEvent,
	flowStates chan<- *FlowState,
) {
	from := ""
	if work.prevStep != nil {
		from = work.prevStep.StepID
	}
	err := fmt.Errorf("step %q reached maxFallbackEntries=%d: fallback re-entry limit exceeded (arrival %d via fallback from step %q)",
		work.step.ID, limit, entries, from)
	logging.Error("Flow step fallback re-entry refused", "step", work.step.ID, "from", from, "entries", entries, "limit", limit)

	iteration := work.iteration
	if iteration < 1 {
		iteration = 1
	}
	argsJSON, _ := marshalPersistedArgs(work.args)
	// Same terminal-write rule as the failure path in runStep: land the row
	// even while the parent ctx is unwinding, so inspection never finds the
	// target stuck on its previous status.
	writeCtx := ctx
	if ctx.Err() != nil {
		var cancelWrite context.CancelFunc
		writeCtx, cancelWrite = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelWrite()
	}
	var updatedAt int64
	var state db.FlowState
	var writeErr error
	if _, getErr := s.querier.GetFlowState(writeCtx, sessionID); getErr == nil {
		state, writeErr = s.querier.UpdateFlowState(writeCtx, db.UpdateFlowStateParams{
			Status:         string(FlowStatusFailed),
			Args:           sql.NullString{String: string(argsJSON), Valid: true},
			Output:         sql.NullString{String: err.Error(), Valid: true},
			IsStructOutput: false,
			Iteration:      int64(iteration),
			SessionID:      sessionID,
		})
	} else {
		// The refused step never ran, so its session may not exist yet.
		state, writeErr = s.createStepRow(writeCtx, work.step, nil, db.CreateFlowStateParams{
			SessionID:      sessionID,
			RootSessionID:  rootSessionID,
			FlowID:         f.ID,
			StepID:         work.step.ID,
			Status:         string(FlowStatusFailed),
			Args:           sql.NullString{String: string(argsJSON), Valid: true},
			Output:         sql.NullString{String: err.Error(), Valid: true},
			IsStructOutput: false,
			Iteration:      int64(iteration),
		})
	}
	if writeErr != nil {
		logging.Warn("Failed to persist fallback refusal state", "session_id", sessionID, "error", writeErr)
		updatedAt = time.Now().Unix()
	} else {
		updatedAt = state.UpdatedAt
	}

	s.publishStepFailure(&FlowState{
		SessionID:     sessionID,
		RootSessionID: rootSessionID,
		FlowID:        f.ID,
		StepID:        work.step.ID,
		Status:        FlowStatusFailed,
		Args:          work.args,
		Output:        err.Error(),
		Iteration:     iteration,
		UpdatedAt:     updatedAt,
		BestEffort:    work.step.BestEffort,
	}, err, agentEvents, flowStates)
}

// hasResumableWork reports whether Run should enter the resume path
// (collectResumableSteps) for the given existing-states set. A
// re-invocation of Run for the same session prefix resumes when there
// is work still owed to the prior run — either a mid-state status
// (running / postponed / waiting_for_input, or `failed` under per-flow
// opt-in), OR a completed step whose rules still produce a pending
// target: a self-route (next iteration was never scheduled — the
// crash window between writing "iter N completed" and "iter N+1
// running") or a forward route to a step that hasn't reached terminal.
//
// Statuses considered terminal for forward-route checks:
//   - completed
//   - failed (only when resumeOnFailure is false; with resumeOnFailure
//     the function returns true above and never reaches this check)
//
// When all completed rows' rules point only at terminal targets and no
// in-progress row exists, the prior run terminated cleanly and a
// re-trigger restarts from step 0 (with per-step sessions preserved —
// see openspec/specs/flow-runtime-resume requirement D4).
//
// The function is pure (no I/O, no state mutation); it deserializes
// row.Args and row.Output locally to evaluate rule predicates against
// the same args+iteration context collectResumableSteps would use.
func hasResumableWork(states []db.FlowState, f *Flow, resumeOnFailure bool) bool {
	terminal := make(map[string]bool, len(states))
	rowByStep := make(map[string]db.FlowState, len(states))
	for _, st := range states {
		switch st.Status {
		case string(FlowStatusRunning),
			string(FlowStatusPostponed),
			string(FlowStatusWaitingForInput):
			return true
		case string(FlowStatusFailed):
			if resumeOnFailure {
				return true
			}
			terminal[st.StepID] = true
		case string(FlowStatusCompleted):
			terminal[st.StepID] = true
			rowByStep[st.StepID] = st
		default:
			// Schema drift or partial migration: treat as non-terminal so
			// any forward route lands as pending. Log once so the row is
			// discoverable instead of silently steering the gate.
			logging.Warn("Unknown flow_states.status in hasResumableWork",
				"step", st.StepID, "status", st.Status, "flow", f.ID)
		}
	}
	for stepID, row := range rowByStep {
		stepDef := findStep(f.Spec.Steps, stepID)
		if stepDef == nil {
			continue
		}
		for _, ns := range evaluateRowNextSteps(row, stepDef, f.Spec.Steps) {
			if ns.step.ID == stepID {
				// Self-route: the next iteration was never scheduled.
				// collectResumableSteps may still trip MaxIterations when
				// it gets to schedule the next iter — that's fine; the
				// gate predicate just decides whether to enter the resume
				// path at all, not what the resume path produces.
				return true
			}
			if !terminal[ns.step.ID] {
				return true
			}
		}
	}
	return false
}

// evaluateRowNextSteps reconstructs the args+iteration context that
// runStep would have at the END of the given completed row's
// execution, then evaluates the step's routing rules against that
// context. Returns the resolved next-step list — same shape
// collectResumableSteps uses when walking the rule graph on resume.
//
// args at end-of-step = row.Args (the input args persisted on entry)
// merged with row.Output when the row carries struct output, matching
// the merge collectResumableSteps performs at its skip-completed
// emission.
func evaluateRowNextSteps(row db.FlowState, stepDef *Step, allSteps []Step) []resolvedStep {
	var rowArgs map[string]any
	if row.Args.Valid {
		if err := json.Unmarshal([]byte(row.Args.String), &rowArgs); err != nil {
			// Corrupted args JSON: predicates referencing ${args.x} will
			// see absent keys and may produce a different routing than the
			// original run. Surface so the row is observable; the gate
			// still falls through with empty args (safe default).
			logging.Debug("Malformed flow_states.args in evaluateRowNextSteps",
				"step", row.StepID, "session", row.SessionID, "error", err)
		}
	}
	if rowArgs == nil {
		rowArgs = map[string]any{}
	}
	if row.IsStructOutput && row.Output.Valid && row.Output.String != "" {
		var structData map[string]any
		if err := json.Unmarshal([]byte(row.Output.String), &structData); err == nil {
			mergeOutputArgs(rowArgs, structData)
		}
	}
	iter := int(row.Iteration)
	if iter < 1 {
		iter = 1
	}
	stepVars := map[string]any{"iteration": iter}
	return resolveNextSteps(stepDef.Rules, allSteps, rowArgs, stepVars)
}

func (s *service) collectResumableSteps(
	ctx context.Context,
	f *Flow,
	step Step,
	args map[string]any,
	prevState *FlowState,
	stateMap map[string]*FlowState,
	visited map[string]bool,
	startedSteps *sync.Map,
	flowStates chan<- *FlowState,
) []stepWork {
	if visited[step.ID] {
		return nil
	}
	visited[step.ID] = true

	existing := stateMap[step.ID]

	if existing == nil || (existing.Status != FlowStatusCompleted && existing.Status != FlowStatusPostponed) {
		if existing != nil {
			logging.Info("Resuming non-completed step", "step", step.ID, "status", existing.Status)
		} else {
			logging.Info("Running step not yet attempted", "step", step.ID)
		}
		stepArgs := args
		iteration := 1
		if existing != nil {
			stepArgs = existing.Args
			if existing.Iteration > 0 {
				iteration = existing.Iteration
			}
		}
		// resumed only over a row: a step with none was never entered.
		return []stepWork{{step: step, args: withRedactedArgs(copyArgs(stepArgs), args), prevStep: prevState, resumed: existing != nil, iteration: iteration}}
	}

	if existing.Status == FlowStatusPostponed {
		logging.Info("Resuming postponed step", "step", step.ID, "iteration", existing.Iteration)
		iteration := existing.Iteration
		if iteration < 1 {
			iteration = 1
		}
		return []stepWork{{step: step, args: withRedactedArgs(copyArgs(existing.Args), args), prevStep: existing, resumed: true, iteration: iteration}}
	}

	logging.Debug("Skipping completed step during resume", "step", step.ID)
	startedSteps.Store(step.ID, true)
	flowStates <- existing
	s.Publish(pubsub.UpdatedEvent, *existing)

	restorePoolPick(args, existing.Args, step.ID)
	if existing.IsStructOutput && existing.Output != "" {
		var structData map[string]any
		if err := json.Unmarshal([]byte(existing.Output), &structData); err == nil {
			mergeOutputArgs(args, structData)
		}
	}

	// Rule evaluation on resume uses the iteration the step actually ran at,
	// so ${step.iteration}-conditional rules behave consistently with the
	// original execution.
	currentIter := existing.Iteration
	if currentIter < 1 {
		currentIter = 1
	}
	stepVars := map[string]any{"iteration": currentIter}

	var result []stepWork
	for _, rs := range resolveNextSteps(step.Rules, f.Spec.Steps, args, stepVars) {
		if rs.step.ID == step.ID && !rs.postpone {
			// In-process self-route from a completed iteration. Recursing
			// would hit the `visited` guard and silently drop the next
			// iteration. Emit the next iteration's stepWork directly so
			// the loop resumes at iter N+1 after a crash between the
			// completed write and the next running write.

			// Honor MaxIterations on resume. In the normal path the cap
			// fires at the end of iter N's runStep, before iter N+1 is
			// scheduled. On resume that pre-check is gone, so we replicate
			// the failure semantics here: overwrite the completed row with
			// a failed status and route to the step's fallback (if any).
			if step.MaxIterations > 0 && currentIter+1 > step.MaxIterations {
				result = append(result, s.failResumedSelfLoop(ctx, step, existing, args, currentIter, flowStates, f)...)
				continue
			}

			result = append(result, stepWork{
				step:      rs.step,
				args:      copyArgs(args),
				prevStep:  existing,
				resumed:   true,
				iteration: currentIter + 1,
			})
			continue
		}
		result = append(result, s.collectResumableSteps(ctx, f, rs.step, copyArgs(args), existing, stateMap, visited, startedSteps, flowStates)...)
	}
	return result
}

// failResumedSelfLoop transitions a previously-completed self-looping step
// to `failed` when, on resume, the cap-tripping next iteration is detected.
// It persists the failed row, emits the failed state event, and returns
// fallback stepWork (if any) so the resume planner can include it in initial
// work. Mirrors handleStepError's outcome without needing access to the
// scheduler channels — collectResumableSteps runs synchronously before any
// scheduler goroutine is spawned.
func (s *service) failResumedSelfLoop(
	ctx context.Context,
	step Step,
	existing *FlowState,
	args map[string]any,
	currentIter int,
	flowStates chan<- *FlowState,
	f *Flow,
) []stepWork {
	capErr := fmt.Errorf("step %q exceeded maxIterations (%d)", step.ID, step.MaxIterations)
	argsJSON, _ := marshalPersistedArgs(args)
	updatedAt := time.Now().Unix()
	if state, updateErr := s.querier.UpdateFlowState(ctx, db.UpdateFlowStateParams{
		Status:         string(FlowStatusFailed),
		Args:           sql.NullString{String: string(argsJSON), Valid: true},
		Output:         sql.NullString{String: capErr.Error(), Valid: true},
		IsStructOutput: false,
		Iteration:      int64(currentIter),
		SessionID:      existing.SessionID,
	}); updateErr != nil {
		logging.Warn("Failed to persist resume cap-trip state", "session_id", existing.SessionID, "error", updateErr)
	} else {
		updatedAt = state.UpdatedAt
	}

	failedState := &FlowState{
		SessionID:     existing.SessionID,
		RootSessionID: existing.RootSessionID,
		FlowID:        f.ID,
		StepID:        step.ID,
		Status:        FlowStatusFailed,
		Args:          args,
		Output:        capErr.Error(),
		Iteration:     currentIter,
		UpdatedAt:     updatedAt,
		BestEffort:    step.BestEffort,
	}
	flowStates <- failedState
	s.Publish(pubsub.UpdatedEvent, *failedState)

	var work []stepWork
	if step.Fallback != nil && step.Fallback.To != "" {
		if fb := findStep(f.Spec.Steps, step.Fallback.To); fb != nil {
			work = append(work, stepWork{
				step:      *fb,
				args:      copyArgs(args),
				prevStep:  failedState,
				iteration: 1,
			})
		}
	}
	return work
}

func (s *service) resolveSession(ctx context.Context, step Step, sessionID string, rootSessionID string, prevState *FlowState) (session.Session, error) {
	rootSessionID = conversationRoot(ctx, rootSessionID)
	existing, err := s.sessions.Get(ctx, sessionID)
	if err == nil {
		return existing, nil
	}

	title := fmt.Sprintf("Flow step: %s", step.ID)
	sess, err := s.sessions.CreateFlowSession(ctx, sessionID, rootSessionID, title)
	if err != nil {
		return session.Session{}, fmt.Errorf("creating session: %w", err)
	}

	if step.Session.Fork && prevState != nil && prevState.SessionID != "" {
		if copyErr := s.copySessionMessages(ctx, prevState.SessionID, sess.ID); copyErr != nil {
			logging.Warn("Failed to fork session messages", "from", prevState.SessionID, "to", sess.ID, "error", copyErr)
		}
	}

	return sess, nil
}

// createStepRow inserts a step's first flow_states row. flow_states.session_id
// references sessions(id) (fk_flow_states_session, enforced on MySQL), so the
// step session is created first when it does not exist yet — through
// resolveSession, so a `session.fork` step still gets prevState's messages
// copied exactly once, whichever caller creates the session.
func (s *service) createStepRow(ctx context.Context, step Step, prevState *FlowState, params db.CreateFlowStateParams) (db.FlowState, error) {
	if _, err := s.resolveSession(ctx, step, params.SessionID, params.RootSessionID, prevState); err != nil {
		return db.FlowState{}, fmt.Errorf("creating step session: %w", err)
	}
	return s.querier.CreateFlowState(ctx, params)
}

// ensureStepEntryRow writes the step's `running` row when it has none yet,
// creating its session first. An existing row is left untouched: its output
// may be the parked struct output a resumed postpone still needs (GENAI-230),
// which only the entry-time write in runStep may replace. A failure is logged
// and otherwise ignored — the entry-time write reports a persistent one.
func (s *service) ensureStepEntryRow(ctx context.Context, f *Flow, step Step, sessionID, rootSessionID string, args map[string]any, iteration int, prevState *FlowState) error {
	if err := tools.CheckFlowOwnership(ctx); err != nil {
		return err
	}
	if _, err := s.querier.GetFlowState(ctx, sessionID); err == nil {
		return nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	argsJSON, _ := marshalPersistedArgs(args)
	if _, err := s.createStepRow(ctx, step, prevState, db.CreateFlowStateParams{
		SessionID:      sessionID,
		RootSessionID:  rootSessionID,
		FlowID:         f.ID,
		StepID:         step.ID,
		Status:         string(FlowStatusRunning),
		Args:           sql.NullString{String: string(argsJSON), Valid: true},
		IsStructOutput: false,
		Iteration:      int64(iteration),
	}); err != nil {
		logging.Warn("Failed to create step entry flow state", "step", step.ID, "session_id", sessionID, "error", err)
		return err
	}
	return nil
}

// recordReentry puts a re-entry's args and iteration on the step's `running`
// row before its pass waits for the one it replaces, so a process that dies
// during the wait recovers the new choices and not the dropped ones. Best
// effort: runStep writes the row again once the pass starts.
func (s *service) recordReentry(ctx context.Context, work stepWork, sessionID string) {
	argsJSON, _ := marshalPersistedArgs(work.args)
	if _, err := s.querier.UpdateFlowState(ctx, db.UpdateFlowStateParams{
		Status:    string(FlowStatusRunning),
		Args:      sql.NullString{String: string(argsJSON), Valid: true},
		Iteration: int64(work.iteration),
		SessionID: sessionID,
	}); err != nil {
		logging.Debug("Could not record the step's re-entry before it starts", "step", work.step.ID, "session_id", sessionID, "error", err)
	}
}

// copySessionMessages copies the parent's whole history and, when the parent
// was compacted, points the fork at its copy of the summary. Without that the
// agent's summary filter finds nothing on the fork and sends the full
// pre-compaction history again: over the window, so every fork of a compacted
// step fails its first call and compacts on its own.
func (s *service) copySessionMessages(ctx context.Context, fromSessionID, toSessionID string) error {
	from, err := s.sessions.Get(ctx, fromSessionID)
	if err != nil {
		return fmt.Errorf("reading session %s: %w", fromSessionID, err)
	}
	msgs, err := s.messages.List(ctx, fromSessionID)
	if err != nil {
		return fmt.Errorf("listing messages from %s: %w", fromSessionID, err)
	}
	summaryCopyID := ""
	for _, msg := range msgs {
		copied, err := s.messages.Create(ctx, toSessionID, message.CreateMessageParams{
			Role:  msg.Role,
			Parts: msg.Parts,
			Model: msg.Model,
			Seq:   msg.Seq,
		})
		if err != nil {
			return fmt.Errorf("copying message to %s: %w", toSessionID, err)
		}
		if from.SummaryMessageID != "" && msg.ID == from.SummaryMessageID {
			summaryCopyID = copied.ID
		}
	}
	if summaryCopyID == "" {
		return nil
	}
	if _, err := s.sessions.RecordCompaction(ctx, toSessionID, session.CompactionUpdate{SummaryMessageID: summaryCopyID}); err != nil {
		return fmt.Errorf("recording the copied summary on %s: %w", toSessionID, err)
	}
	return nil
}

// sessionSafeFlowID converts a flow ID into the form embedded in flow
// session IDs. Namespaced custom-path flow IDs contain a "/"
// (`<namespace>/<basename>` — see registry.go), but session IDs are
// consumed as single URL path segments (`GET /session/{sessionID}`,
// `POST /session/{sessionID}/message`, …) where an unescaped "/" would
// break route matching.
//
// The separator is folded to "--" (`id/fix-failing-tests` →
// `id--fix-failing-tests`), NOT to a single "-": the flow ID grammar
// (kebab-case per segment, see validateFlowID) forbids consecutive
// hyphens inside any valid flow ID, so the folded form of a namespaced
// ID can never be byte-identical to a shared flow ID (a single-hyphen
// fold would collide `id/fix-failing-tests` with a legacy flow named
// `id-fix-failing-tests`, aliasing their root/step session IDs and
// cross-wiring resume state). The fold is injective across all valid
// flow IDs. Shared (slash-free) IDs pass through unchanged. All
// session-ID construction sites in Run use this fold consistently, so
// resume / re-trigger lookups keyed by session ID keep working.
func sessionSafeFlowID(flowID string) string {
	return strings.ReplaceAll(flowID, "/", "--")
}

// resolveSessionPrefix determines the session prefix from the flow spec, CLI flag, or timestamp.
//
// A flow without `session.prefix` gets `<unix-seconds>-<6 hex>`. The unix
// second alone is not unique: two runs of the same flow started within one
// second (batched webhook dispatch, several pods sharing one MySQL schema)
// would derive identical root/step session IDs, and a fresh start's
// DeleteTree would wipe the other run's sessions mid-flight. The random
// suffix makes that collision negligible while keeping the leading second
// so IDs still sort by start time and can be looked up by timestamp prefix.
// Explicit prefixes stay deterministic — re-trigger and resume rely on it.
func resolveSessionPrefix(specPrefix string, args map[string]any) (string, error) {
	if specPrefix == "" {
		return fmt.Sprintf("%d-%s", time.Now().Unix(), randomSessionSuffix()), nil
	}

	result := substituteArgs(specPrefix, args)
	if strings.Contains(result, "${args.") {
		return "", fmt.Errorf("session prefix contains unresolved variables: %s", result)
	}

	return result, nil
}

// randomSessionSuffix returns 6 lowercase hex characters (24 bits) from
// crypto/rand. The alphabet is URL-path-segment safe. If crypto/rand fails
// it falls back to the low 24 bits of the nanosecond clock so the default
// prefix path never errors.
func randomSessionSuffix() string {
	var buf [3]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%06x", time.Now().UnixNano()&0xffffff)
	}
	return hex.EncodeToString(buf[:])
}

// resolveStepAgent returns the agent id a step runs as: step.Agent with
// ${args.*}/${step.*} substituted, or "coder" when empty. A placeholder
// left unresolved is an error — an agent id is mandatory and there is no
// sensible default to fall back to when `agent: ${args.impl_agent}` names
// an arg no earlier step produced. Contrast resolveStepModelOverride.
func resolveStepAgent(step Step, args map[string]any, stepVars map[string]any) (string, error) {
	if step.Agent == "" {
		return "coder", nil
	}
	agentID := strings.TrimSpace(substituteScoped(step.Agent, args, stepVars))
	if strings.Contains(agentID, "${") {
		return "", fmt.Errorf("step %q agent %q contains unresolved variables", step.ID, agentID)
	}
	if agentID == "" {
		return "", fmt.Errorf("step %q agent %q resolved to an empty id", step.ID, step.Agent)
	}
	return agentID, nil
}

// resolveStepModelOverride returns the per-step model / reasoning-effort
// override for the step, with ${args.*}/${step.*} substituted.
//
// Unlike the agent id, an unresolved or empty value is NOT an error: it
// yields no override for that field (the agent's own value applies) and is
// warn-logged. A model override is optional by nature, and restart lanes
// legitimately reach a step before the step that would have produced the
// arg has run. What IS an error is a value that resolved to something the
// catalog does not know (ErrInvalidModel) or an effort the chosen model
// does not accept (ErrInvalidReasoningEffort) — a typo in a routing table
// must fail the step, not silently run the default model.
//
// The effort is validated against the model the step actually runs on when
// that is known here (the Model override). With no model override the
// effort is only shape-checked; createAgentProvider validates it against
// the agent's own model once that is resolved.
func resolveStepModelOverride(step Step, args map[string]any, stepVars map[string]any) (agentpkg.ModelOverride, error) {
	var override agentpkg.ModelOverride

	if step.Model != "" {
		resolved := strings.TrimSpace(substituteScoped(step.Model, args, stepVars))
		switch {
		case strings.Contains(resolved, "${") || resolved == "":
			logging.Warn("Step model override unresolved, using the agent's own model",
				"step", step.ID, "model", step.Model, "resolved", resolved)
		default:
			if _, ok := models.SupportedModels[models.ModelID(resolved)]; !ok {
				return agentpkg.ModelOverride{}, fmt.Errorf("%w: step %q model %q is not a supported model", ErrInvalidModel, step.ID, resolved)
			}
			override.Model = models.ModelID(resolved)
		}
	}

	if step.ReasoningEffort != "" {
		resolved := strings.ToLower(strings.TrimSpace(substituteScoped(step.ReasoningEffort, args, stepVars)))
		switch {
		case strings.Contains(resolved, "${") || resolved == "":
			logging.Warn("Step reasoningEffort override unresolved, using the agent's own value",
				"step", step.ID, "reasoningEffort", step.ReasoningEffort, "resolved", resolved)
		case !models.IsReasoningEffort(resolved):
			return agentpkg.ModelOverride{}, fmt.Errorf("%w: step %q reasoningEffort %q must be one of low|medium|high|xhigh|max",
				ErrInvalidReasoningEffort, step.ID, resolved)
		default:
			if override.Model != "" {
				if err := models.ValidateReasoningEffort(models.SupportedModels[override.Model], resolved); err != nil {
					return agentpkg.ModelOverride{}, fmt.Errorf("%w: step %q: %v", ErrInvalidReasoningEffort, step.ID, err)
				}
			}
			override.ReasoningEffort = resolved
		}
	}

	return override, nil
}

// substituteArgs is a thin wrapper around substituteScoped for callers that
// have no step-scoped variables. Prefer substituteScoped at sites that know
// the current iteration.
func substituteArgs(template string, args map[string]any) string {
	return substituteScoped(template, args, nil)
}

// argsPlaceholderRegex matches ${args.PATH} where PATH is any run of
// non-brace characters. PATH may be a top-level key ("email") or a
// dot-separated path into a nested map ("reviewer.email"). Bare
// ${args} without a path is handled separately above and is NOT
// matched by this regex (the `.` after `args` is required).
var argsPlaceholderRegex = regexp.MustCompile(`\$\{args\.([^}]+)\}`)

// substituteScoped expands ${args.X} and ${step.X} placeholders in template.
// Step-scoped variables are substituted first so they can't accidentally
// shadow args. Step variables are NOT merged into args and never persisted —
// they exist only for prompt rendering and predicate evaluation.
//
// Args placeholders support dot-path traversal into nested maps —
// ${args.reviewer.email} resolves to args["reviewer"]["email"] when
// args["reviewer"] is a map. Top-level keys are still preferred: if
// args has a key that literally contains a dot (e.g. "a.b"), that
// wins over walking a["b"]. Unresolved placeholders are left in place
// verbatim so callers can detect them (see resolveSessionPrefix).
// TODO: consider adding default value support ${args.name:-default}
func substituteScoped(template string, args map[string]any, stepVars map[string]any) string {
	// Step scope first — closed namespace, only known keys.
	for key, value := range stepVars {
		placeholder := fmt.Sprintf("${step.%s}", key)
		template = strings.ReplaceAll(template, placeholder, fmt.Sprintf("%v", value))
	}

	if strings.Contains(template, "${args}") {
		argsJSON, err := marshalPromptJSON(args, "  ")
		if err != nil {
			argsJSON = "{}"
		}
		template = strings.ReplaceAll(template, "${args}", argsJSON)
	}

	return argsPlaceholderRegex.ReplaceAllStringFunc(template, func(match string) string {
		// match is the whole placeholder "${args.PATH}". Strip the
		// wrapper to recover PATH.
		path := match[len("${args.") : len(match)-1]
		value, ok := resolveArgsPath(args, path)
		if !ok {
			// Preserve the literal placeholder — matches the pre-dot-path
			// behaviour and lets resolveSessionPrefix detect misses.
			return match
		}
		return renderTemplateValue(value)
	})
}

// renderTemplateValue converts a resolved placeholder value to its prompt
// representation. Strings substitute verbatim, so `"${args.aid}"` in a
// prompt stays valid.
//
// Composite values — a struct-output array/object merged into args, e.g.
// cited_figures — render as compact JSON: fmt's `[map[k:v] ...]` notation
// is lossy (unquoted, ambiguous around spaces) and models mis-read it
// (CD-4975). Only the JSON-shaped types are matched because every args
// value passes through json.Unmarshal (flow-state rows, struct output,
// the /flow/run body) and copyArgs' marshal/unmarshal round-trip, so
// composites are always map[string]any / []any.
//
// That same round-trip makes EVERY args number a float64, and fmt renders
// those with %g — a round million reaches the prompt as `1e+06` and a
// millisecond epoch as `1.7e+12`, while the identical number nested inside
// a composite renders as plain digits through encoding/json. Formatting
// floats with 'f' keeps the scalar and composite paths agreeing.
func renderTemplateValue(value any) string {
	switch v := value.(type) {
	case map[string]any, []any:
		if s, err := marshalPromptJSON(v, ""); err == nil {
			return s
		}
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return fmt.Sprintf("%v", value)
}

// marshalPromptJSON encodes v as JSON destined for a prompt. HTML escaping
// is OFF: json.Marshal rewrites `<`, `>` and `&` as \u003c / \u003e /
// \u0026, which is noise for a model and shows up in ordinary args — URLs
// with query strings (`?a=1&b=2`), claims like "save rate > 25%". An empty
// indent yields the compact single-line form. json.Encoder appends a
// trailing newline that has no place mid-prompt, so strip it.
func marshalPromptJSON(v any, indent string) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent != "" {
		enc.SetIndent("", indent)
	}
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

// resolveArgsPath resolves a dot-path against args. Top-level exact-key
// match wins first (preserves backward compatibility with any flat key
// that literally contains a dot); otherwise the path is split on `.`
// and walked through nested map[string]any values. Returns (value, true)
// when the full path resolves, otherwise (nil, false). Traversal stops
// at the first non-map value or missing key.
func resolveArgsPath(args map[string]any, path string) (any, bool) {
	if v, ok := args[path]; ok {
		return v, true
	}
	parts := strings.Split(path, ".")
	if len(parts) < 2 {
		return nil, false
	}
	var cur any = args
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[p]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

type resolvedStep struct {
	step     Step
	postpone bool
	cycle    bool
}

func resolveNextSteps(rules []Rule, allSteps []Step, args map[string]any, stepVars map[string]any) []resolvedStep {
	var result []resolvedStep
	for _, rule := range rules {
		if rule.If == "" {
			if next := findStep(allSteps, rule.Then); next != nil {
				result = append(result, resolvedStep{step: *next, postpone: rule.Postpone, cycle: rule.Cycle})
			}
			continue
		}
		match, err := evaluatePredicate(rule.If, args, stepVars)
		if err != nil {
			logging.Warn("Failed to evaluate rule predicate", "predicate", rule.If, "error", err)
			continue
		}
		if match {
			if next := findStep(allSteps, rule.Then); next != nil {
				result = append(result, resolvedStep{step: *next, postpone: rule.Postpone, cycle: rule.Cycle})
			}
		}
	}
	return result
}

func findStep(steps []Step, id string) *Step {
	for i := range steps {
		if steps[i].ID == id {
			return &steps[i]
		}
	}
	return nil
}

func copyArgs(args map[string]any) map[string]any {
	data, err := json.Marshal(args)
	if err != nil {
		result := make(map[string]any, len(args))
		maps.Copy(result, args)
		return result
	}
	var result map[string]any
	json.Unmarshal(data, &result)
	return result
}

// validateArgs validates the provided args against the flow's args JSON Schema.
// The "prompt" key is always allowed regardless of the schema definition.
func validateArgs(args map[string]any, schema map[string]any) error {
	if _, ok := args[ReservedPoolArg]; ok {
		return fmt.Errorf("%w: %q holds the runtime's model-pool picks", ErrReservedArg, ReservedPoolArg)
	}
	if len(schema) == 0 {
		return nil
	}

	properties, _ := schema["properties"].(map[string]any)
	requiredList, _ := schema["required"].([]any)

	// Check required fields
	for _, r := range requiredList {
		key, ok := r.(string)
		if !ok {
			continue
		}
		if _, exists := args[key]; !exists {
			return fmt.Errorf("missing required argument %q", key)
		}
	}

	// Type-check provided args against schema properties
	if properties == nil {
		return nil
	}

	additionalProperties := true
	if ap, ok := schema["additionalProperties"]; ok {
		if b, isBool := ap.(bool); isBool {
			additionalProperties = b
		}
	}

	for key, val := range args {
		if key == "prompt" {
			continue
		}
		propSchema, defined := properties[key]
		if !defined {
			if !additionalProperties {
				return fmt.Errorf("unexpected argument %q", key)
			}
			continue
		}
		propMap, ok := propSchema.(map[string]any)
		if !ok {
			continue
		}
		expectedType, _ := propMap["type"].(string)
		if expectedType == "" {
			continue
		}
		if err := checkType(key, val, expectedType); err != nil {
			return err
		}
	}

	return nil
}

func checkType(key string, val any, expectedType string) error {
	switch expectedType {
	case "string":
		if _, ok := val.(string); !ok {
			return fmt.Errorf("argument %q must be a string, got %T", key, val)
		}
	case "number":
		switch val.(type) {
		case float64, float32, int, int64, json.Number:
		default:
			return fmt.Errorf("argument %q must be a number, got %T", key, val)
		}
	case "integer":
		switch v := val.(type) {
		case int, int64:
		case float64:
			if v != float64(int64(v)) {
				return fmt.Errorf("argument %q must be an integer, got float", key)
			}
		case json.Number:
			if _, err := v.Int64(); err != nil {
				return fmt.Errorf("argument %q must be an integer, got %s", key, v)
			}
		default:
			return fmt.Errorf("argument %q must be an integer, got %T", key, val)
		}
	case "boolean":
		if _, ok := val.(bool); !ok {
			return fmt.Errorf("argument %q must be a boolean, got %T", key, val)
		}
	case "array":
		if _, ok := val.([]any); !ok {
			return fmt.Errorf("argument %q must be an array, got %T", key, val)
		}
	case "object":
		if _, ok := val.(map[string]any); !ok {
			return fmt.Errorf("argument %q must be an object, got %T", key, val)
		}
	}
	return nil
}

// withFlowArgs extracts top-level args whose names match the configured
// telemetry.flowArgs patterns and stores them in context for downstream
// Langfuse trace metadata.
func withFlowArgs(ctx context.Context, args map[string]any) context.Context {
	cfg := config.Get()
	if cfg == nil || cfg.Telemetry == nil || len(cfg.Telemetry.FlowArgs) == 0 || len(args) == 0 {
		return ctx
	}
	redacted := config.RedactedFlowArgs()
	extracted := make(map[string]string)
	for _, pattern := range cfg.Telemetry.FlowArgs {
		for k, v := range args {
			if _, secret := redacted[k]; secret {
				continue
			}
			if permission.MatchWildcard(pattern, k) {
				extracted[k] = fmt.Sprintf("%v", v)
			}
		}
	}
	if len(extracted) == 0 {
		return ctx
	}
	return context.WithValue(ctx, tools.FlowArgsContextKey, extracted)
}

// withSuppliedTelemetryArgs returns args with every arg telemetry.flowArgs
// matches replaced by the value the current run supplied, so a step resumed
// from a persisted row, and every step after it, is stamped with the run that
// executes it. args itself is not modified: prompts, routing and
// flow_states.args keep the step's values. A blank supplied value does not
// replace the step's (CD-6432).
func withSuppliedTelemetryArgs(args, supplied map[string]any) map[string]any {
	cfg := config.Get()
	if cfg == nil || cfg.Telemetry == nil || len(cfg.Telemetry.FlowArgs) == 0 || len(supplied) == 0 {
		return args
	}
	var out map[string]any
	for k, v := range supplied {
		if isBlankArg(v) || !matchesAnyPattern(cfg.Telemetry.FlowArgs, k) {
			continue
		}
		if out == nil {
			out = make(map[string]any, len(args)+1)
			maps.Copy(out, args)
		}
		out[k] = v
	}
	if out == nil {
		return args
	}
	return out
}

func isBlankArg(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && strings.TrimSpace(s) == ""
}

func matchesAnyPattern(patterns []string, name string) bool {
	for _, p := range patterns {
		if permission.MatchWildcard(p, name) {
			return true
		}
	}
	return false
}

func dbFlowStateToFlowState(fs db.FlowState, steps []Step) *FlowState {
	var args map[string]any
	if fs.Args.Valid {
		json.Unmarshal([]byte(fs.Args.String), &args)
	}
	output := ""
	if fs.Output.Valid {
		output = fs.Output.String
	}
	iteration := int(fs.Iteration)
	if iteration < 1 {
		// Backfill defensively: pre-migration rows or zero-value reads.
		iteration = 1
	}
	state := &FlowState{
		SessionID:      fs.SessionID,
		RootSessionID:  fs.RootSessionID,
		FlowID:         fs.FlowID,
		StepID:         fs.StepID,
		Status:         FlowStatus(fs.Status),
		Args:           args,
		Output:         output,
		IsStructOutput: fs.IsStructOutput,
		Iteration:      iteration,
		CreatedAt:      fs.CreatedAt,
		UpdatedAt:      fs.UpdatedAt,
	}
	if step := findStep(steps, fs.StepID); step != nil {
		state.BestEffort = step.BestEffort
	}
	return state
}

// envNonInteractiveTaskWaitTimeout is the parsed-once value of the
// OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT environment variable. Zero
// when unset, malformed, or non-positive. Initialised lazily on first
// call to envTaskWaitTimeout.
var (
	envNonInteractiveTaskWaitTimeoutOnce sync.Once
	envNonInteractiveTaskWaitTimeoutVal  time.Duration
)

// envTaskWaitTimeout returns the parsed value of the
// OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT env var. Parsed once at
// first call so SIGHUP-style reloads are explicit (process restart
// required to change). Returns 0 when unset / malformed.
func envTaskWaitTimeout() time.Duration {
	envNonInteractiveTaskWaitTimeoutOnce.Do(func() {
		raw := strings.TrimSpace(os.Getenv("OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT"))
		if raw == "" {
			return
		}
		d, err := time.ParseDuration(raw)
		if err != nil {
			logging.Warn("Invalid OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT; ignoring", "value", raw, "err", err)
			return
		}
		if d <= 0 {
			logging.Warn("OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT must be positive; ignoring", "value", raw)
			return
		}
		envNonInteractiveTaskWaitTimeoutVal = d
	})
	return envNonInteractiveTaskWaitTimeoutVal
}

// stepCtx builds the per-step ctx for the agent.RunWith call. Precedence:
//  1. Step.Timeout (parsed via Step.TimeoutDuration)
//  2. OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT env var
//  3. Parent ctx unwrapped (the parent's own deadline, if any, is the only
//     bound)
//
// forceStructOutputTurn issues exactly one bounded "forcing" wrap-up turn for
// a schema-bearing step whose agent ended with prose and no struct_output. It
// re-invokes the same session with struct_output forced
// (RunOptions.ForceStructOutput, maxTurns=1) and returns the resulting
// non-error struct_output, or nil to fall back to the prose. Best-effort — a
// start error, ErrSessionBusy exhaustion, an errored turn, or a still-missing
// struct_output all return nil (graceful degradation).
//
// onStarted, when non-nil, is invoked exactly once immediately after the turn
// is accepted by the agent service, i.e. only when a model call was really
// issued — see retryStructOutputTurn for why the callers key their
// flow.step.retrying transition off that rather than off entering this
// function.
func (s *service) forceStructOutputTurn(ctx context.Context, agentSvc agentpkg.Service, sessionID string, step Step, onStarted func()) *message.ToolResult {
	// The retry loop's step-scoped context was already cancelled by the time
	// we get here; derive a fresh one from ctx (which already carries the flow
	// telemetry values set earlier in runStep) and re-install the step-scoped
	// base so detached subagents can derive from it, mirroring the loop.
	base, cancel := stepCtx(ctx, step)
	defer cancel()
	forcingCtx := context.WithValue(base, tools.StepScopedContextKey, base)

	// structOutputRetryPrompt, shared with the interactive re-prompt: on a
	// non-interactive step it names the missing primitive AND the schema fields
	// the step owes, which the flow-runtime-resume spec requires of every
	// re-prompt. (The step is non-interactive here, so the prompt's
	// question-tool paragraph is not emitted.)
	forcingPrompt := structOutputRetryPrompt(step)
	runOpts := agentpkg.RunOptions{NonInteractive: true, ForceStructOutput: true}

	// The session's run slot lives in the PROCESS-GLOBAL ledger
	// (internal/llm/agent/session_locks.go). RunWith releases it in the
	// outermost defer of its run goroutine — which runs after the terminal
	// event has already been delivered — so an immediate call here can still
	// observe ErrSessionBusy from the turn we just consumed. That window is
	// microseconds (the remaining defers are a cancel and two map deletes),
	// which is what this short budget is sized for.
	//
	// Post-GENAI-239 the ledger is process-wide, so ErrSessionBusy can in
	// principle also come from a FOREIGN holder — a cron synthetic-commit
	// lock, a bridge-dispatched run, an auto-resume. This budget is
	// deliberately hopeless against those (they last minutes): the right
	// outcome there is to give up fast and leave the re-prompt unspent, which
	// is what onStarted guarantees. The one holder that used to make this
	// realistic — auto-resume grabbing the session between the step's run and
	// this call — can no longer happen: tasks spawned under a step-scoped ctx
	// are flow-owned and never auto-resume, and the ctx built below carries
	// that same step scope.
	var (
		done <-chan agentpkg.AgentEvent
		err  error
	)
	for attempt := 0; attempt < 6; attempt++ {
		done, err = agentSvc.RunWith(forcingCtx, sessionID, forcingPrompt, 1, runOpts)
		if err == nil {
			break
		}
		if !errors.Is(err, agentpkg.ErrSessionBusy) {
			logging.Warn("Forcing struct_output turn failed to start — keeping text fallback", "step", step.ID, "error", err)
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(50 * time.Millisecond):
		}
	}
	if err != nil {
		logging.Warn("Forcing struct_output turn still session-busy after retries — keeping text fallback", "step", step.ID)
		return nil
	}
	if onStarted != nil {
		onStarted()
	}

	ev := <-done
	if ev.Type == agentpkg.AgentEventTypeError {
		logging.Warn("Forcing struct_output turn errored — keeping text fallback", "step", step.ID, "error", ev.Error)
		return nil
	}
	if ev.StructOutput == nil || ev.StructOutput.Content == "" || ev.StructOutput.IsError {
		logging.Warn("Forcing struct_output turn produced no usable struct_output — keeping text fallback", "step", step.ID)
		return nil
	}
	return ev.StructOutput
}

// Always returns a non-nil cancel func; callers MUST invoke it on every
// exit path to release resources.
func stepCtx(parent context.Context, step Step) (context.Context, context.CancelFunc) {
	if step.Timeout != "" {
		// If parsing fails here, we silently fall through to the env-var
		// fallback — validation has already surfaced the bad value (see
		// validateFlow). Treating this as a soft error keeps the runtime
		// resilient to YAML drift.
		if d, err := step.TimeoutDuration(); err == nil && d > 0 {
			return context.WithTimeout(parent, d)
		}
	}
	if d := envTaskWaitTimeout(); d > 0 {
		return context.WithTimeout(parent, d)
	}
	return context.WithCancel(parent)
}

type sessionRunOptionsKey struct{}

func conversationRoot(ctx context.Context, runID string) string {
	if opts, ok := ctx.Value(sessionRunOptionsKey{}).(RunOptions); ok && opts.SessionRootID != "" {
		return opts.SessionRootID
	}
	return runID
}

// ValidateDefinitionArgs is the same admission check used by the standalone runner.
func ValidateDefinitionArgs(f *Flow, args map[string]any) error {
	if err := validateFlow(f); err != nil {
		return err
	}
	return validateArgs(args, f.Spec.Args)
}

func conversationOwnsInteraction(ctx context.Context) bool {
	opts, _ := ctx.Value(sessionRunOptionsKey{}).(RunOptions)
	return opts.ConversationInteraction
}

// resolveStepListingScope resolves the workspace's listingScope against the
// run's live args for one step agent.
func resolveStepListingScope(args map[string]any) agentregistry.ListingScope {
	cfg := config.Get()
	if cfg == nil || cfg.ListingScope == nil {
		return agentregistry.ListingScope{}
	}
	return tools.ResolveListingScope(cfg.ListingScope, func(path string) (any, bool) {
		return resolveArgsPath(args, path)
	})
}
