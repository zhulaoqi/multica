-- Activate the dormant issue_dependency table as a task DAG. The edge
-- (issue_id, depends_on_issue_id) means "issue_id waits for
-- depends_on_issue_id"; type related is informational, the other two gate.
ALTER TABLE issue_dependency
    ADD COLUMN workspace_id uuid,
    ADD COLUMN created_at timestamptz NOT NULL DEFAULT now();

-- Defensive cleanup before the uniqueness and self-edge constraints: the table
-- was never written by business code, but old/manual rows must not block the
-- migration.
DELETE FROM issue_dependency a
    USING issue_dependency b
    WHERE a.issue_id = b.issue_id
      AND a.depends_on_issue_id = b.depends_on_issue_id
      AND a.ctid > b.ctid;
DELETE FROM issue_dependency WHERE issue_id = depends_on_issue_id;

UPDATE issue_dependency d
    SET workspace_id = i.workspace_id
    FROM issue i
    WHERE i.id = d.issue_id;

ALTER TABLE issue_dependency ALTER COLUMN workspace_id SET NOT NULL;
ALTER TABLE issue_dependency
    ADD CONSTRAINT issue_dependency_no_self CHECK (issue_id <> depends_on_issue_id);

CREATE UNIQUE INDEX uq_issue_dependency_edge
    ON issue_dependency(issue_id, depends_on_issue_id);
CREATE INDEX idx_dependency_depends_workspace
    ON issue_dependency(depends_on_issue_id, workspace_id);
CREATE INDEX idx_dependency_workspace_issue
    ON issue_dependency(workspace_id, issue_id);

-- 555 constrained system_rule to the only rule that existed then. The
-- dependency gate adds a second platform-owned rule, so the check has to
-- admit it before EnsureDependencyRule can insert a row.
ALTER TABLE issue_wakeup DROP CONSTRAINT IF EXISTS issue_wakeup_system_rule_check;
ALTER TABLE issue_wakeup ADD CONSTRAINT issue_wakeup_system_rule_check
    CHECK (system_rule IN ('child_done', 'dependencies_done'));
