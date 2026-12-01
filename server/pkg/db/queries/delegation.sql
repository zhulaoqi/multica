-- Structured squad delegation. The row is the durable taskflow state; the
-- worker task and the leader wakeup are derived work, not the source of truth.

-- name: CreateSquadDelegation :one
INSERT INTO squad_delegation (
    id, workspace_id, squad_id, parent_issue_id, child_issue_id,
    leader_agent_id, worker_agent_id, leader_task_id,
    goal, input, acceptance, boundary, dedupe_key
) VALUES (
    @id, @workspace_id, @squad_id, @parent_issue_id, @child_issue_id,
    @leader_agent_id, @worker_agent_id, @leader_task_id,
    @goal, @input, @acceptance, @boundary, @dedupe_key
)
ON CONFLICT (workspace_id, squad_id, dedupe_key) DO NOTHING
RETURNING *;

-- name: GetSquadDelegation :one
SELECT * FROM squad_delegation
WHERE id = @id AND workspace_id = @workspace_id;

-- name: GetSquadDelegationForUpdate :one
SELECT * FROM squad_delegation
WHERE id = @id AND workspace_id = @workspace_id
FOR UPDATE;

-- name: GetSquadDelegationByDedupe :one
SELECT * FROM squad_delegation
WHERE workspace_id = @workspace_id AND squad_id = @squad_id
  AND dedupe_key = @dedupe_key;

-- name: ListSquadDelegationsByParent :many
SELECT * FROM squad_delegation
WHERE workspace_id = @workspace_id AND parent_issue_id = @parent_issue_id
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status')::text)
ORDER BY created_at DESC, id DESC
LIMIT 200;

-- name: GetActiveSquadDelegationForChild :one
SELECT * FROM squad_delegation
WHERE workspace_id = @workspace_id AND child_issue_id = @child_issue_id
  AND status IN ('assigned', 'acked', 'submitted')
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: GetSquadDelegationForClaim :one
-- The claim-time brief lookup: only the states where the worker still needs
-- the goal/acceptance. submitted/accepted/cancelled runs get no brief.
SELECT * FROM squad_delegation
WHERE workspace_id = @workspace_id AND child_issue_id = @child_issue_id
  AND worker_agent_id = @worker_agent_id
  AND status IN ('assigned', 'acked')
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: AckSquadDelegation :one
UPDATE squad_delegation
SET status = 'acked', acked_at = COALESCE(acked_at, now()), updated_at = now()
WHERE id = @id AND workspace_id = @workspace_id AND status = 'assigned'
RETURNING *;

-- name: SetSquadDelegationSubmitted :one
UPDATE squad_delegation
SET status = 'submitted', submitted_at = now(),
    current_submission_id = @current_submission_id, updated_at = now()
WHERE id = @id AND workspace_id = @workspace_id
  AND revision = @revision AND status IN ('assigned', 'acked')
RETURNING *;

-- name: AcceptSquadDelegation :one
UPDATE squad_delegation
SET status = 'accepted', accepted_at = now(), updated_at = now()
WHERE id = @id AND workspace_id = @workspace_id
  AND revision = @revision AND status = 'submitted'
RETURNING *;

-- name: RejectSquadDelegation :one
UPDATE squad_delegation
SET status = 'assigned', revision = revision + 1,
    fenced_at = clock_timestamp(), current_submission_id = NULL, updated_at = now()
WHERE id = @id AND workspace_id = @workspace_id
  AND revision = @revision AND status = 'submitted'
RETURNING *;

-- name: CancelSquadDelegation :one
UPDATE squad_delegation
SET status = 'cancelled', cancelled_at = now(), updated_at = now()
WHERE id = @id AND workspace_id = @workspace_id
  AND status IN ('assigned', 'acked', 'submitted')
RETURNING *;

-- name: CreateSquadDelegationSubmission :one
INSERT INTO squad_delegation_submission (
    id, delegation_id, workspace_id, revision, status, summary, comment_id,
    submitted_by_task_id, worker_agent_id, client_request_id
) VALUES (
    @id, @delegation_id, @workspace_id, @revision, 'submitted', @summary,
    sqlc.narg('comment_id'), @submitted_by_task_id, @worker_agent_id,
    sqlc.narg('client_request_id')
)
ON CONFLICT (delegation_id, revision) DO NOTHING
RETURNING *;

