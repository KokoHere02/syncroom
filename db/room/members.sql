-- name: Membership :one
SELECT status,membership_version FROM room_members WHERE room_id=? AND user_id=?;
-- name: SetMemberState :exec
UPDATE room_members SET status=?,status_changed_at_ms=? WHERE room_id=? AND user_id=?;
-- name: TransferRoom :exec
UPDATE rooms SET owner_id=? WHERE id=?;
-- name: BannedMembers :many
SELECT m.user_id,u.nickname,m.membership_version FROM room_members m JOIN users u ON u.id=m.user_id WHERE m.room_id=? AND m.status='banned' ORDER BY u.nickname,m.user_id;
-- name: RoomCapabilities :many
SELECT * FROM member_capabilities WHERE room_id=? ORDER BY user_id, capability;
-- name: UserCapabilities :many
SELECT * FROM member_capabilities WHERE room_id=? AND user_id=? ORDER BY capability;
-- name: SetGrant :exec
INSERT INTO member_capabilities(room_id,user_id,capability,granted_by,grant_seq,granted_at_ms,expires_at_ms)
VALUES (?,?,?,?,?,?,?) ON DUPLICATE KEY UPDATE granted_by=VALUES(granted_by),grant_seq=VALUES(grant_seq),granted_at_ms=VALUES(granted_at_ms),expires_at_ms=VALUES(expires_at_ms);
-- name: DeleteGrant :exec
DELETE FROM member_capabilities WHERE room_id=? AND user_id=? AND capability=?;
-- name: ClearGrants :exec
DELETE FROM member_capabilities WHERE room_id=? AND user_id=?;
-- name: DueRooms :many
SELECT DISTINCT c.room_id FROM member_capabilities c JOIN rooms r ON r.id=c.room_id WHERE c.expires_at_ms<=? AND r.status='active' ORDER BY c.room_id LIMIT 128;
-- name: DueGrants :many
SELECT * FROM member_capabilities WHERE room_id=? AND expires_at_ms<=? ORDER BY expires_at_ms,user_id,capability;
-- name: LogPermission :exec
INSERT INTO room_permission_changes(room_id,seq,target_user_id,action,capability,before_value,after_value,effective_at_ms) VALUES (?,?,?,?,?,?,?,?);
-- name: PermissionHistory :many
SELECT p.*, e.created_at_ms,COALESCE(e.actor_id,'') AS actor,COALESCE(a.nickname,'系统') AS actor_name,t.nickname AS target_name
FROM room_permission_changes p JOIN room_events e ON e.room_id=p.room_id AND e.seq=p.seq
JOIN rooms r ON r.id=p.room_id AND r.owner_id=sqlc.arg(viewer)
LEFT JOIN users a ON a.id=e.actor_id JOIN users t ON t.id=p.target_user_id
WHERE p.room_id=sqlc.arg(room_id) AND p.seq<sqlc.arg(before_seq) ORDER BY p.seq DESC LIMIT 31;
-- name: OwnExitReceipt :one
SELECT result FROM command_receipts WHERE command_receipts.room_id=? AND command_receipts.actor_id=? AND command_receipts.command_id=? AND (command_type IN ('room.end','member.leave','room.owner.transfer') OR (command_type IN ('playback.play','playback.pause','playback.seek','playback.rate','room.media.change','annotation.create','annotation.update','annotation.delete','annotation.undo','annotation.redo','capability.request.create','capability.request.cancel','capability.request.decide','member.chat.mute','member.chat.unmute','chat.question.set_status','screen_share.start','screen_share.stop') AND EXISTS (SELECT 1 FROM room_members m WHERE m.room_id=command_receipts.room_id AND m.user_id=command_receipts.actor_id AND m.status='active')));
