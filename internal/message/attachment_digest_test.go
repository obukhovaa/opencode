package message

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAttachmentDigestAndPersistenceContract(t *testing.T) {
	a := []Attachment{{FilePath: "/private/path", FileName: "a.pdf", MimeType: "application/pdf", Content: []byte("one")}, {MimeType: "text/csv", Content: []byte("two")}}
	d := AttachmentDigest(a)
	require.NotEmpty(t, d)
	a[0].FileName = "renamed"
	a[0].FilePath = "/elsewhere"
	require.Equal(t, d, AttachmentDigest(a))
	a[0], a[1] = a[1], a[0]
	require.NotEqual(t, d, AttachmentDigest(a))
	a[0], a[1] = a[1], a[0]
	b, e := json.Marshal(a)
	require.NoError(t, e)
	require.NotContains(t, string(b), "elsewhere")
	require.Contains(t, string(b), `"mimeType"`)
	require.Contains(t, string(b), `"content"`)
	var reloaded []Attachment
	require.NoError(t, json.Unmarshal(b, &reloaded))
	require.Equal(t, d, AttachmentDigest(reloaded))
	require.Empty(t, AttachmentDigest(nil))
}
