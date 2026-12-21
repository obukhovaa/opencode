package question

import (
	"context"
	"errors"
	"sync"

	"github.com/google/uuid"
	"github.com/opencode-ai/opencode/internal/inbox"
	"github.com/opencode-ai/opencode/internal/pubsub"
)

var ErrQuestionRejected = errors.New("the user dismissed the question")

// UnansweredError is what Ask returns for a question closed through
// Unanswered: the user did not answer it, and Note tells the agent why
// (for example, that they sent messages instead).
type UnansweredError struct {
	Note string
}

func (e *UnansweredError) Error() string { return e.Note }

// Option represents a selectable choice for a question.
type Option struct {
	Label       string `json:"label"`       // Display text (1-5 words, concise)
	Description string `json:"description"` // Explanation of choice
}

// Prompt represents a single question with its options.
type Prompt struct {
	Question string   `json:"question"`           // Complete question text
	Options  []Option `json:"options"`            // Available choices
	Multiple bool     `json:"multiple,omitempty"` // Allow selecting multiple choices
	Custom   *bool    `json:"custom,omitempty"`   // Allow typing a custom answer (default: true)
}

// IsCustomEnabled returns whether custom answers are allowed (defaults to true).
func (p Prompt) IsCustomEnabled() bool {
	return p.Custom == nil || *p.Custom
}

// Request represents a pending question request from an agent.
type Request struct {
	FlowRunID  string   `json:"flow_run_id,omitempty"`
	ToolCallID string   `json:"tool_call_id,omitempty"`
	ID         string   `json:"id"`
	SessionID  string   `json:"session_id"`
	Questions  []Prompt `json:"questions"`
	// Message is the agent's answer or finding, shown to the person word
	// for word directly above the questions.
	Message string `json:"message,omitempty"`
}

// Service coordinates question requests between agents and the UI.
type Service interface {
	pubsub.Suscriber[Request]
	// Ask blocks until the user responds or ctx is cancelled.
	// Returns one answer per question (each answer is a slice of selected labels).
	Ask(ctx context.Context, sessionID string, questions []Prompt) ([][]string, error)
	// Reply resolves a pending question request with user answers.
	Reply(requestID string, answers [][]string, followUp ...*FollowUp) error
	// Reject dismisses a pending question request.
	Reject(requestID string) error
	// Unanswered closes a pending question request without an answer.
	// Its Ask returns an *UnansweredError carrying note.
	Unanswered(requestID string, note string, beforeWake ...func()) error
	// List returns all currently pending question requests.
	List() []Request
}

// FollowUp travels with a successful answer, never through a separate queue.
type FollowUp struct {
	Failed       func()
	Stored       func()
	SourceID     string
	SourceDigest string
	Origin       []byte
	Text         string
	Attachments  []inbox.Attachment
	Release      func()
}

type answerResult struct {
	answers  [][]string
	followUp *FollowUp
	err      error
}
type pendingEntry struct {
	request Request
	result  chan answerResult
}

type questionService struct {
	*pubsub.Broker[Request]
	pending sync.Map // requestID -> *pendingEntry
}

func (s *questionService) Ask(ctx context.Context, sessionID string, questions []Prompt) ([][]string, error) {
	requestID := uuid.New().String()
	request := Request{
		FlowRunID:  FlowRunIDFromContext(ctx),
		ToolCallID: ToolCallIDFromContext(ctx),
		ID:         requestID,
		SessionID:  sessionID,
		Questions:  questions,
		Message:    MessageFromContext(ctx),
	}
	entry := &pendingEntry{request: request, result: make(chan answerResult, 1)}

	s.pending.Store(requestID, entry)
	defer s.pending.Delete(requestID)

	if hook, _ := ctx.Value(startHookKey{}).(StartHook); hook != nil {
		if err := hook(ctx, request); err != nil {
			return nil, err
		}
	}
	// A durable owner may settle a replayed question or consume queued input
	// before any widget is published. Never resurrect that closed request.
	if _, live := s.pending.Load(requestID); live {
		s.Publish(pubsub.CreatedEvent, request)
	}

	var result answerResult
	select {
	case result = <-entry.result:
	case <-ctx.Done():
		if _, live := s.pending.LoadAndDelete(requestID); live {
			return nil, ErrQuestionRejected
		}
		// A reply already won ownership. Receive its files with its answer rather
		// than racing cancellation into an orphaned successful hand-off.
		result = <-entry.result
	}
	if result.followUp != nil {
		if receive, ok := ctx.Value(followUpKey{}).(func(*FollowUp)); ok {
			receive(result.followUp)
		} else if result.followUp.Release != nil {
			result.followUp.Release()
		}
	}
	return result.answers, result.err
}

