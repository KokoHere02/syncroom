-- name: LockQuotaOwner :one
SELECT id FROM users WHERE id=? FOR UPDATE;
-- name: RecordRoomMedia :exec
INSERT INTO room_media_history(room_id,media_epoch,playback_resource_id,first_seq) VALUES (?,?,?,?);
-- name: MediaSegment :one
SELECT playback_resource_id FROM room_media_history WHERE room_id=? AND media_epoch=?;
-- name: RoomUsedVersion :one
SELECT EXISTS(SELECT 1 FROM room_media_history WHERE room_id=? AND playback_resource_id=?) AS used;
-- name: RoomSegments :many
SELECT media_epoch, playback_resource_id FROM room_media_history WHERE room_id=? ORDER BY media_epoch;
-- name: IsActiveAdmin :one
SELECT id FROM users WHERE id=? AND status='active' AND role='admin' FOR SHARE;
-- name: AddForceEnd :exec
INSERT INTO room_force_ends(room_id,actor_id,command_id,reason,ended_at_ms,final_seq) VALUES (?,?,?,?,?,?);
-- name: AdminRooms :many
SELECT r.id,r.name,r.status,r.owner_id,u.nickname,r.created_at_ms,COALESCE(r.ended_at_ms,0) AS ended,
 COALESCE(f.reason,'') reason,COALESCE(f.actor_id,'') ended_by,
 COALESCE(op.nickname,'') operator_name,r.capacity,r.join_policy,r.playback_resource_id,COALESCE(a.title,pr.title,'') media_title,
 (SELECT COUNT(*) FROM room_members m WHERE m.room_id=r.id AND m.status='active') member_count
FROM rooms r JOIN users u ON u.id=r.owner_id LEFT JOIN room_force_ends f ON f.room_id=r.id
LEFT JOIN users op ON op.id=f.actor_id
LEFT JOIN playback_resources pr ON pr.id=r.playback_resource_id
LEFT JOIN media_versions v ON v.playback_resource_id=r.playback_resource_id LEFT JOIN media_assets a ON a.id=v.asset_id
WHERE (sqlc.arg(state)='' OR r.status=sqlc.arg(state)) AND (LOCATE(sqlc.arg(term),r.name)>0 OR r.id=sqlc.arg(room_id))
AND r.id>sqlc.arg(cursor_id) ORDER BY r.id LIMIT 31;
-- name: WasForced :one
SELECT EXISTS(SELECT 1 FROM room_force_ends WHERE room_id=?) AS forced;
-- name: GetNote :one
SELECT * FROM notes WHERE user_id=? AND id=?;
-- name: RoomNoteCount :one
SELECT COUNT(*) FROM notes WHERE user_id=? AND room_id=?;
-- name: ListNotes :many
SELECT * FROM notes WHERE user_id=sqlc.arg(viewer)
AND (sqlc.arg(room_filter)='' OR room_id=sqlc.arg(room_filter))
AND (sqlc.arg(asset_filter)='' OR asset_id=sqlc.arg(asset_filter))
AND (sqlc.arg(version_filter)='' OR playback_resource_id=sqlc.arg(version_filter))
AND (sqlc.arg(term)='' OR LOCATE(sqlc.arg(term),title)>0 OR LOCATE(sqlc.arg(term),body)>0)
AND (updated_at_ms<sqlc.arg(before_ms) OR (updated_at_ms=sqlc.arg(before_ms) AND id<sqlc.arg(before_id)))
ORDER BY updated_at_ms DESC,id DESC LIMIT 31;
-- name: NoteRoomOptions :many
SELECT n.room_id,n.room_name AS label FROM notes n WHERE n.user_id=? AND n.room_id<>'' AND NOT EXISTS (SELECT 1 FROM notes later WHERE later.user_id=n.user_id AND later.room_id=n.room_id AND later.id>n.id) ORDER BY label,n.room_id;
-- name: NoteAssetOptions :many
SELECT n.asset_id,n.media_title AS label FROM notes n WHERE n.user_id=? AND n.asset_id<>'' AND NOT EXISTS (SELECT 1 FROM notes later WHERE later.user_id=n.user_id AND later.asset_id=n.asset_id AND later.id>n.id) ORDER BY label,n.asset_id;
-- name: CreateNote :exec
INSERT INTO notes(user_id,id,title,body,room_id,room_name,asset_id,playback_resource_id,media_title,media_epoch,position_ms,annotation_id,revision,created_at_ms,updated_at_ms) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,1,?,?);
-- name: EditNote :execrows
UPDATE notes SET title=?,body=?,revision=revision+1,updated_at_ms=? WHERE user_id=? AND id=? AND revision=?;
-- name: SetNoteFrame :exec
UPDATE notes SET frame_jpeg=? WHERE user_id=? AND id=?;
-- name: SetNoteBinding :exec
UPDATE notes SET room_id=?,room_name=?,asset_id=?,playback_resource_id=?,media_title=?,media_epoch=?,position_ms=?,annotation_id=? WHERE user_id=? AND id=?;
-- name: DeleteNote :execrows
DELETE FROM notes WHERE user_id=? AND id=? AND revision=?;
-- name: NoteReceipt :one
SELECT request_hash,revision,updated_at_ms FROM note_write_receipts WHERE user_id=? AND operation_id=?;
-- name: SaveNoteReceipt :exec
INSERT INTO note_write_receipts(user_id,operation_id,request_hash,revision,updated_at_ms) VALUES (?,?,?,?,?);
