-- name: PruneVerificationLimits :exec
DELETE FROM verification_send_limits WHERE last_sent_ms <= ? ORDER BY last_sent_ms LIMIT 16;

-- name: LockVerificationRecipient :exec
INSERT INTO verification_send_limits (recipient_hash, sent_times, last_sent_ms)
VALUES (?, JSON_ARRAY(), 0)
ON DUPLICATE KEY UPDATE last_sent_ms = last_sent_ms;

-- name: VerificationSendTimes :one
SELECT sent_times FROM verification_send_limits WHERE recipient_hash = ? FOR UPDATE;

-- name: SaveVerificationSendTimes :exec
UPDATE verification_send_limits SET sent_times = ?, last_sent_ms = ? WHERE recipient_hash = ?;
