-- name: CreateResource :exec
INSERT INTO playback_resources(
  id,kind,title,description,cover_url,duration_ms,status,visibility,rights_status,
  license_code,license_url,attribution,source_page_url,revision,created_by_user_id,created_at_ms,updated_at_ms
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,1,?,?,?);

-- name: ListCMSSources :many
SELECT * FROM playback_cms_sources ORDER BY priority,id;

-- name: ListEnabledCMSSources :many
SELECT * FROM playback_cms_sources WHERE enabled=1 ORDER BY priority,id;

-- name: GetCMSSource :one
SELECT * FROM playback_cms_sources WHERE id=?;

-- name: ListCMSLearnedHosts :many
SELECT host FROM playback_cms_learned_hosts WHERE cms_source_id=? ORDER BY last_seen_at_ms DESC,host;

-- name: UpsertCMSLearnedHost :exec
INSERT INTO playback_cms_learned_hosts(cms_source_id,host,first_seen_at_ms,last_seen_at_ms)
VALUES (?,?,?,?)
ON DUPLICATE KEY UPDATE last_seen_at_ms=VALUES(last_seen_at_ms);

-- name: DeleteCMSLearnedHost :execrows
DELETE FROM playback_cms_learned_hosts WHERE cms_source_id=? AND host=?;

-- name: CreateCMSSource :exec
INSERT INTO playback_cms_sources(
  id,name,base_url,media_hosts,auto_learn_hosts,priority,enabled,health_status,created_at_ms,updated_at_ms
) VALUES (?,?,?,?,?,?,?,?,?,?);

-- name: UpdateCMSSource :execrows
UPDATE playback_cms_sources
SET name=?,base_url=?,media_hosts=?,auto_learn_hosts=?,priority=?,updated_at_ms=?
WHERE id=?;

-- name: SetCMSSourceEnabled :execrows
UPDATE playback_cms_sources SET enabled=?,updated_at_ms=? WHERE id=?;

-- name: UpdateCMSSourceHealth :exec
UPDATE playback_cms_sources
SET health_status=?,last_probe_at_ms=?,last_ok_at_ms=?,last_error_code=?,last_error_message=?,
    consecutive_failures=?,updated_at_ms=?
WHERE id=?;

-- name: ListDueCMSSources :many
SELECT * FROM playback_cms_sources
WHERE enabled=1 AND (
  (health_status IN ('unknown','healthy') AND last_probe_at_ms<=sqlc.arg(healthy_before_ms))
  OR (health_status='unavailable' AND last_probe_at_ms<=sqlc.arg(retry_before_ms))
)
ORDER BY priority,last_probe_at_ms,id LIMIT ?;

-- name: CreateCMSImport :exec
INSERT INTO playback_cms_imports(resource_id,cms_source_id,vod_id,episode_index,created_at_ms)
VALUES (?,?,?,?,?);

-- name: GetResourceCMSSource :one
SELECT s.id AS cms_source_id,s.name AS cms_source_name
FROM playback_cms_imports i
JOIN playback_cms_sources s ON s.id=i.cms_source_id
WHERE i.resource_id=?;

-- name: GetCMSDynamicResource :one
SELECT resource_id FROM playback_cms_dynamic WHERE entry_key=?;

-- name: CreateCMSDynamicResource :execrows
INSERT IGNORE INTO playback_cms_dynamic(
  entry_key,work_id,cms_source_id,vod_id,episode_index,line_name,
  resource_id,created_at_ms,updated_at_ms
) VALUES (?,?,?,?,?,?,?,?,?);

-- name: GetCMSConfirmation :one
SELECT * FROM playback_cms_confirmations WHERE user_id=? AND work_id=? AND cms_source_id=?;

-- name: UpsertCMSConfirmation :exec
INSERT INTO playback_cms_confirmations(
  user_id,work_id,cms_source_id,vod_id,created_at_ms,updated_at_ms
) VALUES (?,?,?,?,?,?)
ON DUPLICATE KEY UPDATE vod_id=VALUES(vod_id),updated_at_ms=VALUES(updated_at_ms);

-- name: DeleteCMSConfirmation :exec
DELETE FROM playback_cms_confirmations WHERE user_id=? AND work_id=? AND cms_source_id=?;

-- name: CreateSource :exec
INSERT INTO playback_sources(
  id,resource_id,provider,delivery,locator_type,locator,locator_hash,variant_label,
  width,height,bitrate_kbps,duration_ms,status,priority,created_at_ms,updated_at_ms
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?);

-- name: GetResource :one
SELECT * FROM playback_resources WHERE id=?;

