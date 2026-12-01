-- name: CreateAttentionRequest :one
INSERT INTO attention_request (
    id, workspace_id, issue_id, task_id, agent_id, recipient_id,
    question, options, expires_at, escalate_to, client_request_id
) VALUES (
    @id, @workspace_id, @issue_id, @task_id, @agent_id, @recipient_id,
    @question, @options, @expires_at,
    sqlc.narg('escalate_to'), sqlc.narg('client_request_id')
) RETURNING *;

-- name: GetAttentionRequest :one
SELECT * FROM attention_request
WHERE id = @id AND workspace_id = @workspace_id;

-- name: GetAttentionRequestByClientID :one
SELECT * FROM attention_request
WHERE workspace_id = @workspace_id
  AND agent_id = @agent_id
  AND client_request_id = @client_request_id;

-- name: LockAttentionRequest :one
SELECT * FROM attention_request
WHERE id = @id AND workspace_id = @workspace_id
FOR UPDATE;

-- name: ListAttentionRequests :many
SELECT * FROM attention_request
WHERE workspace_id = @workspace_id
  AND (sqlc.narg('issue_id')::uuid IS NULL OR issue_id = sqlc.narg('issue_id')::uuid)
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status')::text)
  AND (sqlc.narg('agent_id')::uuid IS NULL OR agent_id = sqlc.narg('agent_id')::uuid)
  AND (sqlc.narg('recipient_id')::uuid IS NULL OR recipient_id = sqlc.narg('recipient_id')::uuid)
ORDER BY created_at DESC, id DESC
LIMIT 100;

-- name: AnswerAttentionRequest :one
UPDATE attention_request
SET status = 'answered', answer = @answer, answered_by = @answered_by,
    answered_at = now(), updated_at = now()
WHERE id = @id AND workspace_id = @workspace_id AND status = 'open'
RETURNING *;

-- name: CancelAttentionRequest :one
UPDATE attention_request
SET status = 'cancelled', cancelled_at = now(), updated_at = now()
WHERE id = @id AND workspace_id = @workspace_id AND status = 'open'
RETURNING *;

-- name: TimeoutAttentionRequest :one
UPDATE attention_request
SET status = 'timed_out', timed_out_at = now(), updated_at = now()
WHERE id = @id AND workspace_id = @workspace_id AND status = 'open'
RETURNING *;

-- name: ListExpiredOpenAttentionRequests :many
-- The timeout sweep reads the due rows without locking them: each row is
-- settled in its own transaction by the conditional update below, so two
-- servers racing here still settle a row exactly once. One poisoned request
-- must not roll back its batch mates.
SELECT * FROM attention_request
WHERE status = 'open' AND expires_at <= now()
ORDER BY expires_at, id
LIMIT @row_limit;

-- name: MarkAttentionInboxRead :execrows
-- The inbox item carries its attention id in details; read-state is tracked on
-- the item so the card stops asking once the request is settled.
UPDATE inbox_item SET read = true
WHERE workspace_id = @workspace_id
  AND recipient_type = 'member'
  AND recipient_id = @recipient_id
  AND type = 'agent_attention'
  AND archived = false
  AND read = false
  AND details ->> 'attention_id' = @attention_id::text;

-- name: GetAttentionInboxItem :one
SELECT * FROM inbox_item
WHERE workspace_id = @workspace_id
  AND recipient_type = 'member'
  AND recipient_id = @recipient_id
  AND type = 'agent_attention'
  AND details ->> 'attention_id' = @attention_id::text
ORDER BY created_at DESC, id DESC
LIMIT 1;
