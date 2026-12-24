package gitwork

import (
	"context"
	"errors"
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
