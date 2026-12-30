-- Delivery plan and digest for one issue. No foreign keys: the application
-- deletes these rows with the issue.
CREATE TABLE IF NOT EXISTS issue_delivery (
    issue_id uuid PRIMARY KEY,
    workspace_id uuid NOT NULL,
    status text NOT NULL,
    plan jsonb,
    failure_reason text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS issue_digest (
    issue_id uuid PRIMARY KEY,
    workspace_id uuid NOT NULL,
    status text NOT NULL,
    body jsonb NOT NULL DEFAULT '[]'::jsonb,
    updated_at timestamptz NOT NULL DEFAULT now()
);
