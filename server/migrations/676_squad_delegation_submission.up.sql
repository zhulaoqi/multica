-- A worker's submission for review. The unique (delegation_id, revision) pair
-- ties a submission to one delegation revision; at most one is open at a time.
CREATE TABLE squad_delegation_submission (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    delegation_id uuid NOT NULL REFERENCES squad_delegation(id) ON DELETE CASCADE,
    workspace_id uuid NOT NULL,
    revision bigint NOT NULL,
    status text NOT NULL
        CHECK (status IN ('submitted', 'accepted', 'rejected', 'superseded')),
    summary text NOT NULL,
    comment_id uuid,
    submitted_by_task_id uuid NOT NULL,
    worker_agent_id uuid NOT NULL,
    client_request_id text,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    decided_at timestamptz,
    decided_by_task_id uuid,
    decision_note text NOT NULL DEFAULT '',
    UNIQUE (delegation_id, revision)
);

CREATE UNIQUE INDEX uq_open_delegation_submission
    ON squad_delegation_submission(delegation_id) WHERE status = 'submitted';
CREATE UNIQUE INDEX uq_delegation_submission_client
    ON squad_delegation_submission(delegation_id, client_request_id)
    WHERE client_request_id IS NOT NULL;

ALTER TABLE squad_delegation
    ADD CONSTRAINT fk_delegation_current_submission
    FOREIGN KEY (current_submission_id) REFERENCES squad_delegation_submission(id)
    ON DELETE SET NULL;
