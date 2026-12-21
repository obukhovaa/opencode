package provider

import (
	"encoding/json"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"strings"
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
			renderers := map[string]func([]message.Message) any{
				"anthropic": func(input []message.Message) any { return ac.convertMessagesUnfiltered(input) },
				"openai":    func(input []message.Message) any { return (&openaiClient{}).convertMessages(input) },
				"gemini":    func(input []message.Message) any { return (&geminiClient{}).convertMessages(input) },
				"kimi":      func(input []message.Message) any { return ac.kimiTokenMessages(input) },
			}
			// The two name lines must stay separated by the first file's block.
			for name, render := range renderers {
				t.Run(name, func(t *testing.T) {
					input := []message.Message{{Role: message.User, Parts: append([]message.ContentPart(nil), parts...)}}
					before, e := json.Marshal(render(input))
					require.NoError(t, e)
					require.Contains(t, string(before), "Attached file: first.pdf")
					require.Contains(t, string(before), "Attached file: second.csv")
					for i, p := range input[0].Parts {
						if b, ok := p.(message.BinaryContent); ok {
							b.Name = "hidden alternate name"
							input[0].Parts[i] = b
						}
					}
					after, e := json.Marshal(render(input))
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

// Frozen payloads were captured from the pre-implementation public base
// a24f59a06502f77544f586ed8109270ddc0d55bb using the pinned SDKs.
func TestLegacyAttachmentProviderPayloadParity(t *testing.T) {
	for _, fixture := range []struct {
		name, mime string
		data       []byte
	}{
		{"image", "image/png", testPNG(t)}, {"pdf", "application/pdf", []byte("%PDF-1.7")}, {"csv", "text/csv", []byte("a,b\n1,2")},
	} {
		renderers := map[string]func([]message.Message) any{
			"anthropic": func(input []message.Message) any {
				return (&anthropicClient{options: anthropicOptions{disableCache: true}}).convertMessagesUnfiltered(input)
			},
			"openai": func(input []message.Message) any { return (&openaiClient{}).convertMessages(input) },
			"gemini": func(input []message.Message) any { return (&geminiClient{}).convertMessages(input) },
			"kimi":   func(input []message.Message) any { return (&anthropicClient{}).kimiTokenMessages(input) },
		}
		for provider, render := range renderers {
			t.Run(provider+"/"+fixture.name, func(t *testing.T) {
				want, err := os.ReadFile(filepath.Join("testdata", "legacy-attachments", provider+"-"+fixture.name+".json"))
				require.NoError(t, err)
				if provider == "gemini" {
					// Gemini requires the complete IANA MIME type; retain every other wire field.
					want = []byte(strings.ReplaceAll(string(want), `"mimeType": "`+strings.SplitN(fixture.mime, "/", 2)[1]+`"`, `"mimeType": "`+fixture.mime+`"`))
				}
				for _, name := range []string{"", "telemetry-only alternate name"} {
					input := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "legacy caption"}, message.BinaryContent{Name: name, MIMEType: fixture.mime, Data: append([]byte(nil), fixture.data...)}}}}
					got, err := json.Marshal(render(input))
					require.NoError(t, err)
					require.JSONEq(t, string(want), string(got))
				}
			})
		}
	}
}
