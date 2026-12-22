package app

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opencode-ai/opencode/internal/flow"
	"github.com/opencode-ai/opencode/internal/flowrun"
	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/question"
)

func TestStoredInboxAcknowledgementDoesNotWriteBusyRoot(t *testing.T) {
	for _, files := range []bool{false, true} {
		name := "text"
		if files {
			name = "files"
		}
		t.Run(name, func(t *testing.T) {
			a, run, ctx, _ := inputRun(t)
			root := run.record.ConversationID
			child, err := a.Sessions.CreateFlowSession(ctx, "busy-root-step", root, "step")
			require.NoError(t, err)
			input := FlowSteeringMessage{ID: "steering", Text: "new direction"}
			if files {
				input.Attachments = fileInput("steering").Attachments
			}
			require.NoError(t, a.QueueFlowMessages(question.WithSteeringQuestion(ctx, ""), root, []FlowSteeringMessage{input}))
			pending, err := a.FlowRuns.PeekInbox(ctx, run.record.ID)
			require.NoError(t, err)
			args := map[string]any{}
			selection, err := freezeFlowInbox(run.record.ID, flow.StepEntry{SessionID: child.ID, Iteration: 1}, args, pending)
			require.NoError(t, err)
			// InputStored acknowledges only after the step's input has persisted.
			_, err = a.Messages.Create(ctx, child.ID, message.CreateMessageParams{ID: selection.MessageID, Role: message.User, Parts: flowInputParts(input)})
			require.NoError(t, err)
			_, err = a.Messages.Create(ctx, root, message.CreateMessageParams{Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "running-tool", Name: "work", Finished: true}}})
			require.NoError(t, err)
			owner := agentpkg.NewForTest(nil, a.Sessions, a.Messages, nil)
			require.True(t, owner.TryLockSession(root))
			t.Cleanup(func() { owner.UnlockSession(root) })
			require.NoError(t, a.ackStoredInbox(ctx, run, args))
			require.NoError(t, a.ackStoredInbox(ctx, run, args))
			roots, err := a.Messages.List(ctx, root)
			require.NoError(t, err)
			require.Len(t, roots, 1, "child acknowledgement must not insert between root tool call and result")
			steps, err := a.Messages.List(ctx, child.ID)
			require.NoError(t, err)
			require.Len(t, steps, 1)
			require.True(t, flowInputPartsEqual(steps[0].Parts, flowInputParts(input)))
			pending, err = a.FlowRuns.PeekInbox(ctx, run.record.ID)
			require.NoError(t, err)
			require.Empty(t, pending)
			events, err := a.ReplayFlowEvents(ctx, root, "", 100)
			require.NoError(t, err)
			require.Len(t, events, 1)
		})
	}
}

func TestStoredInteractionRespectsBusyRootOwnership(t *testing.T) {
	for _, targetRoot := range []bool{false, true} {
		for _, files := range []bool{false, true} {
			name := "child-text"
			if targetRoot {
				name = "root-text"
			}
			if files {
				name += "-files"
			}
			t.Run(name, func(t *testing.T) {
				a, run, ctx, _ := inputRun(t)
				root := run.record.ConversationID
				child, err := a.Sessions.CreateFlowSession(ctx, "interaction-step", root, "step")
				require.NoError(t, err)
				target := child.ID
				if targetRoot {
					target = root
				}
				input := FlowSteeringMessage{ID: "targeted", Text: "new direction", TargetSessionID: target}
				if files {
					input.Attachments = fileInput("targeted").Attachments
				}
				payload, err := json.Marshal(input)
				require.NoError(t, err)
				_, _, err = a.FlowRuns.QueueInbox(ctx, run.record.ID, input.ID, payload)
				require.NoError(t, err)
				_, err = a.Messages.Create(ctx, root, message.CreateMessageParams{Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "running-tool", Name: "work", Finished: true}}})
				require.NoError(t, err)
				if targetRoot {
					// The root's own drain runs after its tool result, even while
					// its Run still owns the session slot.
					_, err = a.Messages.Create(ctx, root, message.CreateMessageParams{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "running-tool", Name: "work", Content: "done"}}})
					require.NoError(t, err)
				}
				owner := agentpkg.NewForTest(nil, a.Sessions, a.Messages, nil)
				require.True(t, owner.TryLockSession(root))
				t.Cleanup(func() { owner.UnlockSession(root) })
				delivered, err := a.drainStoredInteraction(ctx, run, target)
				require.NoError(t, err)
				require.Len(t, delivered, 1)
				require.True(t, flowInputPartsEqual(delivered[0].Parts, flowInputParts(input)))
				again, err := a.drainStoredInteraction(ctx, run, target)
				require.NoError(t, err)
				require.Empty(t, again)
				roots, err := a.Messages.List(ctx, root)
				require.NoError(t, err)
				if targetRoot {
					require.Len(t, roots, 3)
					require.Equal(t, message.Tool, roots[1].Role)
					require.Equal(t, delivered[0].ID, roots[2].ID)
				} else {
					require.Len(t, roots, 1, "child input must not splice the busy root history")
				}
			})
		}
	}
}

