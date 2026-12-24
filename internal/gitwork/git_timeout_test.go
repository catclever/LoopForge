package gitwork

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGitNetworkErrorClassification(t *testing.T) {
	for _, err := range []error{
		context.DeadlineExceeded,
		errors.New("fatal: unable to access: Failed to connect to git.example.org port 443: Connection timed out"),
		errors.New("ssh_exchange_identification: read: Connection reset by peer"),
	} {
		if !isGitNetworkError(err) {
			t.Errorf("%q was not classified as network error", err)
		}
	}
	for _, err := range []error{errors.New("Authentication failed"), errors.New("non-fast-forward")} {
		if isGitNetworkError(err) {
			t.Errorf("%q was incorrectly classified as network error", err)
		}
	}
}

func TestWithGitNetworkTimeoutPreservesShorterDeadline(t *testing.T) {
	short, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	got, stop := withGitNetworkTimeout(short, []string{"push", "origin"})
	defer stop()
	deadline, ok := got.Deadline()
	if !ok || time.Until(deadline) > 100*time.Millisecond {
		t.Fatal("short caller deadline was not preserved")
	}
}

func TestGitDiagnosticIsBoundedAndRedacted(t *testing.T) {
	dir := t.TempDir()
	os.Setenv(GitNetworkTimeoutEnv, "1s")
	defer os.Unsetenv(GitNetworkTimeoutEnv)
	recordGitDiagnostic(dir, []string{"push", "https://user:secret@git.example.org/team/repo"}, context.Background(), time.Now().Add(-time.Second), "Authorization: Bearer secret\n"+strings.Repeat("x", 9000), errors.New("exit status 7"))
	b, err := os.ReadFile(filepath.Join(dir, gitDiagnosticFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > gitDiagnosticMax || !strings.Contains(string(b), "[truncated]") || strings.Contains(string(b), "secret") {
		t.Fatalf("unsafe diagnostic: %q", b)
	}
	if !strings.Contains(string(b), "git.example.org") {
		t.Fatalf("missing host: %s", b)
	}
}

func TestCanceledIsNotRetryable(t *testing.T) {
	if isGitNetworkError(context.Canceled) {
		t.Fatal("user cancellation must not be retried")
	}
}

func TestRunPushFakeGitTimesOut(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "git")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'connecting' >&2\nsleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath := os.Getenv("PATH")
	os.Setenv("PATH", dir+":"+oldPath)
	defer os.Setenv("PATH", oldPath)
	os.Setenv(GitNetworkTimeoutEnv, "100ms")
	defer os.Unsetenv(GitNetworkTimeoutEnv)
	start := time.Now()
	out, err := Run(context.Background(), dir, "push", "origin", "HEAD:refs/heads/test")
	if err == nil || time.Since(start) > 2*time.Second || !strings.Contains(out, "connecting") {
		t.Fatalf("push timeout output=%q err=%v", out, err)
	}
}
