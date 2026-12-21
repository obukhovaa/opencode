package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/opencode-ai/opencode/internal/app"
	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/flowrun"
	"github.com/opencode-ai/opencode/internal/inbox"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/question"
)

const answerFileFollowUp = "The user sent these files with their answer."

func inboundFollowUp(in bridge.Inbound) *question.FollowUp {
	if len(in.Attachments) == 0 {
		return nil
	}
	origin, _ := json.Marshal(in.Peer)
	f := &question.FollowUp{Text: answerFileFollowUp, Release: in.ReleaseAttachments, Stored: in.AttachmentDelivered, Failed: in.AttachmentFailed, SourceID: in.MessageID, Origin: origin}
	if in.MessageID != "" {
		f.SourceDigest = digestIdentity([]string{in.Text, followUpDigestWithoutText(in.Attachments)})
	}
	for _, a := range in.Attachments {
		name := a.FileName
		if name == "" && a.FilePath != "" {
			name = filepath.Base(a.FilePath)
		}
		f.Attachments = append(f.Attachments, inbox.Attachment{Name: name, MIMEType: a.MimeType, Data: a.Content})
	}
	return f
}
func followUpAttachments(f *question.FollowUp) []message.Attachment {
	if f == nil {
		return nil
	}
	a := make([]message.Attachment, len(f.Attachments))
	for i, v := range f.Attachments {
		a[i] = message.Attachment{FileName: v.Name, MimeType: v.MIMEType, Content: v.Data}
	}
	return a
}
func followUpDigest(f *question.FollowUp) string {
	return message.AttachmentDigest(followUpAttachments(f))
}

// With files, only a wholly matched option list selects options. Otherwise the
// complete typed text is the first answer, even when custom answers are off.
func parseFileQuestionAnswers(text string, prompts []question.Prompt) [][]string {
	out := make([][]string, len(prompts))
	if len(prompts) == 0 {
		return out
	}
	p := prompts[0]
	tokens := questionAnswerTokens(text, p)
	picks := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		if label, ok := matchOptionLabel(p, tok); ok {
			picks = append(picks, label)
			continue
		}
		if n, err := strconv.Atoi(tok); err == nil && n >= 1 && n <= len(p.Options) {
			picks = append(picks, p.Options[n-1].Label)
			continue
		}
		out[0] = []string{strings.TrimSpace(text)}
		return out
	}
	out[0] = picks
	return out
}
func inputQuestionAnswers(text string, prompts []question.Prompt, files bool) [][]string {
	if files {
		return parseFileQuestionAnswers(text, prompts)
	}
	return parseQuestionAnswers(text, prompts)
}
func durableFileFollowUp(record flowrun.Question, f *question.FollowUp) []flowrun.Inbox {
	if f == nil {
		return nil
	}
	digest := followUpDigest(f)
	raw, _ := json.Marshal([]string{record.ID, digest})
	sum := sha256.Sum256(raw)
	id := "answer-files-" + hex.EncodeToString(sum[:])
	steering := app.FlowSteeringMessage{SourceID: f.SourceID, SourceDigest: f.SourceDigest, Origin: f.Origin, ID: id, Text: f.Text, Attachments: followUpAttachments(f), AttachmentDigest: digest, FollowUp: true, TargetSessionID: record.SessionID, TargetStepID: record.StepID}
	payload, _ := json.Marshal(steering)
	return []flowrun.Inbox{{ID: id, RunID: record.RunID, Payload: payload}}
}

func followUpDigestWithoutText(files []bridge.Attachment) string {
	return message.AttachmentDigest(translateAttachments(files))
}
