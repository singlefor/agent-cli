package app

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"agent-cli/internal/runtime"
)

type TerminalApprover struct {
	reader *bufio.Reader
	out    io.Writer
	closer io.Closer
}

func NewTerminalApprover(in io.Reader, out io.Writer) *TerminalApprover {
	closer, _ := in.(io.Closer)
	return &TerminalApprover{
		reader: bufio.NewReader(in),
		out:    out,
		closer: closer,
	}
}

func (a *TerminalApprover) Approve(ctx context.Context, request runtime.ApprovalRequest) (runtime.ApprovalDecision, error) {
	if err := ctx.Err(); err != nil {
		return runtime.ApprovalDecision{}, err
	}
	if _, err := fmt.Fprint(a.out, FormatApprovalPrompt(request)); err != nil {
		return runtime.ApprovalDecision{}, err
	}

	type readResult struct {
		line string
		err  error
	}
	resultCh := make(chan readResult, 1)
	go func() {
		line, err := a.reader.ReadString('\n')
		resultCh <- readResult{line: line, err: err}
	}()

	var result readResult
	select {
	case result = <-resultCh:
	case <-ctx.Done():
		if a.closer != nil {
			_ = a.closer.Close()
		}
		return runtime.ApprovalDecision{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return runtime.ApprovalDecision{}, err
	}
	if result.err != nil && !errors.Is(result.err, io.EOF) {
		return runtime.ApprovalDecision{}, result.err
	}
	answer := strings.ToLower(strings.TrimSpace(result.line))
	approved := answer == "y" || answer == "yes"
	_, _ = fmt.Fprintln(a.out)
	return runtime.ApprovalDecision{
		Approved:  approved,
		ExpiresAt: time.Now().Add(runtime.DefaultApprovalTTL),
	}, nil
}

func FormatApprovalPrompt(request runtime.ApprovalRequest) string {
	var builder strings.Builder
	path := sanitizeTerminalPath(request.RelativePath)
	fmt.Fprintln(&builder, "One-time write approval required")
	fmt.Fprintf(&builder, "Path: %s\n", path)
	fmt.Fprintf(&builder, "Workspace root: %s\n", sanitizeTerminalPath(request.WorkspaceRoot))
	if request.OriginalExists {
		fmt.Fprintf(&builder, "Original: %d bytes, %s\n", request.OriginalBytes, digestOrUnknown(request.OriginalSHA256))
	} else {
		fmt.Fprintln(&builder, "Original: (new file)")
	}
	fmt.Fprintf(&builder, "Target: %d bytes, %s\n", request.TargetBytes, request.TargetSHA256)
	if request.OriginalSampleTruncated || request.TargetSampleTruncated {
		fmt.Fprintln(&builder, "Diff preview: limited to the first 32 KiB; verify the full digests above.")
	}
	builder.WriteString(BuildDiff(
		request.OriginalSample,
		request.TargetSample,
		path,
		request.OriginalExists,
		request.OriginalSampleTruncated,
		request.TargetSampleTruncated,
	))
	fmt.Fprint(&builder, "\nApprove this single write? [y/N] ")
	return builder.String()
}

func digestOrUnknown(digest *string) string {
	if digest == nil || *digest == "" {
		return "unknown"
	}
	return *digest
}