-- name: LockResource :one
SELECT * FROM playback_resources WHERE id=? FOR UPDATE;

-- name: GetPublicResource :one
SELECT * FROM playback_resources WHERE id=? AND kind='external' AND visibility='public'
  AND status IN ('ready','degraded') AND rights_status='verified';

-- name: ListSources :many
SELECT * FROM playback_sources WHERE resource_id=? ORDER BY priority,id;

-- name: ListReadySources :many
SELECT * FROM playback_sources WHERE resource_id=? AND status IN ('ready','degraded') ORDER BY priority,id;

-- name: GetSource :one
SELECT * FROM playback_sources WHERE id=? AND resource_id=?;

-- name: SourceByHash :one
SELECT * FROM playback_sources WHERE resource_id=? AND locator_hash=?;

-- name: UpdateResource :execrows
UPDATE playback_resources
SET title=?,description=?,cover_url=?,visibility=?,rights_status=?,license_code=?,license_url=?,attribution=?,source_page_url=?,
    revision=revision+1,updated_at_ms=?
WHERE id=? AND revision=?;

-- name: UpdateSourceHealth :exec
UPDATE playback_sources
SET status=?,duration_ms=?,width=?,height=?,bitrate_kbps=?,last_probe_at_ms=?,last_ok_at_ms=?,last_error_code=?,
    consecutive_failures=?,unavailable_at_ms=?,updated_at_ms=?
WHERE id=? AND status<>'blocked';

-- name: UpdateBlockedSourceProbe :exec
UPDATE playback_sources
SET last_probe_at_ms=?,last_ok_at_ms=?,last_error_code=?,updated_at_ms=?
WHERE id=? AND status='blocked';

-- name: SetSourceBlocked :exec
UPDATE playback_sources SET status='blocked',unavailable_at_ms=0,updated_at_ms=? WHERE id=? AND resource_id=?;

-- name: SetSourceEnabled :exec
UPDATE playback_sources
SET status='candidate',consecutive_failures=0,unavailable_at_ms=0,updated_at_ms=?
WHERE id=? AND resource_id=? AND status='blocked';

-- name: UpdateSourcePriority :execrows
UPDATE playback_sources SET priority=?,updated_at_ms=? WHERE id=? AND resource_id=?;

-- name: UpdateResourceProbe :exec
UPDATE playback_resources SET status=?,duration_ms=?,revision=revision+1,updated_at_ms=? WHERE id=?;

-- name: SetResourceStatus :exec
UPDATE playback_resources SET status=?,revision=revision+1,updated_at_ms=? WHERE id=?;

-- name: ListPublicResources :many
SELECT r.*,COALESCE(s.provider,'') AS provider,COALESCE(s.delivery,'') AS delivery
FROM playback_resources r
LEFT JOIN playback_sources s ON s.id=(
  SELECT s2.id FROM playback_sources s2
  WHERE s2.resource_id=r.id AND s2.status IN ('ready','degraded')
  ORDER BY s2.priority,s2.id LIMIT 1
)
WHERE r.kind='external' AND r.visibility='public' AND r.status IN ('ready','degraded') AND r.rights_status='verified'
  AND (sqlc.arg(provider)='' OR s.provider=sqlc.arg(provider))
  AND (sqlc.arg(work_id)='' OR EXISTS(
    SELECT 1 FROM catalog_work_playback_resources w WHERE w.resource_id=r.id AND w.work_id=sqlc.arg(work_id)
  ))
  AND (sqlc.arg(episode_id)='' OR EXISTS(
    SELECT 1 FROM catalog_episode_playback_resources e WHERE e.resource_id=r.id AND e.episode_id=sqlc.arg(episode_id)
  ))
  AND (sqlc.arg(query)='' OR LOCATE(sqlc.arg(query),r.title)>0 OR LOCATE(sqlc.arg(query),r.description)>0)
  AND (sqlc.arg(before_ms)=0 OR r.updated_at_ms<sqlc.arg(before_ms) OR (r.updated_at_ms=sqlc.arg(before_ms) AND r.id<sqlc.arg(before_id)))
ORDER BY r.updated_at_ms DESC,r.id DESC LIMIT ?;

-- name: ListAdminResources :many
SELECT r.*,COALESCE(s.provider,'') AS provider,COALESCE(s.delivery,'') AS delivery,
  (SELECT COUNT(*) FROM playback_sources s3 WHERE s3.resource_id=r.id AND s3.status IN ('ready','degraded')) AS ready_sources,
  COALESCE(cs.id,'') AS cms_source_id,COALESCE(cs.name,'') AS cms_source_name
