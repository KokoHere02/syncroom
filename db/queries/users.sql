-- name: UserByPhone :one
SELECT * FROM users WHERE phone_e164 = ?;

-- name: UserByEmail :one
SELECT * FROM users WHERE email_normalized = ?;

-- name: UserByUsername :one
SELECT * FROM users WHERE username_normalized = ?;

-- name: SessionUser :one
SELECT id, nickname, role FROM users
WHERE id = ? AND auth_version = ? AND status = 'active';

-- name: CreateUser :exec
INSERT INTO users (
    id, phone_e164, email_normalized, username_normalized, nickname,
    password_hash, created_at_ms, updated_at_ms, verified_contact
) VALUES (UUID(), ?, ?, ?, ?, ?, ?, ?, ?);

-- name: VerifyContact :execrows
UPDATE users SET verified_contact = ?, updated_at_ms = ?
WHERE id = ? AND status = 'active' AND auth_version = ?;
