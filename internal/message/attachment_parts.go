package message

import (
	"fmt"
	"path/filepath"
)

// AttachmentParts preserves file order and gives each binary its own name
// line. Providers consume these parts in order; the name is data, never an
// instruction. Existing stored binaries without Name retain their encoding.
func AttachmentParts(attachments ...Attachment) []ContentPart {
	parts := make([]ContentPart, 0, 2*len(attachments))
	for _, a := range attachments {
		name := a.FileName
		if name == "" && a.FilePath != "" {
			name = filepath.Base(a.FilePath)
		}
		if name == "" {
			name = "attachment"
		}
		parts = append(parts, TextContent{Text: fmt.Sprintf("Attached file: %s (%s, %s)", name, a.MimeType, AttachmentSize(len(a.Content)))}, BinaryContent{Name: name, Path: a.FilePath, MIMEType: a.MimeType, Data: a.Content})
	}
	return parts
}

// AttachmentSize uses decimal units, matching the file line's public format.
func AttachmentSize(n int) string {
	switch {
	case n >= 1000000:
		return fmt.Sprintf("%.1f MB", float64(n)/1000000)
	case n >= 1000:
		return fmt.Sprintf("%.1f KB", float64(n)/1000)
	default:
		return fmt.Sprintf("%.1f B", float64(n))
	}
}
