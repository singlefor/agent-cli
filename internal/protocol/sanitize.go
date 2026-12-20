package protocol

import (
	"encoding/json"
	"sort"
	"strings"
)

const maxLoggedPathBytes = 4096

func BoundedText(value string, limit int) (string, bool) {
	if limit <= 0 || len(value) <= limit {
		return value, false
	}
	for limit > 0 && limit < len(value) && value[limit]&0xC0 == 0x80 {
		limit--
	}
	return value[:limit], true
}

func SanitizeToolArguments(tool string, raw json.RawMessage) json.RawMessage {
	return SanitizeToolArgumentsWithRedactor(tool, raw, nil)
}

func SanitizeToolArgumentsWithRedactor(tool string, raw json.RawMessage, redactor *Redactor) json.RawMessage {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		fallback, _ := json.Marshal(map[string]any{
			"_redacted":      true,
			"argument_bytes": len(raw),
		})
		return fallback
	}

	switch tool {
	case ToolWriteFile:
		result := map[string]any{
			"content_omitted": true,
		}
		if pathRaw, ok := object["path"]; ok {
			var path string
			if json.Unmarshal(pathRaw, &path) == nil {
				path = redactText(redactor, path)
				path, _ = BoundedText(path, maxLoggedPathBytes)
				result["path"] = path
			}
		}
		if contentRaw, ok := object["content"]; ok {
			var content string
			if json.Unmarshal(contentRaw, &content) == nil {
				result["content_sha256"] = DigestString(content)
				result["content_bytes"] = len(content)
			}
		}
		if extra := unknownKeys(object, redactor, "path", "content"); len(extra) > 0 {
			result["unknown_keys"] = extra
		}
		encoded, _ := json.Marshal(result)
		return encoded
	case ToolReadFile:
		return sanitizePathOnly(object, redactor, "path", "max_entries")
	case ToolListFiles:
		return sanitizePathOnly(object, redactor, "path", "max_entries")
	default:
		fallback, _ := json.Marshal(map[string]any{
			"_redacted":      true,
			"argument_bytes": len(raw),
		})
		return fallback
	}
}

func sanitizePathOnly(object map[string]json.RawMessage, redactor *Redactor, allowed ...string) json.RawMessage {
	result := make(map[string]any)
	if pathRaw, ok := object["path"]; ok {
		var path string
		if json.Unmarshal(pathRaw, &path) == nil {
			path = redactText(redactor, path)
			path, _ = BoundedText(path, maxLoggedPathBytes)
			result["path"] = path
		}
	}
	if maxRaw, ok := object["max_entries"]; ok {
		var maxEntries int
		if json.Unmarshal(maxRaw, &maxEntries) == nil {
			result["max_entries"] = maxEntries
		}
	}
	if extra := unknownKeys(object, redactor, allowed...); len(extra) > 0 {
		result["unknown_keys"] = extra
	}
	encoded, _ := json.Marshal(result)
	return encoded
}

func redactText(redactor *Redactor, value string) string {
	if redactor == nil {
		return value
	}
	return redactor.String(value)
}

func unknownKeys(object map[string]json.RawMessage, redactor *Redactor, allowed ...string) []string {
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		allowedSet[key] = struct{}{}
	}
	var extra []string
	for key := range object {
		if _, ok := allowedSet[key]; !ok {
			key = redactText(redactor, key)
			key, _ = BoundedText(key, 128)
			extra = append(extra, strings.TrimSpace(key))
		}
	}
	sort.Strings(extra)
	return extra
}
