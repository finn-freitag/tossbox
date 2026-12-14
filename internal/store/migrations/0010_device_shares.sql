-- Devices shared with other users. role: viewer (status only), user
-- (credentials, console, power), manager (also extend, backups, restore,
-- password reset). Only the owner and admins delete, re-share or set the TTL.
CREATE TABLE device_shares (
    device_id  uuid NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role       text NOT NULL CHECK (role IN ('viewer', 'user', 'manager')),
    created_by uuid REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (device_id, user_id)
);
CREATE INDEX device_shares_user_idx ON device_shares (user_id);
