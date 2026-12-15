-- name: PlatformLimits :one
SELECT room_capacity,owner_rooms,invite_hours FROM platform_rules WHERE id=1 FOR SHARE;

-- name: LockOwner :one
SELECT id FROM users WHERE id=? AND status='active' FOR UPDATE;
-- name: ActiveOwned :one
SELECT COUNT(*) FROM rooms WHERE owner_id=? AND status='active';
-- name: LockRoom :one
SELECT * FROM rooms WHERE id=? FOR UPDATE;
-- name: GetRoom :one
SELECT * FROM rooms WHERE id=?;
-- name: MemberState :one
SELECT status FROM room_members WHERE room_id=? AND user_id=?;
-- name: Members :many
SELECT m.user_id,u.nickname,m.membership_version FROM room_members m JOIN users u ON u.id=m.user_id
WHERE m.room_id=? AND m.status='active' ORDER BY m.joined_at_ms,m.user_id;
-- name: MemberCount :one
SELECT COUNT(*) FROM room_members WHERE room_id=? AND status='active';
-- name: NewMember :exec
INSERT INTO room_members(room_id,user_id,status,joined_at_ms,status_changed_at_ms) VALUES (?,?,'active',?,?)
ON DUPLICATE KEY UPDATE membership_version=membership_version+1,status='active',joined_at_ms=VALUES(joined_at_ms),status_changed_at_ms=VALUES(status_changed_at_ms);
-- name: NewRoom :exec
INSERT INTO rooms(id,creator_id,owner_id,media_version_id,name,description,capacity,join_policy,status,settings_version,last_seq,created_at_ms,updated_at_ms)
VALUES (?,?,?,?,?,?,?,?,'active',1,1,?,?);
-- name: UpdateSettings :exec
UPDATE rooms SET name=?,description=?,capacity=?,join_policy=?,settings_version=settings_version+1 WHERE id=?;
-- name: EndRoom :exec
UPDATE rooms SET status='ended',ended_by_user_id=?,ended_at_ms=? WHERE id=?;
-- name: AdvanceRoom :exec
UPDATE rooms SET last_seq=?,updated_at_ms=? WHERE id=?;
-- name: MyRooms :many
SELECT r.id,r.name,r.status,r.owner_id,r.creator_id,r.updated_at_ms,r.ended_at_ms,
 (SELECT COUNT(*) FROM room_members m WHERE m.room_id=r.id AND m.status='active') AS member_count
FROM rooms r JOIN room_members me ON r.id=me.room_id AND me.user_id=sqlc.arg(viewer) AND me.status='active'
WHERE (sqlc.arg(scope)='all' OR (sqlc.arg(scope)='created' AND r.creator_id=sqlc.arg(viewer)) OR (sqlc.arg(scope)='joined' AND r.creator_id<>sqlc.arg(viewer)))
AND (sqlc.arg(asset_filter)='' OR EXISTS (
  SELECT 1 FROM room_media_history h JOIN media_versions v ON v.id=h.media_version_id
  WHERE h.room_id=r.id AND v.asset_id=sqlc.arg(asset_filter)
))
AND (r.updated_at_ms < sqlc.arg(before_ms) OR (r.updated_at_ms=sqlc.arg(before_ms) AND r.id<sqlc.arg(before_id)))
ORDER BY r.updated_at_ms DESC,r.id DESC LIMIT 31;
-- name: Watchable :one
SELECT a.title,v.duration_ms,v.object_key,v.size_bytes,v.file_sha256,COALESCE(a.peer_room_id,'') AS peer_room,a.id AS asset_id,a.owner_id,a.revision,a.publication_status,
       COALESCE(rg.room_id,'') AS granted_room FROM media_versions v JOIN media_assets a ON a.id=v.asset_id
