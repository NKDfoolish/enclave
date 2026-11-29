-- name: CreateUser :one
INSERT INTO users (email, display_name, password_hash)
VALUES ($1, $2, $3)
RETURNING id, created_at;

-- name: UserByEmail :one
SELECT id, email, display_name, password_hash, created_at
FROM users
WHERE email = $1;
