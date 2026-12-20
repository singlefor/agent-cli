package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"sort"
	"strings"
)

const markerLength = 10

type Redactor struct {
	secrets      []string
	patterns     [][]byte
	marker       string
	maskByte     byte
	preserveSafe bool
	replacer     *strings.Replacer
}

func NewRedactor(secrets []string) *Redactor {
	seen := make(map[string]struct{}, len(secrets))
	values := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if _, exists := seen[secret]; exists {
			continue
		}
		seen[secret] = struct{}{}
		values = append(values, secret)
	}
	sort.Slice(values, func(i, j int) bool {
		return len(values[i]) > len(values[j])
	})
	patterns := make([][]byte, len(values))
	for index, value := range values {
		patterns[index] = []byte(value)
	}
	maskByte, preserveSafe := chooseSafeMaskByte(values)
	marker := ""
	if preserveSafe {
		marker = strings.Repeat(string(maskByte), markerLength)
	}
	var replacer *strings.Replacer
	if len(values) > 0 {
		pairs := make([]string, 0, len(values)*2)
		for _, value := range values {
			replacement := marker
			if !preserveSafe {
				// 极端情况下所有字节都出现在已知密钥中；宁可全部删除，也不输出可能含密钥的标记。
				replacement = ""
			}
			pairs = append(pairs, value, replacement)
		}
		replacer = strings.NewReplacer(pairs...)
	}
	return &Redactor{
		secrets:      values,
		patterns:     patterns,
		marker:       marker,
		maskByte:     maskByte,
		preserveSafe: preserveSafe,
		replacer:     replacer,
	}
}

func chooseSafeMaskByte(secrets []string) (byte, bool) {
	var used [256]bool
	for _, secret := range secrets {
		for index := 0; index < len(secret); index++ {
			used[secret[index]] = true
		}
	}
	preferred := []byte{'*', '#', '?', '!', '%', '@', '+', '=', '.', '_', '-', '~', '^', '&', '|', ':', ';', ','}
	for _, candidate := range preferred {
		if !used[candidate] {
			return candidate, true
		}
	}
	for candidate := 0x21; candidate <= 0x7e; candidate++ {
		if !used[byte(candidate)] {
			return byte(candidate), true
		}
	}
	for candidate := 0x20; candidate <= 0x20; candidate++ {
		if !used[byte(candidate)] {
			return byte(candidate), true
		}
	}
	for candidate := 0x01; candidate <= 0x1f; candidate++ {
		if !used[byte(candidate)] {
			return byte(candidate), true
		}
	}
	for candidate := 0x7f; candidate <= 0xff; candidate++ {
		if !used[byte(candidate)] {
			return byte(candidate), true
		}
	}
	return 0, false
}

func SecretsFromEnv(lookup func(string) string) []string {
	keys := []string{"AGENT_CLI_OPENAI_API_KEY", "OPENAI_API_KEY", "AGENT_CLI_API_KEY"}
	values := make([]string, 0, len(keys))
	for _, key := range keys {
		if value := lookup(key); value != "" {
			values = append(values, value)
		}
	}
	return values
}

func (r *Redactor) String(value string) string {
	if r == nil || r.replacer == nil || value == "" {
		return value
	}
	return r.replacer.Replace(value)
}

func (r *Redactor) Marker() string {
	if r == nil {
		return ""
	}
	return r.marker
}

func (r *Redactor) Bytes(value []byte) ([]byte, bool) {
	if r == nil || r.replacer == nil || len(value) == 0 {
		return value, false
	}
	original := string(value)
	sanitized := r.String(original)
	if sanitized == original {
		return value, false
	}
	return []byte(sanitized), true
}

// PreserveLength 用与每个密钥等字节数的安全掩码替换，避免截断前内容缩短导致后续密钥前缀滑入输出。
func (r *Redactor) PreserveLength(value []byte) ([]byte, bool) {
	if r == nil || len(r.patterns) == 0 || len(value) == 0 {
		return value, false
	}
	if !r.preserveSafe {
		return []byte{}, true
	}
	result := make([]byte, len(value))
	resultPos := 0
	changed := false
	for index := 0; index < len(value); {
		matched := false
		for _, secret := range r.patterns {
			if len(secret) == 0 || len(value)-index < len(secret) ||
				!bytes.Equal(value[index:index+len(secret)], secret) {
				continue
			}
			for offset := 0; offset < len(secret); offset++ {
				result[resultPos+offset] = r.maskByte
			}
			resultPos += len(secret)
			index += len(secret)
			changed = true
			matched = true
			break
		}
		if matched {
			continue
		}
		result[resultPos] = value[index]
		resultPos++
		index++
	}
	if !changed {
		return value, false
	}
	return result[:resultPos], true
}

func (r *Redactor) MaxSecretBytes() int {
	if r == nil || len(r.secrets) == 0 {
		return 0
	}
	return len(r.secrets[0])
}

func (r *Redactor) Error(err error) error {
	if err == nil {
		return nil
	}
	if r == nil {
		return err
	}
	sanitized := r.String(err.Error())
	if sanitized == err.Error() {
		return err
	}
	return redactedError{message: sanitized, cause: err}
}

type redactedError struct {
	message string
	cause   error
}

func (e redactedError) Error() string { return e.message }

func (e redactedError) Unwrap() error { return e.cause }

func (r *Redactor) JSON(payload json.RawMessage) (json.RawMessage, error) {
	if len(payload) == 0 {
		return payload, nil
	}
	if r == nil || len(r.secrets) == 0 {
		return append(json.RawMessage(nil), payload...), nil
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	value = r.redactJSONValue(value)
	return json.Marshal(value)
}

func (r *Redactor) redactJSONValue(value any) any {
	switch typed := value.(type) {
	case string:
		return r.String(typed)
	case []any:
		for i := range typed {
			typed[i] = r.redactJSONValue(typed[i])
		}
		return typed
	case map[string]any:
		for key, item := range typed {
			typed[key] = r.redactJSONValue(item)
		}
		return typed
	default:
		return value
	}
}

func envLookup(key string) string {
	return os.Getenv(key)
}

func SecretsFromProcessEnv() []string {
	return SecretsFromEnv(envLookup)
}
