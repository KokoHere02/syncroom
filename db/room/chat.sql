-- name: AddMessage :exec
INSERT INTO room_messages(room_id,seq,actor_id,command_id,playback_resource_id,created_at_ms,message) VALUES (?,?,?,?,?,?,?);
-- name: MessagesBefore :many
SELECT message FROM room_messages WHERE room_id=? AND seq<sqlc.arg(before_seq) ORDER BY seq DESC LIMIT 31;
-- name: MessagesAfter :many
SELECT message FROM room_messages WHERE room_id=? AND seq>sqlc.arg(after_seq) AND seq<=sqlc.arg(through_seq) ORDER BY seq LIMIT 31;
-- name: EventMessages :many
SELECT seq,message FROM room_messages WHERE room_id=? AND seq>sqlc.arg(after_seq) AND seq<=sqlc.arg(through_seq) ORDER BY seq LIMIT 128;
-- name: MessageCountSince :one
SELECT COUNT(*) FROM room_messages WHERE room_id=? AND actor_id=? AND created_at_ms>=?;
-- name: ChatNickname :one
SELECT nickname FROM users WHERE id=?;
