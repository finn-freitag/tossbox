-- Notification channels. user_id NULL = global admin channel.
-- config holds the non-secret settings (URL, ntfy server/topic, email
-- address); secret_enc the encrypted webhook signing secret / ntfy token.
CREATE TABLE notification_channels (
    id           uuid PRIMARY KEY,
    user_id      uuid REFERENCES users(id) ON DELETE CASCADE,
    name         text NOT NULL,
    type         text NOT NULL CHECK (type IN ('webhook', 'ntfy', 'email')),
    config       jsonb NOT NULL DEFAULT '{}',
    secret_enc   text NOT NULL DEFAULT '',
    events       jsonb NOT NULL DEFAULT '[]',
    enabled      boolean NOT NULL DEFAULT true,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_sent_at timestamptz,
    last_error   text NOT NULL DEFAULT ''
);
CREATE INDEX notification_channels_user_idx ON notification_channels (user_id);

-- How long before a device expires its users are warned (minutes).
ALTER TABLE users ADD COLUMN notify_expiry_lead_minutes integer NOT NULL DEFAULT 60;

-- Notification bookkeeping per device: the expiry deadline the "expires
-- soon" warning was sent for (re-armed when expires_at changes) and whether
-- "ready" was sent since the device was created or last restored.
ALTER TABLE devices ADD COLUMN notified_expiry_at timestamptz;
ALTER TABLE devices ADD COLUMN notified_ready boolean NOT NULL DEFAULT false;
UPDATE devices SET notified_ready = true;
