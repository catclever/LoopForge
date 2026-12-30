package engine

import (
	"context"
	"fmt"
	"time"
)

// SaveConversationWorkspaceNow captures an idle, independently owned workspace
// under the normal workspace lease. HTTP callers must authorize the user first.
func (e *Engine) SaveConversationWorkspaceNow(ctx context.Context, id string) (err error) {
	run, ok := e.repo.RunState(id)
	if !ok {
		return fmt.Errorf("run %q does not exist", id)
	}
	if !run.WorkspaceCleanedAt.IsZero() || sharesWorkspace(run) || !e.conversationWorkspaceIdle(run) || e.conversationGenerationRunning(run) {
		return fmt.Errorf("workspace is cleaned, shared, or still active")
	}
	token, err := e.BeginConversationWorkspaceUse(id)
	if err != nil {
		return err
	}
	defer func() {
		message := ""
		if err != nil {
			message = err.Error()
		}
		finishErr := e.repo.FinishWorkspaceUse(id, token, time.Now().UTC(), nil, message)
		if err == nil {
			err = finishErr
		}
	}()
	run, ok = e.repo.RunState(id)
	if !ok {
		return fmt.Errorf("run %q does not exist", id)
	}
	if !run.WorkspaceCleanedAt.IsZero() || sharesWorkspace(run) || !e.conversationWorkspaceIdle(run) || e.conversationGenerationRunning(run) {
		return fmt.Errorf("workspace became active or unavailable")
	}
	return e.saveConversationWorkspace(ctx, run, token, nil)
}
