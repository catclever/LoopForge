package repo

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"agentflow/internal/domain"
)

// SidebarRunMeta is the cheap run header the conversation history needs to
// name and label a shared LOOP run session. Decorating the whole list from
// batched reads keeps the history endpoint's query count flat: per-session
// RunState lookups once made long histories slow and transferred node graphs
// the sidebar never shows.
type SidebarRunMeta struct {
	Status            string
	WorkflowID        string
	Kind              string
	WorkflowName      string
	IssueID           string
	IssueNumber       int
	ResponsibleUserID int64
	// Input is the head of the task text the run was started with; it names a
	// run that serves no requirement.
	Input            string
	CreatedAt        time.Time
	RunTaskID        string
	ProjectID        string
	PendingApprovers []*domain.NodeApprovers
	Operated         bool
}

// sidebarRunInputChars bounds how much task text the list reads per run.
const sidebarRunInputChars = 300

// SidebarRunMetas loads those headers for the listed runs.
func (r *RunsRepo) SidebarRunMetas(ids []string) map[string]SidebarRunMeta {
	out := make(map[string]SidebarRunMeta, len(ids))
	if len(ids) == 0 {
		return out
	}
	snapshotApprovers := map[string]map[string]*domain.NodeApprovers{}
	nameExpr := "json_extract(snapshot, '$.name')"
	if r.isMySQL() {
		nameExpr = "JSON_UNQUOTE(JSON_EXTRACT(snapshot, '$.name'))"
	}
	for start := 0; start < len(ids); start += 500 {
		var rows []struct {
			ID         string
			Status     string
			WorkflowID *string
			Kind       *string
			Workflow   *string
			Context    []byte
			Input      *string
			Created    *time.Time
			Nodes      []byte
		}
		err := r.DB.Table("runs").
			Select(fmt.Sprintf("id, status, workflow_id, kind, %s AS workflow, execution_context AS context, SUBSTR(input, 1, %d) AS input, created_at AS created, %s AS nodes", nameExpr, sidebarRunInputChars, sidebarNodesExpr(r.isMySQL()))).
			Where("id IN ?", ids[start:min(start+500, len(ids))]).
			Scan(&rows).Error
		if err != nil {
			log.Printf("sidebar run meta read failed: %v", err)
			return out
		}
		for _, row := range rows {
			meta := SidebarRunMeta{Status: row.Status}
			if row.Workflow != nil {
				meta.WorkflowName = *row.Workflow
			}
			var ctx domain.TelemetryContext
			if len(row.Context) > 0 {
				_ = json.Unmarshal(row.Context, &ctx)
			}
			meta.RunTaskID = ctx.TaskID
			meta.ProjectID = ctx.ProjectID
			var nodes []struct {
				ID        string                `json:"id"`
				Type      string                `json:"type"`
				Approvers *domain.NodeApprovers `json:"approvers"`
			}
			_ = json.Unmarshal(row.Nodes, &nodes)
			for _, n := range nodes {
				if n.Type == "approval" {
					if snapshotApprovers[row.ID] == nil {
						snapshotApprovers[row.ID] = map[string]*domain.NodeApprovers{}
					}
					snapshotApprovers[row.ID][n.ID] = n.Approvers
				}
			}
			meta.IssueID = ctx.IssueID
			meta.IssueNumber = ctx.IssueNumber
			meta.ResponsibleUserID = ctx.ResponsibleUserID
			if row.WorkflowID != nil {
				meta.WorkflowID = *row.WorkflowID
			}
			if row.Kind != nil {
				meta.Kind = *row.Kind
			}
			if row.Input != nil {
				meta.Input = *row.Input
			}
			if row.Created != nil {
				meta.CreatedAt = *row.Created
			}
			out[row.ID] = meta
		}
	}
	// Only status and gate decision leave the node table, never outputs/reasons.
	for start := 0; start < len(ids); start += 500 {
		var rows []struct{ RunID, NodeID, Status, Decision string }
		expr := "COALESCE(json_extract(payload, '$.gateResult.decision'), '')"
		if r.isMySQL() {
			expr = "COALESCE(JSON_UNQUOTE(JSON_EXTRACT(payload, '$.gateResult.decision')), '')"
		}
		err := r.DB.Table("run_nodes").Select("run_id, node_id, status, "+expr+" AS decision").Where("run_id IN ?", ids[start:min(start+500, len(ids))]).Scan(&rows).Error
		if err != nil {
			log.Printf("sidebar gate meta read failed: %v", err)
			continue
		}
		for _, n := range rows {
			m, ok := out[n.RunID]
			if !ok || sidebarTerminalRun(m.Status) {
				continue
			}
			if strings.TrimSpace(n.Decision) != "" {
				m.Operated = true
			}
			if n.Status == "waiting_approval" || n.Status == "pending_input" || n.Status == "waiting" {
				m.PendingApprovers = append(m.PendingApprovers, snapshotApprovers[n.RunID][n.NodeID])
			}
			out[n.RunID] = m
		}
	}
	return out
}

