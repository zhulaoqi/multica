-- Retire the rule rows before restoring the narrower check from 555.
DELETE FROM issue_wakeup WHERE system_rule = 'dependencies_done';
ALTER TABLE issue_wakeup DROP CONSTRAINT IF EXISTS issue_wakeup_system_rule_check;
ALTER TABLE issue_wakeup ADD CONSTRAINT issue_wakeup_system_rule_check
    CHECK (system_rule IN ('child_done'));

DROP INDEX IF EXISTS idx_dependency_workspace_issue;
DROP INDEX IF EXISTS idx_dependency_depends_workspace;
DROP INDEX IF EXISTS uq_issue_dependency_edge;
ALTER TABLE issue_dependency DROP CONSTRAINT IF EXISTS issue_dependency_no_self;
ALTER TABLE issue_dependency DROP COLUMN IF EXISTS created_at;
ALTER TABLE issue_dependency DROP COLUMN IF EXISTS workspace_id;
