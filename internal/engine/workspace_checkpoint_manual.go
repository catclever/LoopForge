package engine

import (
	"context"
	"time"
)

// SaveConversationWorkspaceNow captures one durable checkpoint under the
// normal workspace lease. Callers must perform run-state and authorization
// checks before invoking it; the lease still rejects concurrent use/saves.
func (e *Engine) SaveConversationWorkspaceNow(ctx context.Context, id string) error {
	token, err := e.BeginConversationWorkspaceUse(id)
	if err != nil {
		return err
	}
	defer func() { _ = e.repo.FinishWorkspaceUse(id, token, time.Now().UTC(), nil, "") }()
	run, ok := e.repo.RunState(id)
	if !ok {
		return context.Canceled
	}
	return e.saveConversationWorkspace(ctx, run, token, nil)
}
