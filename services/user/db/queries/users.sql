-- name: CreateUser :exec
INSERT INTO users (id, username, email, password_hash)
VALUES (@id, @username, @email, @password_hash);

-- name: GetUserByEmail :one
-- Uses users_email_lower_key.
SELECT id, username, email, password_hash, created_at
FROM users
WHERE lower(email) = lower(@email);

-- name: GetUser :one
SELECT id, username, email, password_hash, created_at
FROM users
WHERE id = @id;
