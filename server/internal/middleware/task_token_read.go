package middleware

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/internal/workspaceaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TaskTokenReadWorkspaceHeader carries the workspace a running agent asked to
// read when that workspace is not the one bound into the task token. Auth
// writes it; clients cannot supply it.
const TaskTokenReadWorkspaceHeader = "X-Task-Read-Workspace-ID"

func taskTokenReadMethod(r *http.Request) bool {
	return r.Method == http.MethodGet || r.Method == http.MethodHead
}

// TaskTokenMayReadWorkspace reports whether this running task may read
// workspaceID: the agent family belongs there, and the person asking can
// already open it. The returned user is that asker, never the runtime owner.
func TaskTokenMayReadWorkspace(ctx context.Context, queries *db.Queries, taskID, workspaceID string) (pgtype.UUID, bool, error) {
	taskUUID, err := util.ParseUUID(taskID)
	if err != nil {
		return pgtype.UUID{}, false, nil
	}
	wsUUID, err := util.ParseUUID(workspaceID)
	if err != nil {
		return pgtype.UUID{}, false, nil
	}
	task, err := queries.GetAgentTask(ctx, taskUUID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return pgtype.UUID{}, false, nil
		}
		return pgtype.UUID{}, false, err
	}
	if task.Status == "completed" || task.Status == "failed" || task.Status == "cancelled" {
		return pgtype.UUID{}, false, nil
	}
	if !task.OriginatorUserID.Valid {
		return pgtype.UUID{}, false, nil
	}
	present, err := agentFamilyWorkspaceIDs(ctx, queries, task.AgentID)
	if err != nil {
		return pgtype.UUID{}, false, err
	}
	if !present[util.UUIDToString(wsUUID)] {
		return pgtype.UUID{}, false, nil
	}
	access, err := workspaceaccess.Resolve(ctx, queries, wsUUID, task.OriginatorUserID, false)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return pgtype.UUID{}, false, nil
		}
		return pgtype.UUID{}, false, err
	}
	if !access.Allowed() && !access.Viewer() {
		return pgtype.UUID{}, false, nil
	}
	return task.OriginatorUserID, true, nil
}

func agentFamilyWorkspaceIDs(ctx context.Context, queries *db.Queries, agentID pgtype.UUID) (map[string]bool, error) {
	agent, err := queries.GetAgent(ctx, agentID)
	if err != nil {
		return nil, err
	}
	sourceID := agent.ID
	if agent.SourceAgentID.Valid {
		sourceID = agent.SourceAgentID
	}
	source, err := queries.GetAgent(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	present := map[string]bool{}
	if !source.ArchivedAt.Valid {
		present[util.UUIDToString(source.WorkspaceID)] = true
	}
	projections, err := queries.ListAgentProjectionsForSource(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	for _, projection := range projections {
		if projection.ArchivedAt.Valid {
			continue
		}
		present[util.UUIDToString(projection.WorkspaceID)] = true
	}
	return present, nil
}
