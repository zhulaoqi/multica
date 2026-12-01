-- Structured human-in-the-loop request from a running agent. The inbox item
-- carries the same facts as strings; this row is the durable state.
CREATE TABLE attention_request (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    task_id uuid NOT NULL,
    agent_id uuid NOT NULL,
    -- member user_id; also the wakeup creator used on answer/timeout.
    recipient_id uuid NOT NULL,
    question text NOT NULL,
    options jsonb NOT NULL DEFAULT '[]'::jsonb,
    status text NOT NULL DEFAULT 'open'
        CHECK (status IN ('open', 'answered', 'timed_out', 'cancelled')),
    answer text,
    answered_by uuid,
    expires_at timestamptz NOT NULL,
    escalate_to uuid,
    client_request_id text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    answered_at timestamptz,
    timed_out_at timestamptz,
    cancelled_at timestamptz
);

CREATE INDEX idx_attention_issue_status
    ON attention_request(workspace_id, issue_id, status);
CREATE INDEX idx_attention_open_expiry
    ON attention_request(expires_at) WHERE status = 'open';
CREATE UNIQUE INDEX uq_attention_client
    ON attention_request(workspace_id, agent_id, client_request_id)
    WHERE client_request_id IS NOT NULL;
