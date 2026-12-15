-- name: CheckDevice :one
SELECT u.id,u.nickname,u.role,d.last_seen_ms FROM account_sessions d JOIN users u ON u.id=d.user_id
WHERE d.id=? AND d.user_id=? AND d.auth_version=? AND d.auth_version=u.auth_version AND u.status='active';
-- name: ListDevices :many
SELECT d.id,d.device_name,d.created_at_ms,d.last_seen_ms FROM account_sessions d
JOIN sessions s ON s.token=d.token_hash JOIN users u ON u.id=d.user_id AND u.auth_version=d.auth_version
WHERE d.user_id=? AND s.expiry>? ORDER BY d.last_seen_ms DESC,d.id;
-- name: TouchDevice :exec
UPDATE account_sessions SET last_seen_ms=sqlc.arg(now_ms) WHERE id=? AND last_seen_ms<sqlc.arg(cutoff);
-- name: RemoveDevice :execrows
DELETE FROM account_sessions WHERE user_id=? AND id=?;
