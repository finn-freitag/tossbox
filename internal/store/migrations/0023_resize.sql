-- Resize: what the node reports the device has now (NULL = unknown),
-- whether the requested resources wait for the next stop, and why they
-- aren't (fully) applied. restart_pending: the dashboard stops the device
-- and starts it again to apply a resize now.
ALTER TABLE devices ADD COLUMN applied_resources jsonb;
ALTER TABLE devices ADD COLUMN resources_pending boolean NOT NULL DEFAULT false;
ALTER TABLE devices ADD COLUMN resize_error text NOT NULL DEFAULT '';
ALTER TABLE devices ADD COLUMN restart_pending boolean NOT NULL DEFAULT false;
