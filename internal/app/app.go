package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"agent-cli/internal/policy"
	"agent-cli/internal/protocol"
	"agent-cli/internal/providers"
	"agent-cli/internal/runtime"
	"agent-cli/internal/store"
)

const Version = "0.1.0"

type App struct {
	in  io.Reader
	err io.Writer
}

type RunOptions struct {
	Workspace      string
	Mode           string
	Provider       string
	Model          string
	Task           string
	NonInteractive bool
}

func New(in io.Reader, err io.Writer) *App {
	return &App{in: in, err: err}
}

func (a *App) Run(ctx context.Context, options RunOptions) (runtime.Result, error) {
	if options.Workspace == "" {
		options.Workspace = "."
	}
	mode, err := policy.ParseMode(options.Mode)
	if err != nil {
		return runtime.Result{Status: runtime.StatusFailed, ExitCode: runtime.ExitCodeFailure}, err
	}
	if options.Provider == "" {
		options.Provider = "mock"
	}
	home, err := agentHome()
	if err != nil {
		return runtime.Result{Status: runtime.StatusFailed, ExitCode: runtime.ExitCodeFailure}, err
	}
	secrets := protocol.SecretsFromProcessEnv()
	redactor := protocol.NewRedactor(secrets)
	provider, model, err := a.buildProvider(options.Provider, options.Model, redactor)
	if err != nil {
		return runtime.Result{Status: runtime.StatusFailed, ExitCode: runtime.ExitCodeFailure}, err
	}
	var approver runtime.Approver
	if !options.NonInteractive {
		approver = NewTerminalApprover(a.in, a.err)
	}
	rt, err := runtime.New(runtime.Options{
		Home:           home,
		NonInteractive: options.NonInteractive,
		Approver:       approver,
		Redactor:       redactor,
		Observer:       newObserver(a.err),
	})
	if err != nil {
		return runtime.Result{Status: runtime.StatusFailed, ExitCode: runtime.ExitCodeFailure}, redactor.Error(err)
	}
	result, runErr := rt.Run(ctx, runtime.RunSpec{
		WorkspaceDir: options.Workspace,
		Mode:         mode,
		Task:         options.Task,
		Provider:     provider,
		ProviderName: options.Provider,
		Model:        model,
	})
	result.FinalMessage = redactor.String(result.FinalMessage)
	if runErr != nil {
		runErr = redactor.Error(runErr)
	}
	return result, runErr
}

func (a *App) Resume(ctx context.Context, sessionID string, nonInteractive bool) (runtime.Result, error) {
	home, err := agentHome()
	if err != nil {
		return runtime.Result{SessionID: sessionID, Status: runtime.StatusFailed, ExitCode: runtime.ExitCodeFailure}, err
	}
	secrets := protocol.SecretsFromProcessEnv()
	redactor := protocol.NewRedactor(secrets)
	rt, err := runtime.New(runtime.Options{
		Home:           home,
		NonInteractive: nonInteractive,
		Redactor:       redactor,
		Observer:       newObserver(a.err),
	})
	if err != nil {
		return runtime.Result{SessionID: sessionID, Status: runtime.StatusFailed, ExitCode: runtime.ExitCodeFailure}, redactor.Error(err)
	}
	result, resumeErr := rt.Resume(ctx, sessionID)
	result.FinalMessage = redactor.String(result.FinalMessage)
	if resumeErr != nil {
		resumeErr = redactor.Error(resumeErr)
	}
	return result, resumeErr
}

func (a *App) buildProvider(name, model string, redactor *protocol.Redactor) (protocol.ModelProvider, string, error) {
	switch name {
	case "mock":
		if model == "" {
			model = "mock-v1"
		}
		scriptPath := os.Getenv("AGENT_CLI_MOCK_SCRIPT")
		if scriptPath == "" {
			provider, err := providers.NewScript([]protocol.CompletionResponse{{
				Content: "Mock provider is offline. Set AGENT_CLI_MOCK_SCRIPT to a deterministic script file.",
			}})
			return provider, model, err
		}
		provider, err := providers.NewScriptFile(scriptPath)
		if err != nil {
			return nil, model, redactor.Error(err)
		}
		return provider, model, nil
	case "openai-compatible":
		apiKey := os.Getenv("AGENT_CLI_OPENAI_API_KEY")
		if apiKey == "" {
			apiKey = os.Getenv("OPENAI_API_KEY")
		}
		provider, err := providers.NewOpenAICompatible(providers.OpenAIConfig{
			BaseURL: os.Getenv("AGENT_CLI_OPENAI_BASE_URL"),
			APIKey:  apiKey,
			Model:   model,
		})
		if err != nil {
			return nil, model, redactor.Error(err)
		}
		return provider, model, nil
	default:
		return nil, model, fmt.Errorf("unsupported provider %q: expected mock or openai-compatible", name)
	}
}

func agentHome() (string, error) {
	home := os.Getenv("AGENT_CLI_HOME")
	if home == "" {
		var err error
		home, err = store.DefaultHome()
		if err != nil {
			return "", err
		}
	}
	absolute, err := filepath.Abs(home)
	if err != nil {
		return "", fmt.Errorf("resolve agent home: %w", err)
	}
	return absolute, nil
}

func newObserver(writer io.Writer) func(protocol.Event) {
	if writer == nil {
		return nil
	}
	return func(event protocol.Event) {
		encoded, err := json.Marshal(event)
		if err != nil {
			return
		}
		_, _ = writer.Write(append(encoded, '\n'))
	}
}