-- name: GetSquadDelegationSubmission :one
SELECT * FROM squad_delegation_submission
WHERE id = @id AND delegation_id = @delegation_id;

-- name: GetSquadDelegationSubmissionForUpdate :one
SELECT * FROM squad_delegation_submission
WHERE id = @id AND delegation_id = @delegation_id
FOR UPDATE;

-- name: GetSquadDelegationSubmissionByRevision :one
SELECT * FROM squad_delegation_submission
WHERE delegation_id = @delegation_id AND revision = @revision;

-- name: GetOpenSquadDelegationSubmission :one
SELECT * FROM squad_delegation_submission
WHERE delegation_id = @delegation_id AND status = 'submitted';

-- name: GetSquadDelegationSubmissionByClient :one
SELECT * FROM squad_delegation_submission
WHERE delegation_id = @delegation_id AND client_request_id = @client_request_id;

-- name: GetLatestRejectedSquadDelegationSubmission :one
SELECT * FROM squad_delegation_submission
WHERE delegation_id = @delegation_id AND status = 'rejected'
ORDER BY revision DESC
LIMIT 1;

-- name: MarkSquadDelegationSubmissionAccepted :one
UPDATE squad_delegation_submission
SET status = 'accepted', decided_at = now(),
    decided_by_task_id = @decided_by_task_id, decision_note = @decision_note
WHERE id = @id AND delegation_id = @delegation_id
  AND revision = @revision AND status = 'submitted'
RETURNING *;

-- name: MarkSquadDelegationSubmissionRejected :one
UPDATE squad_delegation_submission
SET status = 'rejected', decided_at = now(),
    decided_by_task_id = @decided_by_task_id, decision_note = @decision_note
WHERE id = @id AND delegation_id = @delegation_id
  AND revision = @revision AND status = 'submitted'
RETURNING *;

-- name: SupersedeOpenSquadDelegationSubmission :exec
UPDATE squad_delegation_submission
SET status = 'superseded', decided_at = now(), decision_note = @decision_note
WHERE delegation_id = @delegation_id AND status = 'submitted';

-- name: AssignIssueToDelegationWorker :one
-- The delegate call adopts an unassigned child so the issue page shows who is
-- doing the work. A child already assigned to someone else is rejected by the
-- handler; this WHERE clause is the race-safe backstop.
UPDATE issue SET
    assignee_type = 'agent',
    assignee_id = @worker_agent_id,
    updated_at = now()
WHERE id = @id AND workspace_id = @workspace_id
  AND assignee_id IS NULL
RETURNING *;

-- name: MoveDelegatedIssueToDone :one
-- Conditional status write for delegation accept. Like the PR automation write,
-- it lands only if the issue still has the status/revision the accept saw, so
-- a concurrent status change wins instead of being overwritten. source_task_id
-- attributes the child event to the accepting leader run, so the leader is not
-- woken for a close it just performed itself.
WITH wakeup_source AS MATERIALIZED (
    SELECT set_config('multica.source_task_id', COALESCE(sqlc.narg('source_task_id')::uuid::text, ''), true)
)
UPDATE issue AS i SET
    status = 'done',
    duplicate_of_issue_id = NULL,
    position = CASE WHEN i.status IS DISTINCT FROM 'done' THEN (
        SELECT COALESCE(MIN(target.position), 0) - 1
        FROM issue AS target
        WHERE target.workspace_id = i.workspace_id
          AND target.status = 'done'
    ) ELSE i.position END,
    revision = i.revision + CASE WHEN i.status IS DISTINCT FROM 'done' THEN 1 ELSE 0 END,
    last_activity_at = CASE WHEN i.status IS DISTINCT FROM 'done'
        THEN GREATEST(COALESCE(i.last_activity_at, i.updated_at), now())
        ELSE i.last_activity_at
    END,
    updated_at = now()
FROM wakeup_source
WHERE i.id = @id AND i.workspace_id = @workspace_id
  AND i.status = @expected_status AND i.revision = @expected_revision
RETURNING i.*;
