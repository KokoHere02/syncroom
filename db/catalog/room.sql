-- name: AssetRooms :many
SELECT r.id,r.name FROM media_room_grants g JOIN rooms r ON r.id=g.room_id WHERE g.asset_id=? ORDER BY r.name,r.id;

-- name: FindGrantRoom :one
SELECT r.id,r.name FROM rooms r JOIN media_versions v ON v.playback_resource_id=r.playback_resource_id JOIN media_assets a ON a.id=v.asset_id
WHERE r.id=? AND r.status='active' AND a.id=? AND a.owner_id=? AND a.peer_room_id IS NULL AND a.deleted_at_ms IS NULL;

-- name: ClearRoomGrants :exec
DELETE FROM media_room_grants WHERE asset_id=?;
-- name: GrantRoom :execrows
INSERT INTO media_room_grants(asset_id,room_id,granted_by_user_id,granted_at_ms)
SELECT v.asset_id,r.id,sqlc.arg(actor),sqlc.arg(now_ms) FROM rooms r JOIN media_versions v ON v.playback_resource_id=r.playback_resource_id
WHERE r.id=sqlc.arg(room_id) AND v.asset_id=sqlc.arg(asset_id) AND r.status='active';
-- name: RevokeRoom :execrows
DELETE FROM media_room_grants WHERE asset_id=? AND room_id=?;
-- name: RecordRoomGrant :exec
INSERT INTO media_events(asset_id,version_id,actor_id,action,target_room_id,created_at_ms) VALUES (?,?,?,?,?,?);
-- name: RoomPlaybackKey :one
SELECT v.object_key FROM rooms r JOIN room_members m ON m.room_id=r.id AND m.user_id=sqlc.arg(viewer) AND m.status='active'
JOIN media_versions v ON v.playback_resource_id=sqlc.arg(resource_id) JOIN media_assets a ON a.id=v.asset_id
LEFT JOIN media_user_grants ug ON ug.asset_id=a.id AND ug.user_id=sqlc.arg(viewer)
LEFT JOIN media_room_grants rg ON rg.asset_id=a.id AND rg.room_id=r.id
WHERE r.id=sqlc.arg(room_id) AND (v.playback_resource_id=r.playback_resource_id OR ((r.status='ended' OR sqlc.arg(personal)=1) AND EXISTS (SELECT 1 FROM room_media_history h WHERE h.room_id=r.id AND h.playback_resource_id=v.playback_resource_id)))
AND v.blocked=0 AND v.lifecycle IN ('active','history') AND v.status='ready' AND a.peer_room_id IS NULL AND a.deleted_at_ms IS NULL AND a.playback_blocked=0
AND ((a.publication_status='published' AND (v.lifecycle='active' OR v.was_public)) OR a.owner_id=sqlc.arg(viewer) OR ug.user_id IS NOT NULL OR rg.room_id IS NOT NULL);