FROM playback_resources r
LEFT JOIN playback_sources s ON s.id=(
  SELECT s2.id FROM playback_sources s2
  WHERE s2.resource_id=r.id ORDER BY s2.priority,s2.id LIMIT 1
)
LEFT JOIN playback_cms_imports ci ON ci.resource_id=r.id
LEFT JOIN playback_cms_sources cs ON cs.id=ci.cms_source_id
WHERE (sqlc.arg(query)='' OR LOCATE(sqlc.arg(query),r.title)>0 OR LOCATE(sqlc.arg(query),r.attribution)>0)
  AND (sqlc.arg(status)='' OR r.status=sqlc.arg(status))
  AND (sqlc.arg(provider)='' OR EXISTS(
    SELECT 1 FROM playback_sources ps WHERE ps.resource_id=r.id AND ps.provider=sqlc.arg(provider)
  ))
  AND (sqlc.arg(before_ms)=0 OR r.updated_at_ms<sqlc.arg(before_ms) OR (r.updated_at_ms=sqlc.arg(before_ms) AND r.id<sqlc.arg(before_id)))
ORDER BY r.updated_at_ms DESC,r.id DESC LIMIT ?;

-- name: LinkCatalogWork :exec
INSERT INTO catalog_work_playback_resources(work_id,resource_id,is_primary,created_at_ms)
VALUES (?,?,?,?)
ON DUPLICATE KEY UPDATE is_primary=VALUES(is_primary);

-- name: ClearCatalogWorkPrimary :exec
UPDATE catalog_work_playback_resources SET is_primary=FALSE WHERE work_id=?;

-- name: UnlinkCatalogWork :exec
DELETE FROM catalog_work_playback_resources WHERE work_id=? AND resource_id=?;

-- name: LinkCatalogEpisode :exec
INSERT INTO catalog_episode_playback_resources(episode_id,resource_id,is_primary,created_at_ms)
VALUES (?,?,?,?)
ON DUPLICATE KEY UPDATE is_primary=VALUES(is_primary);

-- name: ClearCatalogEpisodePrimary :exec
UPDATE catalog_episode_playback_resources SET is_primary=FALSE WHERE episode_id=?;

-- name: UnlinkCatalogEpisode :exec
DELETE FROM catalog_episode_playback_resources WHERE episode_id=? AND resource_id=?;

-- name: ListAvailableResources :many
SELECT r.id,r.kind,r.title,r.description,r.cover_url,r.duration_ms,r.status,r.visibility,
  r.rights_status,r.license_code,r.license_url,r.attribution,r.source_page_url,r.revision,
  r.created_at_ms,r.updated_at_ms,
  COALESCE(ps.provider,'') AS provider,COALESCE(ps.delivery,'') AS delivery,
  COALESCE(v.id,'') AS version_id,COALESCE(a.id,'') AS asset_id,COALESCE(a.revision,0) AS asset_revision,
  COALESCE(a.publication_status,'') AS publication_status,COALESCE(a.cover_object_key,'') AS cover_object_key
FROM playback_resources r
LEFT JOIN media_versions v ON v.playback_resource_id=r.id
LEFT JOIN media_assets a ON a.id=v.asset_id
LEFT JOIN playback_sources ps ON ps.id=(
  SELECT s2.id FROM playback_sources s2
  WHERE s2.resource_id=r.id AND s2.status IN ('ready','degraded')
  ORDER BY s2.priority,s2.id LIMIT 1
)
LEFT JOIN media_user_grants ug ON ug.asset_id=a.id AND ug.user_id=sqlc.arg(viewer)
LEFT JOIN media_room_grants rg ON rg.asset_id=a.id AND rg.room_id=sqlc.arg(room_id)
WHERE r.status IN ('ready','degraded')
  AND (
    (r.kind='external' AND r.visibility='public' AND r.rights_status='verified')
    OR (r.kind='upload' AND v.status='ready' AND v.blocked=0 AND v.lifecycle IN ('active','history')
      AND a.deleted_at_ms IS NULL AND a.playback_blocked=0 AND a.peer_room_id IS NULL
      AND ((a.publication_status='published' AND (v.lifecycle='active' OR v.was_public))
        OR a.owner_id=sqlc.arg(viewer) OR ug.user_id IS NOT NULL OR rg.room_id IS NOT NULL))
    OR (r.kind='peer' AND v.status='ready' AND a.peer_room_id IS NOT NULL
      AND sqlc.arg(room_id)<>'' AND EXISTS(
        SELECT 1 FROM rooms pr JOIN room_members pm ON pm.room_id=pr.id AND pm.user_id=sqlc.arg(viewer) AND pm.status='active'
        WHERE pr.id=sqlc.arg(room_id) AND pr.id=a.peer_room_id AND pr.status='active' AND pr.playback_resource_id=r.id
      ))
  )
  AND (sqlc.arg(query)='' OR LOCATE(LOWER(sqlc.arg(query)),LOWER(r.title))>0
    OR LOCATE(LOWER(sqlc.arg(query)),LOWER(r.description))>0
    OR LOCATE(LOWER(sqlc.arg(query)),LOWER(r.attribution))>0)
  AND (sqlc.arg(provider)='' OR ps.provider=sqlc.arg(provider))
  AND (sqlc.arg(before_ms)=0 OR r.updated_at_ms<sqlc.arg(before_ms)
    OR (r.updated_at_ms=sqlc.arg(before_ms) AND r.id<sqlc.arg(before_id)))
