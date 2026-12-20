package protocol

import "encoding/json"

const (
	ToolListFiles = "list_files"
	ToolReadFile  = "read_file"
	ToolWriteFile = "write_file"
)

type ListFilesArgs struct {
	Path       string `json:"path,omitempty"`
	MaxEntries int    `json:"max_entries,omitempty"`
}

type ReadFileArgs struct {
	Path string `json:"path"`
}

type WriteFileArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

var (
	ListFilesSchema = json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "path": {"type": "string", "description": "Workspace-relative directory; defaults to ."},
    "max_entries": {"type": "integer", "minimum": 1, "maximum": 1000}
  }
}`)
	ReadFileSchema = json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["path"],
  "properties": {
    "path": {"type": "string", "description": "Workspace-relative or in-workspace absolute file path"}
  }
}`)
	WriteFileSchema = json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["path", "content"],
  "properties": {
    "path": {"type": "string", "description": "Workspace-relative or in-workspace absolute target path"},
    "content": {"type": "string", "description": "Complete replacement content"}
  }
}`)
)
