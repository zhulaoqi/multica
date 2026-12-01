-- Opt-in: when a mentioned person should receive the mention text on Feishu.
-- Inbox delivery stays on for every issue. Existing dispatch cards do not
-- read this flag.
ALTER TABLE autopilot ADD COLUMN feishu_delivery boolean NOT NULL DEFAULT false;
ALTER TABLE issue ADD COLUMN feishu_delivery boolean NOT NULL DEFAULT false;
