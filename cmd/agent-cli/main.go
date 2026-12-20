package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"

	"agent-cli/internal/app"
	"agent-cli/internal/runtime"
)

const usage = `Usage:
  agent-cli --version
  agent-cli run [--workspace DIR] [--mode plan|act] [--provider mock|openai-compatible] [--model NAME] [--non-interactive] TASK
  agent-cli resume SESSION_ID [--non-interactive]

Defaults:
  --workspace .    --mode plan    --provider mock
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(runCLI(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func runCLI(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "--version":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "error: --version does not accept arguments")
			return 2
		}
		fmt.Fprintf(stdout, "agent-cli v%s\n", app.Version)
		return 0
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	case "run":
		return runCommand(ctx, args[1:], stdin, stdout, stderr)
	case "resume":
		return resumeCommand(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "error: unknown command %q\n", args[0])
		fmt.Fprint(stderr, usage)
		return 2
	}
}

func runCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	options := app.RunOptions{
		Workspace: ".",
		Mode:      "plan",
		Provider:  "mock",
	}
	var task string
	taskSet := false
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			remaining := args[index+1:]
			if len(remaining) != 1 {
				return commandError(stderr, "run requires exactly one TASK after --")
			}
			task = remaining[0]
			taskSet = true
			break
		}
		if arg == "-h" || arg == "--help" {
			fmt.Fprint(stdout, usage)
			return 0
		}
		if strings.HasPrefix(arg, "--") {
			name, value, hasValue := splitFlag(arg)
			switch name {
			case "--workspace", "--mode", "--provider", "--model":
				if !hasValue {
					index++
					if index >= len(args) {
						return commandError(stderr, name+" requires a value")
					}
					value = args[index]
				}
				switch name {
				case "--workspace":
					options.Workspace = value
				case "--mode":
					options.Mode = value
				case "--provider":
					options.Provider = value
				case "--model":
					options.Model = value
				}
			case "--non-interactive":
				if hasValue {
					parsed, err := strconv.ParseBool(value)
					if err != nil {
						return commandError(stderr, "--non-interactive must be true or false")
					}
					options.NonInteractive = parsed
				} else {
					options.NonInteractive = true
				}
			default:
				return commandError(stderr, "unknown run flag "+name)
			}
			continue
		}
		if taskSet {
			return commandError(stderr, "run accepts exactly one TASK")
		}
		task = arg
		taskSet = true
		if index+1 < len(args) {
			return commandError(stderr, "flags must be placed before TASK")
		}
	}
	if !taskSet || strings.TrimSpace(task) == "" {
		return commandError(stderr, "run requires a non-empty TASK")
	}
	if options.Mode != "plan" && options.Mode != "act" {
		return commandError(stderr, "--mode must be plan or act")
	}
	if options.Provider != "mock" && options.Provider != "openai-compatible" {
		return commandError(stderr, "--provider must be mock or openai-compatible")
	}
	options.Task = task
	application := app.New(stdin, stderr)
	result, err := application.Run(ctx, options)
	return renderResult(result, err, stdout, stderr)
}

func resumeCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var (
		sessionID      string
		nonInteractive bool
		positionalSeen bool
	)
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "-h" || arg == "--help" {
			fmt.Fprint(stdout, usage)
			return 0
		}
		if arg == "--non-interactive" {
			nonInteractive = true
			continue
		}
		if strings.HasPrefix(arg, "--non-interactive=") {
			value := strings.TrimPrefix(arg, "--non-interactive=")
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				return commandError(stderr, "--non-interactive must be true or false")
			}
			nonInteractive = parsed
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return commandError(stderr, "unknown resume flag "+arg)
		}
		if positionalSeen {
			return commandError(stderr, "resume accepts exactly one SESSION_ID")
		}
		sessionID = arg
		positionalSeen = true
	}
	if !positionalSeen || sessionID == "" {
		return commandError(stderr, "resume requires SESSION_ID")
	}
	application := app.New(strings.NewReader(""), stderr)
	result, err := application.Resume(ctx, sessionID, nonInteractive)
	return renderResult(result, err, stdout, stderr)
}

func splitFlag(arg string) (string, string, bool) {
	if index := strings.IndexByte(arg, '='); index >= 0 {
		return arg[:index], arg[index+1:], true
	}
	return arg, "", false
}

func commandError(stderr io.Writer, message string) int {
	fmt.Fprintln(stderr, "error: "+message)
	fmt.Fprint(stderr, usage)
	return 2
}

func renderResult(result runtime.Result, err error, stdout, stderr io.Writer) int {
	if err != nil {
		fmt.Fprintf(stderr, "error: %s\n", err.Error())
		if result.SessionID != "" {
			fmt.Fprintf(stderr, "session: %s\n", result.SessionID)
		}
		return runtime.ExitCodeFailure
	}
	if result.ExitCode == runtime.ExitCodeSuccess {
		if result.FinalMessage != "" {
			fmt.Fprintln(stdout, result.FinalMessage)
		}
		if result.SessionID != "" {
			fmt.Fprintf(stderr, "session: %s\n", result.SessionID)
		}
		return runtime.ExitCodeSuccess
	}
	if result.ErrorCode != "" {
		fmt.Fprintf(stderr, "%s: %s\n", result.ErrorCode, result.FinalMessage)
	} else {
		fmt.Fprintln(stderr, result.FinalMessage)
	}
	if result.SessionID != "" {
		fmt.Fprintf(stderr, "session: %s\n", result.SessionID)
	}
	return result.ExitCode
}
