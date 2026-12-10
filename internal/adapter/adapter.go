package adapter

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/tmpl"
)

// Request carries everything an Agent CLI adapter needs to execute a stage.
type Request struct {
	WorkDir     string
	RunID       string
	Stage       string
	Task        string
	Prompt      string
	PromptFile  string
	OutputFile  string
	ArtifactDir string
	Model       string    // Optional active model name (exposed as AILC_MODEL and {{.Model}}).
	StreamOut   io.Writer // Optional live tee for adapter stdout.
	StreamErr   io.Writer // Optional live tee for adapter stderr.
}

// Response captures the result of an adapter invocation.
type Response struct {
	Output   string
	Stderr   string
	ExitCode int
	Duration time.Duration
	DryRun   bool
}

// Adapter is the pluggable interface for running any Agent CLI on top of AILC.
type Adapter interface {
	Name() string
	Execute(ctx context.Context, req Request) (*Response, error)
}

// Resolve builds an Adapter from a named AdapterConfig.
func Resolve(name string, cfg config.AdapterConfig) (Adapter, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Type)) {
	case "noop", "dry-run":
		return &NoopAdapter{name: name}, nil
	case "", "exec":
		if strings.TrimSpace(cfg.Command) == "" {
			return nil, fmt.Errorf("adapter %q requires a command", name)
		}
		return &ExecAdapter{name: name, cfg: cfg}, nil
	default:
		return nil, fmt.Errorf("unsupported adapter type %q for adapter %q", cfg.Type, name)
	}
}

// NoopAdapter renders and records prompts without invoking an external CLI.
type NoopAdapter struct {
	name string
}

func (a *NoopAdapter) Name() string { return a.name }

func (a *NoopAdapter) Execute(_ context.Context, req Request) (*Response, error) {
	start := time.Now()
	summary := fmt.Sprintf(
		"# [dry-run] Stage `%s` Output Placeholder\n\n- **Run ID:** `%s`\n- **Task:** %s\n- **Prompt File:** `%s`\n\nRun with a real agent adapter (e.g. `--adapter copilot`, `--adapter claude`, `--adapter codex`) or feed the prompt file directly into your agent CLI.\n",
		req.Stage, req.RunID, req.Task, req.PromptFile,
	)
	return &Response{
		Output:   summary,
		ExitCode: 0,
		Duration: time.Since(start),
		DryRun:   true,
	}, nil
}

// ExecAdapter invokes an external agent CLI command.
type ExecAdapter struct {
	name string
	cfg  config.AdapterConfig
}

func (a *ExecAdapter) Name() string { return a.name }

func (a *ExecAdapter) Execute(ctx context.Context, req Request) (*Response, error) {
	start := time.Now()
	timeout := a.cfg.ParsedTimeout()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	renderedArgs := make([]string, 0, len(a.cfg.Args))
	for i, argTmpl := range a.cfg.Args {
		val, err := tmpl.RenderString(fmt.Sprintf("arg-%d", i), argTmpl, req)
		if err != nil {
			return nil, fmt.Errorf("render adapter arg %d: %w", i, err)
		}
		renderedArgs = append(renderedArgs, val)
	}

	cmd := exec.CommandContext(ctx, a.cfg.Command, renderedArgs...)
	cmd.Dir = req.WorkDir
	cmd.Env = append(os.Environ(),
		"AILC_RUN_ID="+req.RunID,
		"AILC_STAGE="+req.Stage,
		"AILC_PROMPT_FILE="+req.PromptFile,
		"AILC_OUTPUT_FILE="+req.OutputFile,
		"AILC_ARTIFACT_DIR="+req.ArtifactDir,
		"AILC_MODEL="+req.Model,
	)
	for k, v := range a.cfg.Env {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", k, v))
	}

	mode := strings.ToLower(strings.TrimSpace(a.cfg.PromptMode))
	if mode == "" {
		mode = "stdin"
	}
	if mode == "stdin" {
		cmd.Stdin = strings.NewReader(req.Prompt)
	}

	var stdout, stderr bytes.Buffer
	if req.StreamOut != nil {
		cmd.Stdout = io.MultiWriter(&stdout, req.StreamOut)
	} else {
		cmd.Stdout = &stdout
	}
	if req.StreamErr != nil {
		cmd.Stderr = io.MultiWriter(&stderr, req.StreamErr)
	} else {
		cmd.Stderr = &stderr
	}

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return &Response{
				Output:   stdout.String(),
				Stderr:   stderr.String(),
				ExitCode: -1,
				Duration: time.Since(start),
			}, fmt.Errorf("execute adapter %q (%s): %w", a.name, a.cfg.Command, err)
		}
	}

	resp := &Response{
		Output:   stdout.String(),
		Stderr:   stderr.String(),
		ExitCode: exitCode,
		Duration: time.Since(start),
	}
	if exitCode != 0 {
		return resp, fmt.Errorf("adapter %q exited with status %d: %s", a.name, exitCode, strings.TrimSpace(stderr.String()))
	}
	return resp, nil
}
