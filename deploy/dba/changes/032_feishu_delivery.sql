-- Opt-in Feishu body for mentions. Inbox stays unconditional. Dispatch
-- status cards do not read these columns.
ALTER TABLE autopilot ADD COLUMN IF NOT EXISTS feishu_delivery boolean NOT NULL DEFAULT false;
ALTER TABLE issue ADD COLUMN IF NOT EXISTS feishu_delivery boolean NOT NULL DEFAULT false;
