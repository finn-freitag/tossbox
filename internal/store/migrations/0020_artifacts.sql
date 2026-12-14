-- Artifacts: payloads the dashboard keeps off the nodes (exported backups,
-- temporary backups of devices being moved, captured template images). The
-- payload itself lives in the configured artifact storage (storage_backend,
-- storage_key).
--   kind:    backup | image (agentv1.ArtifactKind)
--   purpose: backup (off-node backup of a device), move (temporary, deleted
--            after the move), template (image of a user template)
--   state:   pending (waiting for the upload) | ready | failed
CREATE TABLE artifacts (
    id                 uuid PRIMARY KEY,
    kind               text NOT NULL CHECK (kind IN ('backup', 'image')),
    purpose            text NOT NULL CHECK (purpose IN ('backup', 'move', 'template')),
    owner_id           uuid NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    state              text NOT NULL DEFAULT 'pending',
    message            text NOT NULL DEFAULT '',
    error              text NOT NULL DEFAULT '',
    done_bytes         bigint NOT NULL DEFAULT 0,
    total_bytes        bigint NOT NULL DEFAULT 0,
    -- Uploads are only accepted from this driver (the source device's).
    driver             text NOT NULL,
    -- No foreign keys: off-node backups outlive their device and node.
    source_device_id   uuid,
    source_device_name text NOT NULL DEFAULT '',
    source_hostname    text NOT NULL DEFAULT '',
    source_node_id     uuid,
    source_backup_id   uuid,
    -- What is needed to recreate the source device (template snapshot,
    -- services, user, encrypted password, resources, ...).
    source             jsonb NOT NULL DEFAULT '{}',
    name               text NOT NULL DEFAULT '',
    size_bytes         bigint NOT NULL DEFAULT 0,
    content_size_bytes bigint NOT NULL DEFAULT 0,
    sha256             text NOT NULL DEFAULT '',
    -- ArtifactInfo (protojson, snake_case) as sent by the uploading agent.
    info               jsonb NOT NULL DEFAULT '{}',
    storage_backend    text NOT NULL DEFAULT '',
    storage_key        text NOT NULL DEFAULT '',
    created_at         timestamptz NOT NULL DEFAULT now(),
    completed_at       timestamptz,
    -- The source device was deleted (retention of orphaned backups).
    orphaned_at        timestamptz
);
CREATE INDEX artifacts_owner_idx ON artifacts (owner_id, created_at);
CREATE INDEX artifacts_source_device_idx ON artifacts (source_device_id);

-- Transfer tokens for agents. Only a hash is stored; the token itself is an
-- HMAC over the row (keyed with the dashboard secret), so the dashboard can
-- send the same token again (Welcome) without storing it. Each token is
-- bound to one node, artifact and direction and expires. Deleting a row
-- revokes the token.
CREATE TABLE artifact_tokens (
    id          uuid PRIMARY KEY,
    token_hash  text NOT NULL,
    artifact_id uuid NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
    node_id     uuid NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    -- The device whose spec carries the token (revoked when it is deleted).
    device_id   uuid NOT NULL,
    direction   text NOT NULL CHECK (direction IN ('upload', 'download')),
    expires_at  timestamptz NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX artifact_tokens_lookup_idx ON artifact_tokens (artifact_id, node_id, device_id, direction, created_at);
CREATE INDEX artifact_tokens_device_idx ON artifact_tokens (device_id);
CREATE INDEX artifact_tokens_expires_idx ON artifact_tokens (expires_at);