func (s *questionService) Reply(requestID string, answers [][]string, followUp ...*FollowUp) error {
	var f *FollowUp
	if len(followUp) > 0 {
		f = followUp[0]
	}
	return s.settle(requestID, answerResult{answers: answers, followUp: f})
}
func (s *questionService) Reject(requestID string) error {
	return s.settle(requestID, answerResult{err: ErrQuestionRejected})
}
func (s *questionService) Unanswered(requestID string, note string, beforeWake ...func()) error {
	return s.settle(requestID, answerResult{err: &UnansweredError{Note: note}}, beforeWake...)
}
func (s *questionService) settle(requestID string, result answerResult, beforeWake ...func()) error {
	value, ok := s.pending.LoadAndDelete(requestID)
	if !ok {
		return errors.New("question request not found")
	}
	// Claim settlement before queueing input, and queue before the waiter wakes.
	for _, f := range beforeWake {
		if f != nil {
			f()
		}
	}
	value.(*pendingEntry).result <- result
	return nil
}

type followUpKey struct{}

// WithFollowUpReceiver hands an answer's files to the waiting tool call.
func WithFollowUpReceiver(ctx context.Context, receive func(*FollowUp)) context.Context {
	return context.WithValue(ctx, followUpKey{}, receive)
}

func (s *questionService) List() []Request {
	var requests []Request
	s.pending.Range(func(_, value any) bool {
		entry := value.(*pendingEntry)
		requests = append(requests, entry.request)
		return true
	})
	return requests
}

func NewService() Service {
	return &questionService{
		Broker: pubsub.NewBroker[Request](),
	}
}

type toolCallIDKey struct{}

func WithToolCallID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, toolCallIDKey{}, id)
}
func ToolCallIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(toolCallIDKey{}).(string)
	return id
}

type messageKey struct{}

// WithMessage carries the message Ask puts on the request it publishes.
func WithMessage(ctx context.Context, message string) context.Context {
	return context.WithValue(ctx, messageKey{}, message)
}
func MessageFromContext(ctx context.Context) string {
	message, _ := ctx.Value(messageKey{}).(string)
	return message
}

// DurableDescriptor and DurableAnswer retain a question's logical tool identity
// across worker replacement; credentials and transport widgets are not stored.
type DurableDescriptor struct {
	Questions  []Prompt `json:"questions"`
	ToolCallID string   `json:"toolCallId"`
	Message    string   `json:"message,omitempty"`
}
type DurableAnswer struct {
	AttachmentDigest string     `json:"attachmentDigest,omitempty"`
	Unanswered       string     `json:"unanswered,omitempty"`
	Answers          [][]string `json:"answers"`
	Rejected         bool       `json:"rejected"`
}

type flowRunIDKey struct{}

func WithFlowRunID(ctx context.Context, runID string) context.Context {
	return context.WithValue(ctx, flowRunIDKey{}, runID)
}
func FlowRunIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(flowRunIDKey{}).(string)
	return id
}
func InheritFlowRunID(dst, src context.Context) context.Context {
	if id := FlowRunIDFromContext(src); id != "" {
		dst = WithFlowRunID(dst, id)
	}
	if hook, _ := src.Value(startHookKey{}).(StartHook); hook != nil {
		dst = WithStartHook(dst, hook)
	}
	return dst
}

type steeringQuestionKey struct{}

// WithSteeringQuestion carries an adapter-selected visible request, never a
// caller-provided question ID. Presence with an empty ID explicitly means that
// no question was visible; a stale hint must not select another pending request.
func WithSteeringQuestion(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, steeringQuestionKey{}, requestID)
}
func SteeringQuestion(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(steeringQuestionKey{}).(string)
	return id, ok
}

// StartHook persists or settles a controller-owned question before fan-out.
// Ordinary questions have no hook and preserve their existing behavior.
type StartHook func(context.Context, Request) error
type startHookKey struct{}

func WithStartHook(ctx context.Context, hook StartHook) context.Context {
	return context.WithValue(ctx, startHookKey{}, hook)
}
