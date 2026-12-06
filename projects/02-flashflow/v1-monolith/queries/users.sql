-- name: CreateUser :one
INSERT INTO users (email, username, password_hash, role)
VALUES ($1, $2, $3, $4)
RETURNING id, email, username, password_hash, role, created_at, updated_at;

-- name: GetUserByEmail :one
SELECT id, email, username, password_hash, role, created_at, updated_at
FROM users
WHERE email = $1;

-- name: GetUserByID :one
SELECT id, email, username, password_hash, role, created_at, updated_at
FROM users
WHERE id = $1;