func TestStoredMixedBatchKeepsOneTargetAndItemOrder(t *testing.T) {
	for _, fileIndex := range []int{0, 2, -1} {
		name := "files-first"
		if fileIndex == 2 {
			name = "files-last"
		} else if fileIndex == -1 {
			name = "legacy-text-only"
		}
		t.Run(name, func(t *testing.T) {
			a, run, ctx, _ := inputRun(t)
			root := run.record.ConversationID
			inputs := []FlowSteeringMessage{{ID: "one", Text: "first"}, {ID: "two", Text: "second"}, {ID: "three", Text: "third"}}
			if fileIndex >= 0 {
				inputs[fileIndex].Attachments = fileInput(inputs[fileIndex].ID).Attachments
			}
			require.NoError(t, a.QueueFlowMessages(question.WithSteeringQuestion(ctx, ""), root, inputs))
			_, err := a.FlowRuns.PutQuestion(ctx, run.lease, flowrun.Question{ID: "new-question", RequestID: "new-request", SessionID: "new-step", StepID: "new", Descriptor: json.RawMessage(`{}`)})
			require.NoError(t, err)
			_, claimed, err := a.FlowRuns.TargetInbox(ctx, run.lease, "new-question", "new directions")
			require.NoError(t, err)
			if fileIndex < 0 {
				require.Len(t, claimed, len(inputs), "text-only input keeps legacy question targeting")
			} else {
				require.Empty(t, claimed, "a later question must not split text away from batch files")
			}
			pending, err := a.FlowRuns.PeekInbox(ctx, run.record.ID)
			require.NoError(t, err)
			require.Len(t, pending, len(inputs))
			for i, row := range pending {
				var stored FlowSteeringMessage
				require.NoError(t, json.Unmarshal(row.Payload, &stored))
				require.Equal(t, inputs[i].ID, stored.ID)
				require.Equal(t, inputs[i].Text, stored.Text)
				require.Equal(t, inputs[i].Attachments, stored.Attachments)
				require.Equal(t, fileIndex >= 0, stored.NoQuestionRetarget)
				if fileIndex >= 0 {
					require.Empty(t, stored.TargetSessionID)
				} else {
					require.Equal(t, "new-step", stored.TargetSessionID)
				}
			}
			if fileIndex >= 0 {
				args := map[string]any{}
				selection, err := freezeFlowInbox(run.record.ID, flow.StepEntry{SessionID: "next-step", Iteration: 1}, args, pending)
				require.NoError(t, err)
				require.Equal(t, "first\n\nsecond\n\nthird", args["user_steering"])
				require.Equal(t, inputs[fileIndex].Attachments, selection.Attachments)
				group, err := readFlowInboxGroup(args)
				require.NoError(t, err)
				require.Equal(t, []string{pending[0].ID, pending[1].ID, pending[2].ID}, group.IDs)
			}
		})
	}
}
