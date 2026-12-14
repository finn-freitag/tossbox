-- Email address of a user (set by admins or from a verified OIDC claim);
-- used to link a first single sign-on login to an existing local account.
ALTER TABLE users ADD COLUMN email text NOT NULL DEFAULT '';
CREATE INDEX users_email_idx ON users (lower(email)) WHERE email <> '';

-- Single sign-on identities: one row per (issuer, subject) linked to a user.
CREATE TABLE user_identities (
    issuer        text NOT NULL,
    subject       text NOT NULL,
    user_id       uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    email         text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (issuer, subject)
);
CREATE INDEX user_identities_user_idx ON user_identities (user_id);
