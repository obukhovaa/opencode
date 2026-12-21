package provider

import (
	"encoding/json"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestAttachmentProviderPartOrderAndNameIndependence(t *testing.T) {
	for _, caption := range []string{"", "caption"} {
		t.Run(caption, func(t *testing.T) {
			var parts []message.ContentPart
			if caption != "" {
				parts = append(parts, message.TextContent{Text: caption})
			}
			parts = append(parts, message.AttachmentParts(message.Attachment{FileName: "first.pdf", MimeType: "application/pdf", Content: []byte("%PDF-1.7")}, message.Attachment{FileName: "second.csv", MimeType: "text/csv", Content: []byte("a,b")})...)
			msgs := []message.Message{{Role: message.User, Parts: parts}}
			ac := &anthropicClient{options: anthropicOptions{disableCache: true}}
			renderers := map[string]func() any{
				"anthropic": func() any { return ac.convertMessagesUnfiltered(msgs) },
				"openai":    func() any { return (&openaiClient{}).convertMessages(msgs) },
				"gemini":    func() any { return (&geminiClient{}).convertMessages(msgs) },
				"kimi":      func() any { return ac.kimiTokenMessages(msgs) },
			}
			// The two name lines must stay separated by the first file's block.
			for name, render := range renderers {
				t.Run(name, func(t *testing.T) {
					before, e := json.Marshal(render())
					require.NoError(t, e)
					require.Contains(t, string(before), "Attached file: first.pdf")
					require.Contains(t, string(before), "Attached file: second.csv")
					for i, p := range msgs[0].Parts {
						if b, ok := p.(message.BinaryContent); ok {
							b.Name = "hidden alternate name"
							msgs[0].Parts[i] = b
						}
					}
					after, e := json.Marshal(render())
					require.NoError(t, e)
					require.JSONEq(t, string(before), string(after))
				})
			}
			blocks := ac.convertMessagesUnfiltered(msgs)[0].Content
			offset := 0
			if caption != "" {
				offset = 1
			}
			require.Len(t, blocks, offset+4)
			require.Contains(t, blocks[offset].OfText.Text, "first.pdf")
			require.Contains(t, blocks[offset+2].OfText.Text, "second.csv")
			gm := (&geminiClient{}).convertMessages(msgs)[0].Parts
			require.Equal(t, "application/pdf", gm[offset+1].InlineData.MIMEType)
			require.Equal(t, "text/csv", gm[offset+3].InlineData.MIMEType)
		})
	}
}
