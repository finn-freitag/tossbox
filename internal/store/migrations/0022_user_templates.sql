-- Personal templates ("save as template"): a captured image artifact plus
-- the template data devices are created with. state: capturing | ready |
-- failed. shared: admins can offer a template to all users.
CREATE TABLE user_templates (
    id                   uuid PRIMARY KEY,
    owner_id             uuid NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    name                 text NOT NULL,
    description          text NOT NULL DEFAULT '',
    state                text NOT NULL DEFAULT 'capturing',
    message              text NOT NULL DEFAULT '',
    error                text NOT NULL DEFAULT '',
    shared               boolean NOT NULL DEFAULT false,
    artifact_id          uuid REFERENCES artifacts(id) ON DELETE SET NULL,
    based_on_template_id text NOT NULL DEFAULT '',
    based_on_version     text NOT NULL DEFAULT '',
    driver               text NOT NULL,
    arch                 text NOT NULL DEFAULT '',
    backend              text NOT NULL DEFAULT '',
    family               text NOT NULL,
    generalized          boolean NOT NULL DEFAULT false,
    min_storage_gb       bigint NOT NULL DEFAULT 0,
    -- Template data of the source device (catalog.Template JSON without images).
    template             jsonb NOT NULL DEFAULT '{}',
    -- Capture in progress: the device it is taken from and the capture id.
    source_device_id     uuid,
    capture_id           uuid,
    capture_backup_id    uuid,
    created_at           timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX user_templates_owner_idx ON user_templates (owner_id);
CREATE INDEX user_templates_source_idx ON user_templates (source_device_id) WHERE state = 'capturing';
