-- Accounts (docs/04-data-model.md: User). Passwords are bcrypt hashes, never plain text.
CREATE TABLE users (
    id            uuid        PRIMARY KEY,
    username      text        NOT NULL,
    email         text        NOT NULL, -- stored lowercased
    password_hash text        NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);

-- Unique ignoring case: "Hoa" and "hoa" are the same user. The index names are mapped to
-- USERNAME_TAKEN / EMAIL_TAKEN in internal/account, so keep them in step.
CREATE UNIQUE INDEX users_username_lower_key ON users (lower(username));
CREATE UNIQUE INDEX users_email_lower_key ON users (lower(email));
