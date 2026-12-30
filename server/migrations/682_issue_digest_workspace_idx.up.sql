CREATE INDEX CONCURRENTLY IF NOT EXISTS issue_digest_workspace_idx
    ON issue_digest (workspace_id);
