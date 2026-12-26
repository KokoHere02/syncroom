-- name: BrowseCatalog :many
SELECT a.id, a.owner_id, a.title, a.description, a.curated,a.catalog_category,a.catalog_tags,a.category,a.tags,v.blocked version_blocked, a.publication_status,
       a.cover_object_key, a.revision, a.playback_blocked, v.id AS version_id, v.playback_resource_id,
       v.object_key, v.status, v.duration_ms, v.size_bytes, a.created_at_ms, u.nickname AS provider,
       CASE WHEN a.owner_id = sqlc.arg(viewer) OR sqlc.arg(moderation) = 1 THEN a.rights_source ELSE '' END AS rights_source
FROM media_assets a
JOIN media_versions v ON v.asset_id = a.id
JOIN users u ON u.id = a.owner_id
LEFT JOIN media_user_grants g ON g.asset_id = a.id AND g.user_id = sqlc.arg(viewer)
WHERE a.peer_room_id IS NULL AND a.deleted_at_ms IS NULL
  AND ((sqlc.arg(version_filter)='' AND IF(sqlc.arg(scope)='failed', v.status='failed' AND v.lifecycle<>'cancelled', v.lifecycle='active'))
       OR (sqlc.arg(version_filter)<>'' AND (v.lifecycle IN ('active','history') OR (v.lifecycle IN ('candidate','pending','rejected') AND (a.owner_id=sqlc.arg(viewer) OR (sqlc.arg(moderation)=1 AND (v.lifecycle='pending' OR (v.status='failed' AND v.lifecycle<>'cancelled'))))))))
  AND (v.blocked=0 OR (sqlc.arg(version_filter)='' AND (sqlc.arg(moderation)=1 OR a.owner_id=sqlc.arg(viewer))))
  AND (sqlc.arg(asset_filter) = '' OR a.id = sqlc.arg(asset_filter))
  AND (sqlc.arg(version_filter) = '' OR v.id = sqlc.arg(version_filter))
  AND ((sqlc.arg(moderation) = 1 AND ((v.lifecycle='pending' AND a.publication_status='published') OR (v.lifecycle='active' AND a.publication_status IN ('pending','published','offline','rejected'))
         OR EXISTS (SELECT 1 FROM media_versions failed WHERE failed.asset_id=a.id AND failed.status='failed' AND failed.lifecycle<>'cancelled')))
       OR (sqlc.arg(moderation) = 0 AND (
          (a.owner_id = sqlc.arg(viewer) AND (v.status = 'ready' OR sqlc.arg(single_item) = 1))
          OR (v.status = 'ready' AND a.playback_blocked = 0 AND ((a.publication_status = 'published' AND (v.lifecycle='active' OR v.was_public=1)) OR (v.lifecycle IN ('active','history') AND g.user_id IS NOT NULL)
            OR (v.lifecycle IN ('active','history') AND EXISTS (SELECT 1 FROM media_room_grants rg JOIN rooms r ON r.id=rg.room_id
                       WHERE rg.asset_id=a.id AND r.id=sqlc.arg(picker_room) AND r.owner_id=sqlc.arg(viewer) AND r.status='active')))))))
  AND (sqlc.arg(scope) = 'all'
       OR (sqlc.arg(scope) = 'public' AND a.publication_status = 'published')
       OR (sqlc.arg(scope) = 'private' AND a.publication_status <> 'published')
       OR (sqlc.arg(scope) = 'failed' AND v.status = 'failed' AND v.lifecycle <> 'cancelled')
       OR (sqlc.arg(moderation) = 1 AND a.publication_status = sqlc.arg(scope)))
  AND (LOCATE(LOWER(sqlc.arg(keyword)),LOWER(a.title)) > 0
       OR LOCATE(LOWER(sqlc.arg(keyword)),LOWER(IF(a.curated,a.catalog_tags,a.tags))) > 0
       OR LOCATE(LOWER(sqlc.arg(keyword)),LOWER(u.nickname))>0 OR LOCATE(LOWER(sqlc.arg(keyword)),LOWER(IF(a.curated,a.catalog_category,a.category))) > 0)
  AND (sqlc.arg(category_filter) = '' OR LOWER(IF(a.curated,a.catalog_category,a.category)) = LOWER(sqlc.arg(category_filter)))
ORDER BY a.created_at_ms DESC, a.id DESC
LIMIT ? OFFSET ?;

-- name: LockMedia :one
SELECT a.id, a.owner_id, a.publication_status, a.playback_blocked, a.revision, v.id AS version_id, v.status
FROM media_assets a JOIN media_versions v ON v.asset_id = a.id
WHERE a.id = ? AND v.lifecycle='active' AND a.peer_room_id IS NULL AND a.deleted_at_ms IS NULL FOR UPDATE;

-- name: UpdatePublication :exec
UPDATE media_assets SET publication_status = sqlc.arg(publication_status), published_version_id=IF(sqlc.arg(publication_status)='published',current_version_id,NULL), rights_source = CASE WHEN sqlc.arg(submitting) = 1 THEN sqlc.arg(source) ELSE rights_source END,
playback_blocked = ?, revision = revision + 1 WHERE id = ?;

-- name: MarkPublicVersion :exec
UPDATE media_versions SET was_public=1 WHERE id=?;

-- name: WithdrawVersionReview :exec
UPDATE media_versions SET lifecycle='candidate' WHERE asset_id=? AND lifecycle='pending';

-- name: DeleteAsset :exec
UPDATE media_assets SET deleted_at_ms = ?, revision = revision + 1 WHERE id = ?;

-- name: RecordMediaEvent :exec
INSERT INTO media_events (asset_id, version_id, actor_id, action, target_user_id, note, created_at_ms)
VALUES (?,?,?,?,?,?,?);

-- name: AssetEvents :many
SELECT e.id, e.action, e.note, e.created_at_ms, u.nickname AS actor FROM media_events e JOIN users u ON u.id = e.actor_id
WHERE e.asset_id = ? ORDER BY e.id DESC LIMIT 100;

-- name: FindRecipient :one
SELECT id, nickname FROM users WHERE status = 'active' AND
(id = sqlc.arg(identifier) OR username_normalized = LOWER(sqlc.arg(identifier)))
ORDER BY (id = sqlc.arg(identifier)) DESC LIMIT 1;

-- name: AssetGrants :many
SELECT u.id, u.nickname, g.granted_at_ms FROM media_user_grants g JOIN users u ON u.id = g.user_id
WHERE g.asset_id = ? ORDER BY g.granted_at_ms DESC, u.id;

-- name: GrantViewer :exec
INSERT INTO media_user_grants (asset_id, user_id, granted_at_ms) VALUES (?,?,?);

-- name: RevokeViewer :execrows
DELETE FROM media_user_grants WHERE asset_id = ? AND user_id = ?;

-- name: ClearGrants :exec
DELETE FROM media_user_grants WHERE asset_id = ?;

-- name: PublicationCounts :many
SELECT publication_status, COUNT(*) AS amount FROM media_assets
WHERE deleted_at_ms IS NULL AND publication_status <> 'private' GROUP BY publication_status;

-- name: SubmissionTrend :many
SELECT CAST(FLOOR((created_at_ms+28800000) / 86400000) AS SIGNED) AS day_number, COUNT(*) AS amount
FROM media_events WHERE action = 'submit' AND created_at_ms >= ?
GROUP BY day_number ORDER BY day_number;
