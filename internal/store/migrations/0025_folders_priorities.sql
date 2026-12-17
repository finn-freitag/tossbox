-- Per-user folders of devices (optional colour, default priority, sort order)
-- and free-form tags; device priorities for preemption; RAM overcommit per node.
CREATE TABLE device_folders (
    id         uuid PRIMARY KEY,
    owner_id   uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       text NOT NULL,
    color      text NOT NULL DEFAULT '',
    -- Default priority of the folder's devices: 0 low, 1 normal, 2 high,
    -- 3 critical; NULL = none (devices are normal).
    priority   smallint CHECK (priority BETWEEN 0 AND 3),
    sort_order integer NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX device_folders_name_idx ON device_folders (owner_id, lower(name));

ALTER TABLE devices
    -- A device is in at most one folder; deleting the folder unfiles it.
    ADD COLUMN folder_id uuid REFERENCES device_folders(id) ON DELETE SET NULL,
    ADD COLUMN tags text[] NOT NULL DEFAULT '{}',
    -- Own priority (NULL = the folder's default, else normal).
    ADD COLUMN priority smallint CHECK (priority BETWEEN 0 AND 3),
    -- Last time the desired power state changed (preemption order).
    ADD COLUMN power_changed_at timestamptz NOT NULL DEFAULT now(),
    -- Stopped by preemption: when and why.
    ADD COLUMN preempted_at timestamptz,
    ADD COLUMN preempted_reason text NOT NULL DEFAULT '',
    -- A start waiting for preempted devices to stop: since when and for which
    -- devices. The device keeps power=stopped until they stopped; it counts
    -- as running for the node's capacity meanwhile.
    ADD COLUMN start_pending_since timestamptz,
    ADD COLUMN start_waits_for uuid[] NOT NULL DEFAULT '{}';
UPDATE devices SET power_changed_at = created_at;
CREATE INDEX devices_folder_idx ON devices (folder_id) WHERE folder_id IS NOT NULL;

-- Own RAM overcommit ratio of a node (NULL = the global setting; 1 = off).
ALTER TABLE nodes ADD COLUMN ram_overcommit double precision CHECK (ram_overcommit IS NULL OR ram_overcommit >= 1);
