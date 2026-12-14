-- Draining nodes get no new devices.
ALTER TABLE nodes ADD COLUMN draining boolean NOT NULL DEFAULT false;

-- Moving a device to another node (persistent state machine, see
-- core/moves.go). state: queued | exporting | restoring | done | failed |
-- cancelled. The device row stays on the source node until the target has
-- restored it (cutover).
CREATE TABLE device_moves (
    id                 uuid PRIMARY KEY,
    device_id          uuid NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    source_node_id     uuid NOT NULL,
    target_node_id     uuid NOT NULL,
    state              text NOT NULL,
    -- Part of a drain of the source node.
    drain              boolean NOT NULL DEFAULT false,
    prev_power         text NOT NULL,
    backup_id          uuid,
    artifact_id        uuid,
    restore_revision   bigint NOT NULL DEFAULT 0,
    message            text NOT NULL DEFAULT '',
    error              text NOT NULL DEFAULT '',
    -- Last status the target node reported for the device.
    target_state       text NOT NULL DEFAULT '',
    target_ready       boolean NOT NULL DEFAULT false,
    target_restore_rev bigint NOT NULL DEFAULT 0,
    target_restore_err text NOT NULL DEFAULT '',
    requested_by       uuid,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    phase_at           timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX device_moves_active_idx ON device_moves (device_id) WHERE state IN ('queued', 'exporting', 'restoring');
CREATE INDEX device_moves_source_idx ON device_moves (source_node_id, created_at);
