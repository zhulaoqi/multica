-- name: GetIssueDelivery :one
SELECT * FROM issue_delivery WHERE issue_id = $1;

-- name: UpsertIssueDelivery :one
INSERT INTO issue_delivery (issue_id, workspace_id, status, plan, failure_reason, updated_at)
VALUES ($1, $2, $3, $4, $5, now())
ON CONFLICT (issue_id) DO UPDATE
SET status = EXCLUDED.status,
    plan = EXCLUDED.plan,
    failure_reason = EXCLUDED.failure_reason,
    updated_at = now()
RETURNING *;

-- name: GetIssueDigest :one
SELECT * FROM issue_digest WHERE issue_id = $1;

-- name: UpsertIssueDigest :one
INSERT INTO issue_digest (issue_id, workspace_id, status, body, updated_at)
VALUES ($1, $2, $3, $4, now())
ON CONFLICT (issue_id) DO UPDATE
SET status = EXCLUDED.status,
    body = EXCLUDED.body,
    updated_at = now()
RETURNING *;

-- name: DeleteIssueDelivery :exec
DELETE FROM issue_delivery WHERE issue_id = $1;

-- name: DeleteIssueDigest :exec
DELETE FROM issue_digest WHERE issue_id = $1;