LEFT JOIN media_user_grants ug ON ug.asset_id=a.id AND ug.user_id=sqlc.arg(viewer)
LEFT JOIN media_room_grants rg ON rg.asset_id=a.id AND rg.room_id=sqlc.arg(room_id)
WHERE v.id=sqlc.arg(version_id) AND v.status='ready' AND v.blocked=0 AND v.lifecycle IN ('active','history') AND (sqlc.arg(room_id)<>'' OR v.lifecycle='active') AND a.deleted_at_ms IS NULL AND a.playback_blocked=0
AND ((a.peer_room_id IS NULL AND ((a.publication_status='published' AND (v.lifecycle='active' OR v.was_public)) OR a.owner_id=sqlc.arg(viewer)
 OR ug.user_id IS NOT NULL OR rg.room_id IS NOT NULL))
 OR (a.peer_room_id IS NOT NULL AND EXISTS (SELECT 1 FROM rooms pr WHERE pr.id=sqlc.arg(room_id) AND pr.id=a.peer_room_id AND pr.status='active' AND pr.media_version_id=v.id)));
-- name: LockAssetForVersion :one
SELECT a.id FROM media_assets a JOIN media_versions v ON v.asset_id=a.id WHERE v.id=? FOR SHARE;
-- name: InviteByHash :one
SELECT * FROM room_invites WHERE token_hash=?;
-- name: CurrentInvite :one
SELECT * FROM room_invites WHERE room_id=? ORDER BY created_at_ms DESC,invite_id DESC LIMIT 1;
-- name: NewInvite :exec
INSERT INTO room_invites(invite_id,room_id,created_by_user_id,token_hash,key_version,created_at_ms,expires_at_ms,max_uses) VALUES (?,?,?,?,1,?,?,?);
-- name: UseInvite :exec
UPDATE room_invites SET used_count=used_count+1 WHERE invite_id=?;
-- name: RevokeInvite :exec
UPDATE room_invites SET revoked_at_ms=? WHERE invite_id=?;
-- name: WriteEvent :exec
INSERT INTO room_events(room_id,seq,event_type,actor_id,payload,created_at_ms) VALUES (?,?,?,?,?,?);

-- name: EventsAfter :many
SELECT seq,event_type,payload FROM room_events WHERE room_id=? AND seq>sqlc.arg(after_seq) AND seq<=sqlc.arg(through_seq) ORDER BY seq LIMIT 128;

-- name: RoomsUsingAsset :many
SELECT r.id FROM rooms r JOIN media_versions v ON v.id=r.media_version_id WHERE v.asset_id=? AND r.status='active';
-- name: CreationReceipt :one
SELECT * FROM room_create_receipts WHERE actor_id=? AND command_id=?;
-- name: SaveCreation :exec
INSERT INTO room_create_receipts(actor_id,command_id,request_hash,room_id,seq,settings_version,created_at_ms) VALUES (?,?,?,?,1,1,?);
-- name: Receipt :one
SELECT request_hash,result FROM command_receipts WHERE room_id=? AND actor_id=? AND command_id=?;
-- name: SaveReceipt :exec
INSERT INTO command_receipts(room_id,actor_id,command_id,command_type,request_hash,seq,result,created_at_ms) VALUES (?,?,?,?,?,?,?,?);

-- name: UpdateInviteRules :exec
UPDATE rooms SET invite_valid_hours=?, invite_max_uses=? WHERE id=?;

-- name: SetPlayback :exec
UPDATE rooms SET media_version_id=?,media_epoch=?,playing=?,position_ms=?,anchor_server_ms=?,playback_rate=?,playback_version=playback_version+1 WHERE id=?;
-- name: MediaDuration :one
SELECT duration_ms FROM media_versions WHERE id=?;
-- name: MissingViewers :one
SELECT COUNT(*) FROM room_members m WHERE m.room_id=sqlc.arg(room_id) AND m.status='active' AND m.user_id<>sqlc.arg(owner_id)
AND NOT EXISTS(SELECT 1 FROM media_user_grants g WHERE g.user_id=m.user_id AND g.asset_id=sqlc.arg(asset_id));
-- name: ShareNextAsset :exec
INSERT INTO media_room_grants(asset_id,room_id,granted_by_user_id,granted_at_ms) VALUES (?,?,?,?);
-- name: MarkAssetGrant :exec
UPDATE media_assets SET revision=revision+1 WHERE id=?;
-- name: AuditShare :exec
INSERT INTO media_events(asset_id,version_id,actor_id,action,target_room_id,created_at_ms) VALUES (?,?,?,'grant_room',?,?);

-- name: LockSwitchAsset :one
SELECT a.id FROM media_assets a JOIN media_versions v ON v.asset_id=a.id WHERE v.id=? AND v.lifecycle='active' AND v.blocked=0 FOR UPDATE;
