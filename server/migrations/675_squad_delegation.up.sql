-- Structured leader -> member delegation for a squad (AgentTeams-style taskflow).
-- One active delegation per child issue; a new revision reuses the same row.
CREATE TABLE squad_delegation (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL,
    squad_id uuid NOT NULL,
    parent_issue_id uuid NOT NULL,
    child_issue_id uuid NOT NULL,
    leader_agent_id uuid NOT NULL,
    worker_agent_id uuid NOT NULL,
    leader_task_id uuid NOT NULL,
    goal text NOT NULL,
    input text NOT NULL DEFAULT '',
    acceptance text NOT NULL,
    boundary text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'assigned'
        CHECK (status IN ('assigned', 'acked', 'submitted', 'accepted', 'cancelled')),
    revision bigint NOT NULL DEFAULT 1,
    -- A submit is only valid from a task created at/after this instant, so a
    -- worker task from before a reject/retry cannot submit against the new
    -- revision. Bumped whenever the revision is bumped.
    fenced_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    dedupe_key text NOT NULL,
    current_submission_id uuid,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    acked_at timestamptz,
    submitted_at timestamptz,
    accepted_at timestamptz,
    cancelled_at timestamptz,
    UNIQUE (workspace_id, squad_id, dedupe_key)
);

CREATE UNIQUE INDEX uq_active_delegation_child ON squad_delegation(child_issue_id)
    WHERE status IN ('assigned', 'acked', 'submitted');
CREATE INDEX idx_delegation_squad_status
    ON squad_delegation(workspace_id, squad_id, status, created_at DESC);
CREATE INDEX idx_delegation_worker
    ON squad_delegation(workspace_id, worker_agent_id, status);
