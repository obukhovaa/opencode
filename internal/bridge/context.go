package bridge

import "context"

// ExternalQuestionContext carries the values the "external" channel's
// question relay frame needs that don't fit the fixed
// bridge.InteractiveQuestionSender signature: the question.Request id
// (the consumer answers against it — SendInteractiveQuestion has no
// requestId parameter) and whether the originating prompt allows
// multiple selections. The opencode sessionId is a SEPARATE context key
// (ContextWithSessionID) because it applies to every outbound send, not
// only questions.
//
// The Mattermost adapter also uses RequestID when signing ordinary daemon
// buttons. ConversationID distinguishes a managed flow from a chat turn.
type ExternalQuestionContext struct {
	ConversationID string
	RequestID      string
	Multiple       bool
}

type ctxKeySessionID struct{}
type ctxKeyExternalQuestion struct{}

// ContextWithSessionID returns a copy of ctx carrying sessionID. Read back
// with SessionIDFromContext.
func ContextWithSessionID(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, ctxKeySessionID{}, sessionID)
}

// SessionIDFromContext returns the sessionID stamped by
// ContextWithSessionID, if any.
func SessionIDFromContext(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(ctxKeySessionID{}).(string)
	return v, ok
}

// ContextWithExternalQuestion returns a copy of ctx carrying q, read back
// with ExternalQuestionFromContext. Stamped by QuestionRouter.handleNewRequest
// ahead of calling SendInteractiveQuestion so the "external" adapter can
// recover the requestId and multiple-choice flag the fixed
// InteractiveQuestionSender signature has no room for.
func ContextWithExternalQuestion(ctx context.Context, q ExternalQuestionContext) context.Context {
	return context.WithValue(ctx, ctxKeyExternalQuestion{}, q)
}

// ExternalQuestionFromContext returns the ExternalQuestionContext stamped
// by ContextWithExternalQuestion, if any.
func ExternalQuestionFromContext(ctx context.Context) (ExternalQuestionContext, bool) {
	v, ok := ctx.Value(ctxKeyExternalQuestion{}).(ExternalQuestionContext)
	return v, ok
}

// SessionFlowEventContext carries durable event identity to external relays.
// It never changes the underlying user-visible peer or question session.
type SessionFlowEventContext struct {
	ID       string `json:"id"`
	RunID    string `json:"runId"`
	Type     string `json:"type"`
	Sequence int64  `json:"sequence"`
	Fence    int64  `json:"fence"`
}
type sessionFlowEventKey struct{}

func ContextWithSessionFlowEvent(ctx context.Context, event SessionFlowEventContext) context.Context {
	return context.WithValue(ctx, sessionFlowEventKey{}, event)
}
func SessionFlowEventFromContext(ctx context.Context) (SessionFlowEventContext, bool) {
	event, ok := ctx.Value(sessionFlowEventKey{}).(SessionFlowEventContext)
	return event, ok
}
