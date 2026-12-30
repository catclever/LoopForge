package main

import (
	"bytes"
	"testing"
)

func TestStorageCommandRejectsUnsafeShapeBeforeConnecting(t *testing.T) {
	t.Setenv("AGENTFLOW_MYSQL_DSN", "")
	for _, args := range [][]string{nil, {"migrate", "--apply"}, {"legacy-purge", "--apply"}, {"inventory", "--apply"}, {"unknown"}} {
		if err := run(args, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestCompactCommandRejectsInvalidShapeBeforeConnecting(t *testing.T) {
	t.Setenv("AGENTFLOW_MYSQL_DSN", "")
	for _, args := range [][]string{{"compact"}, {"compact", "--timeout=0s"}, {"compact", "unexpected"}, {"compact", "--unknown"}} {
		if err := run(args, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
