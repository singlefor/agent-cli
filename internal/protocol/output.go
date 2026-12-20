package protocol

type OutputRef struct {
	Inline           bool   `json:"inline"`
	Encoding         string `json:"encoding"`
	Data             string `json:"data,omitempty"`
	SHA256           string `json:"sha256"`
	Bytes            int    `json:"bytes"`
	MediaType        string `json:"media_type"`
	Truncated        bool   `json:"truncated"`
	TotalBytes       int64  `json:"total_bytes"`
	Redacted         bool   `json:"redacted,omitempty"`
	Preview          string `json:"preview,omitempty"`
	PreviewEncoding  string `json:"preview_encoding,omitempty"`
	PreviewBytes     int    `json:"preview_bytes,omitempty"`
	PreviewTruncated bool   `json:"preview_truncated,omitempty"`
}
