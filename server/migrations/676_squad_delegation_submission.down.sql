ALTER TABLE squad_delegation DROP CONSTRAINT IF EXISTS fk_delegation_current_submission;
DROP INDEX IF EXISTS uq_delegation_submission_client;
DROP INDEX IF EXISTS uq_open_delegation_submission;
DROP TABLE IF EXISTS squad_delegation_submission;
