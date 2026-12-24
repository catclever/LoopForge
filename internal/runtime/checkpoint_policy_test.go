package runtime

import (
	"agentflow/internal/checkpointpolicy"
	"agentflow/internal/domain"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckpointConfiguredStreamingBudgets(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "file"), bytes.Repeat([]byte("x"), 8192), 0600)
	l, _ := checkpointpolicy.Load()
	l.Expanded = 2048
	var b bytes.Buffer
	if e := createWorkspaceCheckpointWithLimits(t.Context(), root, &b, l); e == nil {
		t.Fatal("expanded budget ignored")
	}
	l.Expanded = 16384
	b.Reset()
	if e := createWorkspaceCheckpointWithLimits(t.Context(), root, &b, l); e != nil {
		t.Fatal(e)
	}
	t.Setenv("AGENTFLOW_CHECKPOINT_MAX_TAR_BYTES", "2048")
	if e := ValidateWorkspaceCheckpointFrom(bytes.NewReader(b.Bytes())); e == nil {
		t.Fatal("validator budget ignored")
	}
	if e := RestoreWorkspaceCheckpointFrom(filepath.Join(t.TempDir(), "out"), bytes.NewReader(b.Bytes())); e == nil {
		t.Fatal("restore budget ignored")
	}
}
func TestCheckpointRunnerCapabilityAndNegotiation(t *testing.T) {
	t.Setenv("AGENTFLOW_CHECKPOINT_SCRATCH_DIR", filepath.Join(t.TempDir(), "scratch"))
	t.Setenv("AGENTFLOW_CHECKPOINT_MAX_COMPRESSED_BYTES", "1073741824")
	t.Setenv("AGENTFLOW_CHECKPOINT_MAX_TAR_BYTES", "4294967296")
	var transfers CheckpointTransfers
	defer transfers.Close()
	root := t.TempDir()
	response := transfers.Handle(t.Context(), root, domain.RunnerWorkspaceRequest{Operation: domain.RunnerWorkspaceOperationCheckpointCapabilities})
	var cap domain.WorkspaceCheckpointTransfer
	if e := json.Unmarshal(response.Payload, &cap); e != nil || cap.Protocol != 2 || cap.MaxExpanded != 4<<30 {
		t.Fatal(response, e)
	}
	cap.MaxArchive++
	response = transfers.Handle(t.Context(), root, domain.RunnerWorkspaceRequest{RunID: "test", Operation: domain.RunnerWorkspaceOperationCheckpointExport, CheckpointTransfer: &cap})
	if response.Error == "" {
		t.Fatal("unsupported policy accepted")
	}
	response = transfers.Handle(t.Context(), root, domain.RunnerWorkspaceRequest{RunID: "test", Operation: domain.RunnerWorkspaceOperationCheckpointExport})
	if response.Error != "" {
		t.Fatal(response.Error)
	}
	if e := json.Unmarshal(response.Payload, &cap); e != nil || cap.MaxArchive != checkpointpolicy.LegacyArchive || cap.MaxExpanded != checkpointpolicy.LegacyExpanded {
		t.Fatal(cap, e)
	}
	response = transfers.Handle(t.Context(), root, domain.RunnerWorkspaceRequest{RunID: "test", Operation: domain.RunnerWorkspaceOperationCheckpointUpload, CheckpointTransfer: &domain.WorkspaceCheckpointTransfer{Size: checkpointpolicy.LegacyArchive + 1, SHA256: strings.Repeat("0", 64)}})
	if response.Error == "" {
		t.Fatal("legacy upload accepted oversized object")
	}
	if WorkspaceCheckpointChunkBytes != 4<<20 || WorkspaceCheckpointMaxBytes != 12<<20 {
		t.Fatal("RPC limits changed")
	}
}
