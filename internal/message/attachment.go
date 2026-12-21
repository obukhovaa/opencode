package message

type Attachment struct {
	FilePath string `json:"-"`
	FileName string `json:"fileName"`
	MimeType string `json:"mimeType"`
	Content  []byte `json:"content"`
}