ORDER BY r.updated_at_ms DESC,r.id DESC LIMIT ?;

-- name: ListWorkResources :many
SELECT r.id,r.kind,r.title,r.description,r.cover_url,r.duration_ms,r.status,r.visibility,
  r.rights_status,r.license_code,r.license_url,r.attribution,r.source_page_url,r.revision,
  COALESCE(ps.provider,'') AS provider,COALESCE(ps.delivery,'') AS delivery
FROM catalog_work_playback_resources w
JOIN playback_resources r ON r.id=w.resource_id
LEFT JOIN playback_sources ps ON ps.id=(
  SELECT s2.id FROM playback_sources s2 WHERE s2.resource_id=r.id AND s2.status IN ('ready','degraded')
  ORDER BY s2.priority,s2.id LIMIT 1
)
WHERE w.work_id=? AND r.kind='external' AND r.visibility='public' AND r.rights_status='verified' AND r.status IN ('ready','degraded')
ORDER BY w.is_primary DESC,r.updated_at_ms DESC,r.id DESC;

-- name: ListEpisodeResources :many
SELECT r.id,r.kind,r.title,r.description,r.cover_url,r.duration_ms,r.status,r.visibility,
  r.rights_status,r.license_code,r.license_url,r.attribution,r.source_page_url,r.revision,
  COALESCE(ps.provider,'') AS provider,COALESCE(ps.delivery,'') AS delivery
FROM catalog_episode_playback_resources e
JOIN playback_resources r ON r.id=e.resource_id
LEFT JOIN playback_sources ps ON ps.id=(
  SELECT s2.id FROM playback_sources s2 WHERE s2.resource_id=r.id AND s2.status IN ('ready','degraded')
  ORDER BY s2.priority,s2.id LIMIT 1
)
WHERE e.episode_id=? AND r.kind='external' AND r.visibility='public' AND r.rights_status='verified' AND r.status IN ('ready','degraded')
ORDER BY e.is_primary DESC,r.updated_at_ms DESC,r.id DESC;

-- name: ListDueProbeSources :many
SELECT * FROM playback_sources
WHERE (status IN ('ready','degraded') AND last_probe_at_ms<=sqlc.arg(ready_before_ms))
   OR (status='unavailable' AND unavailable_at_ms>0 AND unavailable_at_ms<=sqlc.arg(retry_before_ms))
ORDER BY last_probe_at_ms,id LIMIT ?;

-- name: InsertSourceReport :execrows
INSERT IGNORE INTO playback_source_reports(source_id,report_id,reporter_user_id,error_code,stage,created_at_ms)
VALUES (?,?,?,?,?,?);

-- name: CountSourceReports :one
SELECT COUNT(*) FROM playback_source_reports WHERE source_id=? AND created_at_ms>=?;

-- name: DeleteOldSourceReports :exec
DELETE FROM playback_source_reports WHERE created_at_ms<?;

-- name: DeleteExternalResource :exec
DELETE FROM playback_resources WHERE id=? AND kind='external';

-- name: UpsertPlaybackOrigin :exec
INSERT INTO playback_resource_origins(
  resource_id,provider,collection_id,item_key,line_key,
  collection_title,item_title,line_title,created_at_ms,updated_at_ms
) VALUES (?,?,?,?,?,?,?,?,?,?)
ON DUPLICATE KEY UPDATE
  provider=VALUES(provider),
  collection_id=VALUES(collection_id),
  item_key=VALUES(item_key),
  line_key=VALUES(line_key),
  collection_title=VALUES(collection_title),
  item_title=VALUES(item_title),
  line_title=VALUES(line_title),
  updated_at_ms=VALUES(updated_at_ms);

-- name: GetPlaybackOriginByResource :one
SELECT provider,collection_id,item_key,line_key,collection_title,item_title,line_title
FROM playback_resource_origins WHERE resource_id=?;
