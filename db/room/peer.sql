-- name: CreatePeerResource :exec
INSERT INTO playback_resources(
  id,kind,title,description,cover_url,duration_ms,status,visibility,rights_status,
  license_code,license_url,attribution,source_page_url,revision,created_by_user_id,created_at_ms,updated_at_ms
) VALUES (?, 'peer', ?, '', '', ?, 'ready', 'unlisted', 'own', '', '', '', '', 1, ?, ?, ?);

-- name: CreatePeerAsset :exec
INSERT INTO media_assets(id,owner_id,peer_room_id,title,description,created_at_ms) VALUES (?,?,?,?, '',?);

-- name: CreatePeerVersion :exec
INSERT INTO media_versions(id,playback_resource_id,asset_id,object_key,status,file_sha256,size_bytes,duration_ms,updated_at_ms)
VALUES (?,?,?,?,'ready',?,?,?,?);

-- name: PlayingPeerRooms :many
SELECT r.id,r.owner_id,r.playback_resource_id,r.media_epoch FROM rooms r JOIN media_versions v ON v.playback_resource_id=r.playback_resource_id
JOIN media_assets a ON a.id=v.asset_id WHERE r.status='active' AND r.playing AND a.peer_room_id=r.id;
