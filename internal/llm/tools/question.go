package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/opencode-ai/opencode/internal/permission"
	"github.com/opencode-ai/opencode/internal/question"
)

const QuestionToolName = "question"

// QuestionDismissedMessage is the error result of a question the user
// dismissed or whose run was cancelled while it waited.
const QuestionDismissedMessage = "The user dismissed the question"

const questionDescription = `Use this tool when you need to ask the user questions during execution. This allows you to:
1. Gather user preferences or requirements
2. Clarify ambiguous instructions
3. Get decisions on implementation choices as you work
4. Offer choices to the user about what direction to take

Usage notes:
- When ` + "`custom`" + ` is enabled (default), a "Type your own answer" option is added automatically; don't include "Other" or catch-all options
- Answers are returned as arrays of labels; set ` + "`multiple: true`" + ` to allow selecting more than one
- If you recommend a specific option, make that the first option in the list and add "(Recommended)" at the end of the label
- The user never sees your thinking, and text you write before this call may not reach them. Put any answer or finding in ` + "`message`" + `; it is shown to the user word for word directly above the question.`

type questionTool struct {
	service     question.Service
	permissions permission.Service
}

type questionParams struct {
	Message   string            `json:"message,omitempty"`
	Questions []question.Prompt `json:"questions"`
}

func (q *questionTool) Info() ToolInfo {
	return ToolInfo{
		Name:        QuestionToolName,
		Description: questionDescription,
		Parameters: map[string]any{
			"message": map[string]any{
				"type":        "string",
				"description": "Your answer or finding, word for word. The user sees it as a plain chat message directly above the question. Put the answer here, not in reply text before this call.",
			},
			"questions": map[string]any{
				"type":        "array",
				"description": "Questions to ask the user",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"question": map[string]any{
							"type":        "string",
							"description": "Complete question text",
						},
						"options": map[string]any{
							"type":        "array",
							"description": "Available choices",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"label": map[string]any{
										"type":        "string",
										"description": "Display text (1-5 words, concise)",
									},
									"description": map[string]any{
										"type":        "string",
										"description": "Explanation of choice",
									},
								},
								"required": []string{"label", "description"},
							},
						},
						"multiple": map[string]any{
							"type":        "boolean",
							"description": "Allow selecting multiple choices (default: false)",
						},
						"custom": map[string]any{
							"type":        "boolean",
							"description": "Allow typing a custom answer (default: true)",
						},
					},
					"required": []string{"question", "options"},
				},
			},
		},
		Required: []string{"questions"},
	}
}

func (q *questionTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params questionParams
	if err := json.Unmarshal([]byte(call.Input), &params); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("Invalid parameters: %s", err.Error())), nil
	}

	if len(params.Questions) == 0 {
		return NewTextErrorResponse("At least one question is required"), nil
	}

	// Validate each question has options or custom enabled
	for i, prompt := range params.Questions {
		if len(prompt.Options) == 0 && !prompt.IsCustomEnabled() {
			return NewTextErrorResponse(fmt.Sprintf("Question %d has no options and custom answers are disabled", i+1)), nil
		}
	}

	sessionID, _ := GetContextValues(ctx)
	if sessionID == "" {
		return NewTextErrorResponse("No active session"), nil
	}

	// Auto-answer (first option — the tool description instructs the LLM
	// to put the recommended one first) ONLY when nobody can answer:
	// an unattended session, i.e. a headless `opencode -p` run or a flow
	// step (permission.Service.MarkUnattendedSession, inherited by
	// task-tool subagents through the session link chain).
	//
	// Auto-approve alone is NOT enough. An attended surface — the TUI
	// with auto-approve on, a chat-bridge session, an API client — must
	// still see the real prompt: auto-approve is about tool permissions,
	// not about answering the user's questions for them.
	//
	// EXCEPTION: when the session is marked as interactive (i.e. it's an
	// `interactive: true` flow step bound to a human reviewer via the
	// chat bridge), DO NOT auto-answer. The whole point of the
	// interactive step is that the human picks the answer — auto-answering
	// would silently steal that turn and the bridge roundtrip would never
	// happen. Defer to q.service.Ask which publishes the request to the
	// broker so the surface (TUI dialog, bridge fan-out to
	// Slack/Telegram/Mattermost, API SSE) can collect the human reply.
	if QuestionsAutoAnswered(q.permissions, sessionID) {
		answers := make([][]string, len(params.Questions))
		for i, prompt := range params.Questions {
			if len(prompt.Options) > 0 {
				answers[i] = []string{prompt.Options[0].Label}
			} else {
				answers[i] = []string{}
			}
		}
		return q.formatResponse(params.Questions, answers), nil
	}

	askCtx := question.WithToolCallID(ctx, call.ID)
	if message := strings.TrimSpace(params.Message); message != "" {
		askCtx = question.WithMessage(askCtx, message)
	}
	var followUp *question.FollowUp
	askCtx = question.WithFollowUpReceiver(askCtx, func(f *question.FollowUp) { followUp = f })
	answers, err := q.service.Ask(askCtx, sessionID, params.Questions)
	if err != nil {
		// A question closed as unanswered is not a failure: the user spoke
		// about something else, and the note says so.
		var unanswered *question.UnansweredError
		if errors.As(err, &unanswered) {
			return NewTextResponse(unanswered.Note), nil
		}
		return NewTextErrorResponse(QuestionDismissedMessage), nil
	}

	response := q.formatResponse(params.Questions, answers)
	response.UserInputDelivered = true
	response.FollowUp = followUp
	return response, nil
}

func (q *questionTool) formatResponse(questions []question.Prompt, answers [][]string) ToolResponse {
	parts := make([]string, 0, len(questions))
	for i, prompt := range questions {
		var answerText string
		if i < len(answers) && len(answers[i]) > 0 {
			answerText = strings.Join(answers[i], ", ")
		} else {
			answerText = "Unanswered"
		}
		parts = append(parts, fmt.Sprintf("%q=%q", prompt.Question, answerText))
	}

	title := fmt.Sprintf("Asked %d question", len(questions))
	if len(questions) > 1 {
		title += "s"
	}

	return WithResponseMetadata(
		NewTextResponse(fmt.Sprintf("User has answered your questions: %s. You can now continue with the user's answers in mind.", strings.Join(parts, ", "))),
		map[string]any{"title": title},
	)
}

func (q *questionTool) AllowParallelism(_ ToolCall, _ []ToolCall) bool {
	return false
}

// QuestionsAutoAnswered reports whether question calls of sessionID are
// answered automatically with each prompt's first option instead of
// reaching a person: an auto-approved, unattended session that is not an
// interactive flow step. See Run for why each mark matters.
func QuestionsAutoAnswered(permissions permission.Service, sessionID string) bool {
	return permissions != nil &&
		permissions.IsAutoApproveSession(sessionID) &&
		permissions.IsUnattendedSession(sessionID) &&
		!permissions.IsInteractiveSession(sessionID)
}

func (q *questionTool) IsBaseline() bool {
	return true
}

func NewQuestionTool(service question.Service, permissions permission.Service) BaseTool {
	return &questionTool{service: service, permissions: permissions}
}
