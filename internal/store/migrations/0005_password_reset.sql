-- Device password resets: the revision the dashboard wants (bumped on each
-- reset), the revision the agent reports as active in the device and why
-- applying the latest one failed.
ALTER TABLE devices ADD COLUMN password_revision bigint NOT NULL DEFAULT 0;
ALTER TABLE devices ADD COLUMN password_applied_revision bigint NOT NULL DEFAULT 0;
ALTER TABLE devices ADD COLUMN password_error text NOT NULL DEFAULT '';
