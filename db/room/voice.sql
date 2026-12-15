-- name: EnsureVoiceRoom :exec
INSERT IGNORE INTO room_voice_state(room_id) VALUES (?);
-- name: VoiceState :one
SELECT room_id,epoch,closed_epoch,ready_epoch,media_revision FROM room_voice_state WHERE room_id=?;
-- name: BumpVoiceMediaRevision :exec
UPDATE room_voice_state SET media_revision=media_revision+1 WHERE room_id=?;
-- name: WorkingVoiceRooms :many
SELECT v.room_id FROM room_voice_state v JOIN rooms r ON r.id=v.room_id
WHERE r.status='active' OR v.closed_epoch<v.epoch-1 OR EXISTS
(SELECT 1 FROM room_voice_sessions s WHERE s.room_id=v.room_id AND s.active_slot=1)
OR EXISTS(SELECT 1 FROM room_screen_shares x WHERE x.room_id=v.room_id AND x.state<>'ended');
-- name: AdvanceVoiceEpoch :exec
UPDATE room_voice_state SET epoch=epoch+1 WHERE room_id=?;
-- name: MarkVoiceRoomReady :exec
UPDATE room_voice_state SET ready_epoch=epoch WHERE room_id=? AND epoch=?;
-- name: MarkVoiceRoomNotReady :exec
UPDATE room_voice_state SET ready_epoch=0 WHERE room_id=? AND epoch=? AND ready_epoch=epoch;
-- name: ConfirmClosedEpoch :exec
UPDATE room_voice_state SET closed_epoch=sqlc.arg(retired) WHERE room_id=? AND closed_epoch=sqlc.arg(previous);
-- name: ResetVoiceObservations :exec
UPDATE room_voice_sessions SET connected=false,applied=false,speaking=false,camera_on=false,camera_track_sid=NULL,screen_sharing=false,screen_track_sid=NULL,last_seen_ms=? WHERE room_id=? AND active_slot=1;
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
UPDATE room_voice_sessions SET active_slot=NULL,connected=false,applied=false,speaking=false,camera_on=false,camera_track_sid=NULL,screen_sharing=false,screen_track_sid=NULL WHERE id=?;
-- name: CancelVoiceRequest :exec
UPDATE capability_requests SET state='cancelled' WHERE room_id=? AND user_id=? AND capability IN ('publish_audio','publish_video','publish_screen') AND state='pending';
-- name: SetVoiceDesired :exec
UPDATE room_voice_sessions SET desired=? WHERE id=?;
-- name: ObserveVoice :exec
UPDATE room_voice_sessions SET connected=?,applied=?,speaking=?,camera_on=?,camera_track_sid=?,screen_sharing=?,screen_track_sid=?,last_seen_ms=? WHERE id=? AND active_slot=1;
-- name: EligibleVoiceDevice :one
SELECT m.membership_version FROM room_members m JOIN users u ON u.id=m.user_id
JOIN account_sessions d ON d.user_id=u.id AND d.auth_version=u.auth_version
JOIN sessions s ON s.token=d.token_hash
WHERE m.room_id=? AND m.user_id=? AND d.id=? AND m.status='active' AND u.status='active' AND s.expiry>?;
-- name: ScreenShare :one
SELECT * FROM room_screen_shares WHERE room_id=?;
-- name: SaveScreenShare :exec
INSERT INTO room_screen_shares(room_id,share_id,sharer_user_id,sharer_session_id,revision,state,track_sid,started_at_ms,updated_at_ms,end_reason)
VALUES(?,?,?,?,?,?,?,?,?,'')
ON DUPLICATE KEY UPDATE share_id=VALUES(share_id),sharer_user_id=VALUES(sharer_user_id),sharer_session_id=VALUES(sharer_session_id),
revision=VALUES(revision),state=VALUES(state),track_sid=VALUES(track_sid),started_at_ms=VALUES(started_at_ms),
updated_at_ms=VALUES(updated_at_ms),end_reason='';
-- name: UpdateScreenShare :exec
UPDATE room_screen_shares SET revision=?,state=?,track_sid=?,updated_at_ms=?,end_reason=? WHERE room_id=? AND share_id=?;
-- name: TransitionScreenShare :execrows
UPDATE room_screen_shares SET state=?,track_sid=?,revision=revision+1,updated_at_ms=?,end_reason=?
WHERE room_id=? AND share_id=? AND revision=?;
-- name: EndScreenShareForUser :execrows
UPDATE room_screen_shares SET state='ended',revision=revision+1,updated_at_ms=?,end_reason=?
WHERE room_id=? AND sharer_user_id=? AND state<>'ended';
-- name: EndScreenShareForSession :execrows
UPDATE room_screen_shares SET state='ended',revision=revision+1,updated_at_ms=?,end_reason=?
WHERE room_id=? AND sharer_session_id=? AND state<>'ended';
-- name: EndScreenShareForRoom :execrows
UPDATE room_screen_shares SET state='ended',revision=revision+1,updated_at_ms=?,end_reason=?
WHERE room_id=? AND state<>'ended';
