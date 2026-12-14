-- Off-node backups: a backup can also be uploaded to the dashboard
-- (artifact_id, state in artifacts). node_id is the node that stores the
-- local copy (devices can move between nodes). internal backups are made
-- by the dashboard itself (moves) and not shown to users.
ALTER TABLE device_backups ADD COLUMN artifact_id uuid REFERENCES artifacts(id) ON DELETE SET NULL;
ALTER TABLE device_backups ADD COLUMN node_id uuid;
UPDATE device_backups b SET node_id = d.node_id FROM devices d WHERE d.id = b.device_id;
ALTER TABLE device_backups ADD COLUMN internal boolean NOT NULL DEFAULT false;

-- Scheduled backups are exported too.
ALTER TABLE devices ADD COLUMN backup_export boolean NOT NULL DEFAULT false;
-- Restore from an artifact (devices created from an off-node backup and
-- moved devices) instead of a local backup.
ALTER TABLE devices ADD COLUMN restore_artifact_id uuid;
