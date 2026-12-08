-- name: EnsureVoiceRoom :exec
INSERT IGNORE INTO room_voice_state(room_id) VALUES (?);
-- name: VoiceState :one
SELECT * FROM room_voice_state WHERE room_id=?;
-- name: WorkingVoiceRooms :many
SELECT room_id FROM room_voice_state v WHERE closed_epoch<epoch-1 OR EXISTS
(SELECT 1 FROM room_voice_sessions s WHERE s.room_id=v.room_id AND s.active_slot=1);
-- name: AdvanceVoiceEpoch :exec
UPDATE room_voice_state SET epoch=epoch+1 WHERE room_id=?;
-- name: ConfirmClosedEpoch :exec
UPDATE room_voice_state SET closed_epoch=sqlc.arg(retired) WHERE room_id=? AND closed_epoch=sqlc.arg(previous);
-- name: ResetVoiceObservations :exec
UPDATE room_voice_sessions SET connected=false,applied=false,speaking=false,last_seen_ms=? WHERE room_id=? AND active_slot=1;
-- name: MarkVoiceIssued :exec
UPDATE room_voice_sessions SET issued_epoch=? WHERE id=?;
-- name: ExposedVoiceSessions :many
SELECT s.* FROM room_voice_sessions s JOIN room_voice_state v ON v.room_id=s.room_id
WHERE s.room_id=? AND (s.active_slot=1 OR s.issued_epoch=v.epoch) ORDER BY s.user_id,s.id;
-- name: VoiceByOperation :one
SELECT * FROM room_voice_sessions WHERE room_id=? AND user_id=? AND operation_id=?;
-- name: VoiceSessions :many
SELECT * FROM room_voice_sessions WHERE room_id=? AND active_slot=1 ORDER BY user_id;
-- name: ActiveVoiceIdentity :one
SELECT EXISTS(SELECT 1 FROM room_voice_sessions WHERE room_id=? AND id=? AND active_slot=1);
-- name: CurrentVoiceSession :one
SELECT * FROM room_voice_sessions WHERE room_id=? AND user_id=? AND active_slot=1;
-- name: OpenVoiceSession :exec
INSERT INTO room_voice_sessions(id,room_id,user_id,device_id,operation_id,membership_version,last_seen_ms,desired) VALUES (?,?,?,?,?,?,?,?);
-- name: CloseVoiceSession :exec
UPDATE room_voice_sessions SET active_slot=NULL,connected=false,applied=false,speaking=false WHERE id=?;
-- name: CancelVoiceRequest :exec
UPDATE capability_requests SET state='cancelled' WHERE room_id=? AND user_id=? AND capability='publish_audio' AND state='pending';
-- name: SetVoiceDesired :exec
UPDATE room_voice_sessions SET desired=? WHERE id=?;
-- name: ObserveVoice :exec
UPDATE room_voice_sessions SET connected=?,applied=?,speaking=?,last_seen_ms=? WHERE id=? AND active_slot=1;
-- name: EligibleVoiceDevice :one
SELECT m.membership_version FROM room_members m JOIN users u ON u.id=m.user_id
JOIN account_sessions d ON d.user_id=u.id AND d.auth_version=u.auth_version
JOIN sessions s ON s.token=d.token_hash
WHERE m.room_id=? AND m.user_id=? AND d.id=? AND m.status='active' AND u.status='active' AND s.expiry>?;
