package service

import (
	"strconv"
	"strings"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/question"
)

// typedVerbatim reports whether the inbound is text a person typed on the
// external channel. Its client renders choices as controls and stamps a click
// as a button, so typed text is the person's own words: the agent gets it as
// typed, and it is never taken for a repeated click. An unstamped inbound and
// every other channel keep the shared reply parsing.
func typedVerbatim(in bridge.Inbound) bool {
	return in.Peer.Channel == externalChannel && in.Source == bridge.InboundSourceMessage
}

// inboundQuestionAnswers converts an inbound into the answers of a pending
// question. numbered says whether its peer was shown the numbered list.
func inboundQuestionAnswers(in bridge.Inbound, prompts []question.Prompt, numbered bool) [][]string {
	if typedVerbatim(in) && len(prompts) > 0 && strings.TrimSpace(in.Text) != "" &&
		!(numbered && picksByNumber(in.Text, prompts[0])) {
		out := make([][]string, len(prompts))
		out[0] = []string{in.Text}
		return out
	}
	return inputQuestionAnswers(in.Text, prompts, len(in.Attachments) > 0)
}

// picksByNumber reports whether the whole reply is option numbers from the
// numbered list: one, or several separated by commas on a Multiple prompt.
func picksByNumber(text string, p question.Prompt) bool {
	tokens := questionAnswerTokens(text, p)
	for _, tok := range tokens {
		if n, err := strconv.Atoi(tok); err != nil || n < 1 || n > len(p.Options) {
			return false
		}
	}
	return len(tokens) > 0
}

// markNumbered records that peer is sent the question as a numbered list.
func (r *QuestionRouter) markNumbered(pend *pendingQuestion, peer bridge.PeerRef) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if pend.numbered == nil {
		pend.numbered = map[bridge.PeerRef]bool{}
	}
	pend.numbered[numberedKey(peer)] = true
}

// numberedShown reports whether peer was sent the pending question as a
// numbered list.
func (r *QuestionRouter) numberedShown(sessionID, requestID string, peer bridge.PeerRef) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	pend := r.pending[sessionID]
	return pend != nil && pend.requestID == requestID && pend.numbered[numberedKey(peer)]
}

// numberedKey is a peer's address without the mention, which only an
// outbound carries.
func numberedKey(p bridge.PeerRef) bridge.PeerRef {
	p.Mention = ""
	return p
}
