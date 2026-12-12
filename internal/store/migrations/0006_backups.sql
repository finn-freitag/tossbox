-- Device backups (stored on the device's node). state: pending (requested,
-- not reported by the node yet), creating, ready, failed.
CREATE TABLE device_backups (
    id          uuid PRIMARY KEY,
    device_id   uuid NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    name        text NOT NULL DEFAULT '',
    scheduled   boolean NOT NULL DEFAULT false,
    state       text NOT NULL DEFAULT 'pending',
    message     text NOT NULL DEFAULT '',
    error       text NOT NULL DEFAULT '',
    size_mb     bigint NOT NULL DEFAULT 0,
    created_at  timestamptz NOT NULL DEFAULT now(),
    captured_at timestamptz
);
CREATE INDEX device_backups_device ON device_backups (device_id, created_at);

-- Restore requests: the revision the dashboard wants (bumped per request),
-- the backup to restore, the revision the node last applied and its error.
ALTER TABLE devices ADD COLUMN restore_revision bigint NOT NULL DEFAULT 0;
ALTER TABLE devices ADD COLUMN restore_backup_id text NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN restore_applied_revision bigint NOT NULL DEFAULT 0;
ALTER TABLE devices ADD COLUMN restore_error text NOT NULL DEFAULT '';

-- Backup schedule: every backup_interval_hours (0 = off), keeping the newest
-- backup_keep scheduled backups; backup_next_at is the next run.
ALTER TABLE devices ADD COLUMN backup_interval_hours integer NOT NULL DEFAULT 0;
ALTER TABLE devices ADD COLUMN backup_keep integer NOT NULL DEFAULT 0;
ALTER TABLE devices ADD COLUMN backup_next_at timestamptz;