func sidebarNodesExpr(mysql bool) string {
	if mysql {
		return "JSON_EXTRACT(snapshot, '$.nodes')"
	}
	return "json_extract(snapshot, '$.nodes')"
}
func sidebarTerminalRun(status string) bool {
	switch status {
	case "succeeded", "failed", "cancelled", "canceled", "done", "skipped":
		return true
	}
	return false
}

// SidebarIssue is the requirement identity shown next to a LOOP run.
type SidebarIssue struct {
	Number         int
	Title          string
	AssigneeUserID int64
	ProjectID      string
}

// IssueSidebarIdentities loads only the requirement number and title, never
// the description or the comments.
func (r *IssuesRepo) IssueSidebarIdentities(ids []string) map[string]SidebarIssue {
	out := make(map[string]SidebarIssue, len(ids))
	if len(ids) == 0 {
		return out
	}
	for start := 0; start < len(ids); start += 500 {
		var rows []struct {
			ID             string
			Number         int
			Title          string
			AssigneeUserID int64
			ProjectID      string
		}
		err := r.DB.Table("issues").Select("id, number, title, assignee_user_id, project_id").
			Where("id IN ?", ids[start:min(start+500, len(ids))]).Scan(&rows).Error
		if err != nil {
			log.Printf("sidebar issue identity read failed: %v", err)
			return out
		}
		for _, row := range rows {
			out[row.ID] = SidebarIssue{Number: row.Number, Title: row.Title, AssigneeUserID: row.AssigneeUserID, ProjectID: row.ProjectID}
		}
	}
	return out
}

// AssistantSessionMessageCounts reports persisted message counts so the history
// list can tell an unused LOOP run conversation from one that already holds a
// discussion, without transferring transcripts. The list projection strips
// messages, so the count has to come from the stored payload.
func (r *AssistantRepo) AssistantSessionMessageCounts(ids []string) map[string]int {
	out := make(map[string]int, len(ids))
	if len(ids) == 0 {
		return out
	}
	expr := "COALESCE(json_array_length(payload, '$.messages'), 0)"
	if r.isMySQL() {
		expr = "COALESCE(JSON_LENGTH(JSON_EXTRACT(payload, '$.messages')), 0)"
	}
	for start := 0; start < len(ids); start += 500 {
		var rows []struct {
			ID    string
			Total int
		}
		err := r.DB.Table("assistant_sessions").Select("id, "+expr+" AS total").
			Where("id IN ?", ids[start:min(start+500, len(ids))]).Scan(&rows).Error
		if err != nil {
			log.Printf("assistant message count read failed: %v", err)
			return out
		}
		for _, row := range rows {
			out[row.ID] = row.Total
		}
	}
	return out
}
