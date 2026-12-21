package message

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAttachmentPartsNamesAndOrder(t *testing.T) {
	data := []byte("pdf")
	parts := AttachmentParts(Attachment{FileName: "book.pdf", MimeType: "application/pdf", Content: data}, Attachment{FilePath: "/tmp/logo.png", MimeType: "image/png", Content: []byte{1}}, Attachment{MimeType: "text/csv", Content: []byte("a,b")})
	require.Len(t, parts, 6)
	require.Equal(t, "Attached file: book.pdf (application/pdf, 3.0 B)", parts[0].(TextContent).Text)
	require.Equal(t, "book.pdf", parts[1].(BinaryContent).Name)
	require.Equal(t, data, parts[1].(BinaryContent).Data)
	require.Equal(t, "logo.png", parts[3].(BinaryContent).Name)
	require.Equal(t, "Attached file: attachment (text/csv, 3.0 B)", parts[4].(TextContent).Text)
	require.Equal(t, "attachment", parts[5].(BinaryContent).Name)
}
func TestAttachmentSize(t *testing.T) {
	for _, c := range []struct {
		n    int
		want string
	}{{0, "0.0 B"}, {999, "999.0 B"}, {1000, "1.0 KB"}, {18400000, "18.4 MB"}} {
		require.Equal(t, c.want, AttachmentSize(c.n))
	}
}
func TestOldBinaryContentHasNoName(t *testing.T) {
	var b BinaryContent
	require.NoError(t, json.Unmarshal([]byte(`{"Path":"","MIMEType":"application/pdf","Data":"cGRm"}`), &b))
	require.Empty(t, b.Name)
	require.Equal(t, []byte("pdf"), b.Data)
}
