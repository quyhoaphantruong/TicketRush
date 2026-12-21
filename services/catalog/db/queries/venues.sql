-- name: CreateVenue :one
INSERT INTO venues (name, address, city)
VALUES ($1, $2, $3)
RETURNING *;
