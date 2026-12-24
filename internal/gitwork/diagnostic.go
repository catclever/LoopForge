package gitwork

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	gitDiagnosticFile = ".agentflow/git-network-diagnostics.jsonl"
	gitDiagnosticMax  = 64 << 10
	gitDiagnosticTail = 4096
)

type GitNetworkDiagnostic struct {
	RemoteHost      string    `json:"remoteHost,omitempty"`
	Command         string    `json:"command"`
	StartedAt       time.Time `json:"startedAt"`
	FinishedAt      time.Time `json:"finishedAt"`
	TimeoutSeconds  int       `json:"timeoutSeconds"`
	OuterDeadline   bool      `json:"outerDeadline"`
	ExitCode        *int      `json:"exitCode,omitempty"`
	Signal          string    `json:"signal,omitempty"`
	OutputTail      string    `json:"outputTail,omitempty"`
	OutputTruncated bool      `json:"outputTruncated,omitempty"`
	Attempt         int       `json:"attempt,omitempty"`
	Classification  string    `json:"classification,omitempty"`
}

func diagnosticTail(s string) (string, bool) {
	s = strings.TrimSpace(s)
	for i, line := range strings.Split(s, "\n") {
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "authorization:") || strings.Contains(lower, "password=") || strings.Contains(lower, "token=") {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) == 2 {
				lines := strings.Split(s, "\n")
				lines[i] = parts[0] + ": ***"
				s = strings.Join(lines, "\n")
			}
		}
	}
	if len(s) <= gitDiagnosticTail {
		return s, false
	}
	return "[truncated]\n" + s[len(s)-gitDiagnosticTail:], true
}

func diagnosticHost(ctx context.Context, args []string) string {
	_, endpoint, remote := httpCredentialForCommand(ctx, args)
	if remote != nil && remote.Host != "" {
		return strings.ToLower(remote.Host)
	}
	if endpoint.Authority != "" {
		return strings.ToLower(strings.Split(endpoint.Authority, ":")[0])
	}
	for _, arg := range args {
		if u, err := url.Parse(arg); err == nil && u.Hostname() != "" {
			return strings.ToLower(u.Hostname())
		}
	}
	return "unknown"
}

func recordGitDiagnostic(workspace string, args []string, ctx context.Context, started time.Time, output string, runErr error) {
	if len(args) == 0 || args[0] != "push" {
		return
	}
	tail, truncated := diagnosticTail(Redact(output, TokenFrom(ctx)))
	d := GitNetworkDiagnostic{RemoteHost: diagnosticHost(ctx, args), Command: args[0], StartedAt: started, FinishedAt: time.Now().UTC(), TimeoutSeconds: int(gitNetworkTimeout() / time.Second), OutputTail: tail, OutputTruncated: truncated, Attempt: gitAttempt(ctx), Classification: gitErrorClassification(ctx, runErr)}
	if deadline, ok := ctx.Deadline(); ok {
		d.OuterDeadline = time.Until(deadline) <= 0
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		code := exitErr.ExitCode()
		d.ExitCode = &code
		if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			d.Signal = status.Signal().String()
		}
	}
	b, _ := json.Marshal(d)
	path := filepath.Join(workspace, gitDiagnosticFile)
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	old, _ := os.ReadFile(path)
	data := append(append([]byte{}, old...), append(b, '\n')...)
	if len(data) > gitDiagnosticMax {
		data = data[len(data)-gitDiagnosticMax:]
	}
	_ = os.WriteFile(path, data, 0o600)
}

func gitErrorClassification(ctx context.Context, err error) string {
	if err == nil {
		return "success"
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if isGitNetworkError(err) {
		return "network"
	}
	return "other"
}
