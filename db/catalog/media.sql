-- name: CreateAsset :exec
INSERT INTO media_assets (id, owner_id, title, description, category, tags, created_at_ms) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: CreateVersion :exec
INSERT INTO media_versions (id, playback_resource_id, asset_id, object_key, status, upload_id, file_sha256, expected_size_bytes, updated_at_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: CreateUploadResource :exec
INSERT INTO playback_resources(
  id,kind,title,description,cover_url,duration_ms,status,visibility,rights_status,
  license_code,license_url,attribution,source_page_url,revision,created_by_user_id,created_at_ms,updated_at_ms
) VALUES (?, 'upload', ?, ?, '', 0, 'draft', 'unlisted', 'own', '', '', '', '', 1, ?, ?, ?);

-- name: CreateUploadSource :exec
INSERT INTO playback_sources(
  id,resource_id,provider,delivery,locator_type,locator,locator_hash,variant_label,
  width,height,bitrate_kbps,duration_ms,status,priority,created_at_ms,updated_at_ms
) VALUES (?, ?, 'cos', 'mp4', 'object_key', ?, ?, 'default', 0, 0, 0, 0, 'candidate', 100, ?, ?);

-- name: ReadyUploadSource :exec
UPDATE playback_sources SET status='ready',duration_ms=?,last_probe_at_ms=?,last_ok_at_ms=?,last_error_code='',updated_at_ms=?
WHERE resource_id=? AND provider='cos';

-- name: FailUploadSource :exec
UPDATE playback_sources SET status='unavailable',last_probe_at_ms=?,last_error_code=?,updated_at_ms=?
WHERE resource_id=? AND provider='cos';

-- name: OwnedVersion :one
SELECT v.* FROM media_versions v JOIN media_assets a ON a.id = v.asset_id WHERE (v.storage_state='allocated' OR v.status='failed') AND v.id = ? AND a.owner_id = ? AND peer_room_id IS NULL AND deleted_at_ms IS NULL;

-- name: OwnedAsset :one
SELECT * FROM media_assets WHERE id = ? AND owner_id = ? AND peer_room_id IS NULL AND deleted_at_ms IS NULL;

-- name: ListVideos :many
SELECT a.id, a.title, a.description, a.category, a.cover_object_key, a.tags, a.publication_status, a.playback_blocked, a.revision,
       (SELECT COUNT(*) FROM media_user_grants g WHERE g.asset_id = a.id) AS grant_count,
       v.id AS version_id, v.playback_resource_id,
       v.status, v.size_bytes, v.expected_size_bytes, v.duration_ms, v.error_code, v.file_sha256
FROM media_assets a JOIN media_versions v ON v.asset_id = a.id
WHERE v.lifecycle='active' AND a.peer_room_id IS NULL AND a.deleted_at_ms IS NULL AND a.owner_id = ? AND (sqlc.arg(ready_only) = 0 OR v.status = 'ready')
ORDER BY a.created_at_ms DESC, a.id DESC;

-- name: EditAsset :exec
UPDATE media_assets SET title = ?, description = ?, category = ?, tags = ? WHERE id = ? AND owner_id = ? AND peer_room_id IS NULL AND deleted_at_ms IS NULL;

-- name: SetCover :exec
UPDATE media_assets SET cover_object_key = ? WHERE id = ? AND owner_id = ? AND peer_room_id IS NULL AND deleted_at_ms IS NULL;

-- name: RestartUpload :exec
UPDATE media_versions SET upload_id = ?, updated_at_ms = ? WHERE id = ? AND status = 'uploading';

-- name: SetProcessing :exec
UPDATE media_versions SET status = 'processing', updated_at_ms = ? WHERE id = ? AND status IN ('uploading', 'processing');

-- name: SetReady :exec
UPDATE media_versions SET status = 'ready', upload_id = '', duration_ms = ?, size_bytes = ?, updated_at_ms = ? WHERE id = ?;

-- name: SetFailed :exec
UPDATE media_versions SET status = 'failed', storage_state=IF(expected_size_bytes>0,'cleanup','released'),failed_at_ms=COALESCE(failed_at_ms,CAST(sqlc.arg(updated_at_ms) AS SIGNED)), error_code = ?, updated_at_ms = sqlc.arg(updated_at_ms) WHERE id = ?;

-- name: SampleVersion :one
SELECT v.id FROM media_versions v JOIN media_assets a ON a.id = v.asset_id WHERE v.object_key = ? AND a.owner_id = ? AND peer_room_id IS NULL AND deleted_at_ms IS NULL;

-- name: ResumeUploading :exec
UPDATE media_versions SET status = 'uploading', updated_at_ms = ? WHERE id = ? AND status = 'processing';

-- name: PendingChecks :many
SELECT v.id, a.owner_id FROM media_versions v JOIN media_assets a ON a.id = v.asset_id
WHERE a.peer_room_id IS NULL AND a.deleted_at_ms IS NULL AND v.storage_state='allocated' AND v.status = 'processing' AND v.updated_at_ms < ? ORDER BY v.updated_at_ms LIMIT 10;

-- name: MissingDurations :many
SELECT v.id,v.playback_resource_id,v.object_key FROM media_versions v JOIN media_assets a ON a.id=v.asset_id
WHERE v.id>? AND v.status='ready' AND v.duration_ms=0 AND a.deleted_at_ms IS NULL ORDER BY v.id LIMIT 8;
-- name: FillDuration :exec
UPDATE media_versions SET duration_ms=? WHERE id=? AND duration_ms=0 AND status='ready';

-- name: FinishUploadResource :exec
UPDATE playback_resources SET status='ready',duration_ms=?,revision=revision+1,updated_at_ms=?
WHERE id=? AND kind='upload';

-- name: FailUploadResource :exec
UPDATE playback_resources SET status='unavailable',revision=revision+1,updated_at_ms=?
WHERE id=? AND kind='upload';

-- name: FillResourceDuration :exec
UPDATE playback_resources SET duration_ms=?,revision=revision+1,updated_at_ms=?
WHERE id=? AND kind='upload' AND duration_ms=0;

-- name: SyncUploadResource :exec
UPDATE playback_resources r JOIN media_versions v ON v.playback_resource_id=r.id
SET r.title=?,r.description=?,r.revision=r.revision+1,r.updated_at_ms=?
WHERE v.asset_id=? AND v.lifecycle='active';
