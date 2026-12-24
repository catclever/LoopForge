package engine

import (
	"agentflow/internal/domain"
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestLargeCheckpointRejectsOldRunnerWithoutFallback(t *testing.T) {
	t.Setenv("AGENTFLOW_CHECKPOINT_MAX_TAR_BYTES", "4294967296")
	e, id := checkpointFixture(t)
	run, _ := e.repo.RunState(id)
	run.ExecutionContext.ExecutionMode = domain.ExecutionModeRunner
	run.ExecutionContext.ExecutionRunnerID = "runner"
	calls := 0
	e.WorkspaceCheckpointTransport = func(_ context.Context, _ domain.Run, req domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		calls++
		if req.Operation != domain.RunnerWorkspaceOperationCheckpointCapabilities {
			t.Fatal("silent fallback", req.Operation)
		}
		return domain.RunnerWorkspaceResponse{Status: 400, Error: "unsupported"}, nil
	}
	if err := e.downloadConversationCheckpoint(t.Context(), run, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "upgraded Runner") {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal(calls)
	}
	e.WorkspaceCheckpointTransport = func(_ context.Context, _ domain.Run, req domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		payload, _ := json.Marshal(domain.WorkspaceCheckpointTransfer{Protocol: 2, MaxArchive: 512 << 20, MaxExpanded: 4 << 30, MaxEntries: 100000})
		return domain.RunnerWorkspaceResponse{Payload: payload}, nil
	}
	if p, err := e.checkpointRunnerPolicy(t.Context(), run); err != nil || p.Protocol != 2 || p.MaxExpanded != 4<<30 {
		t.Fatal(p, err)
	}
}
