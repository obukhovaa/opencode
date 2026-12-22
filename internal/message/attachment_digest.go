package message

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// AttachmentDigest identifies the ordered media types and decoded contents.
// Names and paths are display metadata, not retry identity.
func AttachmentDigest(attachments []Attachment) string {
	if len(attachments) == 0 {
		return ""
	}
	pairs := make([][2]string, len(attachments))
	for i, a := range attachments {
		h := sha256.Sum256(a.Content)
		pairs[i] = [2]string{a.MimeType, hex.EncodeToString(h[:])}
	}
	raw, _ := json.Marshal(pairs)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}
