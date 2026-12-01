-- Task DAG edges. The row (issue_id, depends_on_issue_id) means "issue_id
-- waits for depends_on_issue_id". type 'related' is informational; 'blocks'
-- and 'blocked_by' both gate (the direction is the same row shape, so the
-- legacy type values are kept for existing rows).

-- name: AddIssueDependency :one
INSERT INTO issue_dependency (id, workspace_id, issue_id, depends_on_issue_id, type)
VALUES (@id, @workspace_id, @issue_id, @depends_on_issue_id, @type)
ON CONFLICT (issue_id, depends_on_issue_id) DO NOTHING
RETURNING *;

-- name: GetIssueDependency :one
SELECT * FROM issue_dependency
WHERE workspace_id = @workspace_id
  AND issue_id = @issue_id AND depends_on_issue_id = @depends_on_issue_id;

-- name: ListIssueDependencies :many
-- All edges of one issue (related included), joined with the prerequisite's
-- display fields and its current satisfaction state.
SELECT d.id, d.issue_id, d.depends_on_issue_id, d.type, d.created_at,
       p.number AS depends_number, p.title AS depends_title, p.status AS depends_status,
       COALESCE((SELECT s.category FROM issue_status s
                 WHERE s.workspace_id = p.workspace_id AND s.key = p.status), '')::text AS depends_category,
       EXISTS(SELECT 1 FROM squad_delegation sd
              WHERE sd.child_issue_id = p.id AND sd.status = 'accepted') AS depends_delegation_accepted
FROM issue_dependency d
JOIN issue p ON p.id = d.depends_on_issue_id AND p.workspace_id = d.workspace_id
WHERE d.workspace_id = @workspace_id AND d.issue_id = @issue_id
ORDER BY d.created_at, d.id;

-- name: RemoveIssueDependency :execrows
DELETE FROM issue_dependency
WHERE workspace_id = @workspace_id
  AND issue_id = @issue_id AND depends_on_issue_id = @depends_on_issue_id;

-- name: CountGatingDependencies :one
SELECT count(*) FROM issue_dependency
WHERE workspace_id = @workspace_id AND issue_id = @issue_id AND type <> 'related';

-- name: CountUnsatisfiedDependencies :one
-- Gating prerequisites that are neither closed nor covered by an accepted
-- delegation. 'cancelled' counts as satisfied: a terminated prerequisite is
-- over, not pending. Custom done/closed statuses are read from the catalog.
SELECT count(*) FROM issue_dependency d
JOIN issue p ON p.id = d.depends_on_issue_id AND p.workspace_id = d.workspace_id
WHERE d.workspace_id = @workspace_id AND d.issue_id = @issue_id
  AND d.type <> 'related'
  AND NOT (
    p.status IN ('done', 'cancelled')
    OR EXISTS (SELECT 1 FROM issue_status s
               WHERE s.workspace_id = p.workspace_id AND s.key = p.status
                 AND s.category IN ('done', 'closed'))
    OR EXISTS (SELECT 1 FROM squad_delegation sd
               WHERE sd.child_issue_id = p.id AND sd.status = 'accepted')
  );

-- name: ListDependenciesForGate :many
-- The condition evaluator's view: each gating prerequisite with its status,
-- catalog category and whether an accepted delegation covers it.
SELECT d.depends_on_issue_id AS issue_id,
       p.status,
       COALESCE((SELECT s.category FROM issue_status s
                 WHERE s.workspace_id = p.workspace_id AND s.key = p.status), '')::text AS category,
       EXISTS(SELECT 1 FROM squad_delegation sd
              WHERE sd.child_issue_id = p.id AND sd.status = 'accepted') AS delegation_accepted,
       (COALESCE(ws.issue_prefix, '') || '-' || p.number)::text AS identifier
FROM issue_dependency d
JOIN issue p ON p.id = d.depends_on_issue_id AND p.workspace_id = d.workspace_id
JOIN workspace ws ON ws.id = p.workspace_id
WHERE d.workspace_id = @workspace_id AND d.issue_id = @issue_id
  AND d.type <> 'related'
ORDER BY p.number, d.depends_on_issue_id;

-- name: DependencyPathExists :one
-- Cycle check before inserting A -> B: walk B's own gating prerequisites and
-- ask whether A is among them. 'related' edges do not gate, so a loop through
-- them is not a cycle; ignoring them also means promoting a related edge to a
-- gating one is checked against the gating graph alone. Wrapped in the
-- caller's advisory lock so two concurrent edges cannot each pass and
-- together close a cycle.
WITH RECURSIVE reach(id) AS (
    SELECT @from_issue_id::uuid
    UNION
    SELECT d.depends_on_issue_id
    FROM issue_dependency d
    JOIN reach r ON d.issue_id = r.id
    WHERE d.workspace_id = @workspace_id
      AND d.type <> 'related'
)
SELECT EXISTS(SELECT 1 FROM reach WHERE id = @to_issue_id::uuid);

-- name: UpdateIssueDependencyType :one
-- Adding an edge that already exists as 'related' promotes it (and vice
-- versa) instead of silently keeping the old type: the caller asked for a
-- gate and must get one.
UPDATE issue_dependency SET type = @type
WHERE workspace_id = @workspace_id
  AND issue_id = @issue_id AND depends_on_issue_id = @depends_on_issue_id
RETURNING *;
