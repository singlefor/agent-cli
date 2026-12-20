package app

import (
	"bytes"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxDiffInputLines  = 600
	maxDiffOutputBytes = 16 * 1024
	diffContextLines   = 3
)

type diffLine struct {
	kind byte
	text string
}

func BuildDiff(
	original []byte,
	target []byte,
	path string,
	originalExists bool,
	originalTruncated bool,
	targetTruncated bool,
) string {
	if !isDisplayText(original) || !isDisplayText(target) {
		return "Diff omitted: binary or control-heavy content. Review sizes and digests before approving.\n"
	}
	originalLines := splitLines(string(original))
	targetLines := splitLines(string(target))
	if len(originalLines) > maxDiffInputLines || len(targetLines) > maxDiffInputLines {
		return fmt.Sprintf(
			"Diff omitted: content exceeds %d lines. Review sizes and digests before approving.\n",
			maxDiffInputLines,
		)
	}
	operations := computeDiff(originalLines, targetLines)
	var builder strings.Builder
	if originalExists {
		fmt.Fprintf(&builder, "--- a/%s\n", path)
	} else {
		fmt.Fprintln(&builder, "--- /dev/null")
	}
	fmt.Fprintf(&builder, "+++ b/%s\n", path)
	if originalTruncated || targetTruncated {
		builder.WriteString("(preview-only diff)\n")
	}
	if len(operations) == 0 {
		builder.WriteString("(no textual changes in preview)\n")
		return builder.String()
	}

	changed := make([]bool, len(operations))
	hasChange := false
	for index, operation := range operations {
		if operation.kind != ' ' {
			changed[index] = true
			hasChange = true
		}
	}
	if !hasChange {
		builder.WriteString("(no textual changes in preview)\n")
		return builder.String()
	}
	for index := range operations {
		if !changed[index] {
			continue
		}
		start := index - diffContextLines
		if start < 0 {
			start = 0
		}
		end := index + diffContextLines
		if end >= len(operations) {
			end = len(operations) - 1
		}
		for cursor := start; cursor <= end; cursor++ {
			changed[cursor] = true
		}
	}

	truncated := false
	inHunk := false
	skipped := false
	for index, operation := range operations {
		if !changed[index] {
			if inHunk {
				inHunk = false
			}
			skipped = true
			continue
		}
		if skipped && inHunk {
			builder.WriteString("...\n")
		}
		if !inHunk && skipped {
			builder.WriteString("...\n")
		}
		inHunk = true
		skipped = false
		line := fmt.Sprintf("%c%s\n", operation.kind, sanitizeTerminalText(operation.text))
		if builder.Len()+len(line) > maxDiffOutputBytes {
			truncated = true
			break
		}
		builder.WriteString(line)
	}
	if truncated {
		builder.WriteString("[diff truncated]\n")
	}
	return builder.String()
}

func computeDiff(left, right []string) []diffLine {
	rows := len(left) + 1
	columns := len(right) + 1
	table := make([][]int, rows)
	for index := range table {
		table[index] = make([]int, columns)
	}
	for i := len(left) - 1; i >= 0; i-- {
		for j := len(right) - 1; j >= 0; j-- {
			if left[i] == right[j] {
				table[i][j] = table[i+1][j+1] + 1
			} else if table[i+1][j] >= table[i][j+1] {
				table[i][j] = table[i+1][j]
			} else {
				table[i][j] = table[i][j+1]
			}
		}
	}
	operations := make([]diffLine, 0, len(left)+len(right))
	for i, j := 0, 0; i < len(left) || j < len(right); {
		switch {
		case i < len(left) && j < len(right) && left[i] == right[j]:
			operations = append(operations, diffLine{kind: ' ', text: left[i]})
			i++
			j++
		case j >= len(right) || (i < len(left) && table[i+1][j] >= table[i][j+1]):
			operations = append(operations, diffLine{kind: '-', text: left[i]})
			i++
		default:
			operations = append(operations, diffLine{kind: '+', text: right[j]})
			j++
		}
	}
	return operations
}

func splitLines(value string) []string {
	if value == "" {
		return nil
	}
	lines := strings.SplitAfter(value, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for index := range lines {
		lines[index] = strings.TrimSuffix(lines[index], "\n")
		lines[index] = strings.TrimSuffix(lines[index], "\r")
	}
	return lines
}

func isDisplayText(value []byte) bool {
	if !utf8.Valid(value) || bytes.IndexByte(value, 0) >= 0 {
		return false
	}
	for _, char := range string(value) {
		if char == '\n' || char == '\r' || char == '\t' {
			continue
		}
		if char == 0x1b || unicode.IsControl(char) || isBidiControl(char) {
			return false
		}
	}
	return true
}

func sanitizeTerminalPath(value string) string {
	return sanitizeTerminalText(value)
}

func sanitizeTerminalText(value string) string {
	var builder strings.Builder
	for _, char := range value {
		switch {
		case char == '\t':
			builder.WriteByte('\t')
		case char == '\n' || char == '\r':
			builder.WriteString(fmt.Sprintf("\\x%02x", char))
		case char == 0x1b || unicode.IsControl(char) || isBidiControl(char):
			builder.WriteByte('?')
		default:
			builder.WriteRune(char)
		}
	}
	return builder.String()
}

func isBidiControl(char rune) bool {
	return (char >= 0x202A && char <= 0x202E) || (char >= 0x2066 && char <= 0x2069)
}
