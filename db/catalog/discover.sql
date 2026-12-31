-- name: CreateCatalogWork :exec
INSERT INTO catalog_works
  (id, metadata_provider, work_type, format, title, original_title, overview, release_year, poster_url, backdrop_url, popularity, rating, genre_names, source_url, region, air_status, release_date, episode_count, lookup_names, updated_at_ms, created_at_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateCatalogWork :execrows
UPDATE catalog_works
SET format=?, title=?, original_title=?, overview=?, release_year=?, poster_url=?, backdrop_url=?,
    popularity=?, rating=?, genre_names=?, source_url=?, region=?, air_status=?, release_date=?, episode_count=?, lookup_names=?, updated_at_ms=?
WHERE id=? AND metadata_provider=?;

-- name: PromoteCatalogWorkToAnime :exec
UPDATE catalog_works SET work_type='anime' WHERE id=? AND work_type='tv';

-- name: BindCatalogExternalID :exec
INSERT INTO catalog_external_ids (work_id, provider, external_id, source_url)
VALUES (?, ?, ?, ?)
ON DUPLICATE KEY UPDATE source_url=VALUES(source_url);

-- name: FindCatalogWorkByExternalID :one
SELECT w.* FROM catalog_works w
JOIN catalog_external_ids e ON e.work_id=w.id
WHERE e.provider=? AND e.external_id=?;

-- name: ListCatalogWorks :many
SELECT * FROM catalog_works
WHERE NOT (work_type='anime' AND metadata_provider='tmdb')
  AND (sqlc.arg(type)='' OR work_type=sqlc.arg(type))
  AND (sqlc.arg(keyword)='' OR LOCATE(LOWER(sqlc.arg(lower_keyword)),LOWER(CONCAT_WS(' ',title,original_title,lookup_names,genre_names)))>0)
  AND (sqlc.arg(genre)='' OR LOCATE(
    CONCAT(' ',sqlc.arg(genre),' '),
    CONCAT(' ',REPLACE(REPLACE(REPLACE(genre_names,'动作冒险','动作 冒险'),'科幻奇幻','科幻 奇幻'),'战争政治','战争 政治'),' ')
  )>0)
  AND (sqlc.arg(region)='' OR region=sqlc.arg(region))
  AND (sqlc.narg(year_from) IS NULL OR release_year>=sqlc.narg(year_from))
  AND (sqlc.narg(year_to) IS NULL OR release_year<=sqlc.narg(year_to))
  AND (sqlc.arg(status)='' OR air_status=sqlc.arg(status))
ORDER BY
  CASE
    WHEN sqlc.arg(sort)='rating' THEN rating
    ELSE 0
  END DESC,
  CASE
    WHEN sqlc.arg(sort)='release_year' THEN release_year
    ELSE 0
  END DESC,
  CASE
    WHEN sqlc.arg(sort)='' OR sqlc.arg(sort)='popularity' THEN popularity
    ELSE 0
  END DESC,
  CASE WHEN sqlc.arg(sort)='title' THEN title ELSE '' END ASC,
  CASE WHEN sqlc.arg(sort)='updated_at' THEN updated_at_ms ELSE 0 END DESC,
  id
LIMIT ? OFFSET ?;

-- name: ListCatalogFacetRows :many
SELECT genre_names, region, air_status, release_year
FROM catalog_works
WHERE NOT (work_type='anime' AND metadata_provider='tmdb')
  AND (sqlc.arg(type)='' OR work_type=sqlc.arg(type));

-- name: GetCatalogWork :one
SELECT * FROM catalog_works WHERE id=?;

-- name: ListCatalogSeasons :many
SELECT * FROM catalog_seasons WHERE work_id=? ORDER BY season_number,id;

-- name: ListCatalogEpisodes :many
SELECT e.* FROM catalog_episodes e WHERE e.work_id=? ORDER BY e.season_id,e.episode_number,e.id;

-- name: ListRecommendedCatalogWorks :many
SELECT * FROM catalog_works
WHERE NOT (work_type='anime' AND metadata_provider='tmdb')
  AND id<>? AND work_type=?
ORDER BY popularity DESC,id
LIMIT ?;

-- name: ListCatalogWorkPlaybackResources :many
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

-- name: ListCatalogEpisodePlaybackResources :many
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

-- name: CreateCatalogSyncJob :exec
INSERT INTO catalog_sync_jobs
  (id,provider,work_type,mode,search_query,sort_key,filters_json,status,pages_requested,started_at_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?);

-- name: ClaimCatalogSyncJob :execrows
UPDATE catalog_sync_jobs
SET status='running'
WHERE id=? AND status='queued';

-- name: FailInterruptedCatalogSyncJobs :execrows
UPDATE catalog_sync_jobs
SET status='failed', error_message=?, finished_at_ms=?
WHERE status='running';

-- name: UpdateCatalogSyncJobProgress :exec
UPDATE catalog_sync_jobs
SET pages_done=?, items_scanned=?, works_upserted=?, works_created=?, works_updated=?
WHERE id=?;

-- name: FinishCatalogSyncJob :exec
UPDATE catalog_sync_jobs
SET status=?, pages_done=?, items_scanned=?, works_upserted=?, works_created=?, works_updated=?, error_message=?, finished_at_ms=?
WHERE id=?;

-- name: GetCatalogSyncJob :one
SELECT * FROM catalog_sync_jobs WHERE id=?;

-- name: ListQueuedCatalogSyncJobIDs :many
SELECT id FROM catalog_sync_jobs
WHERE status='queued'
ORDER BY started_at_ms,id
LIMIT ?;

-- name: ListCatalogSyncJobs :many
SELECT * FROM catalog_sync_jobs ORDER BY started_at_ms DESC,id LIMIT 20;

-- name: ListAniListTitlePatches :many
SELECT anilist_id,title_zh,synonyms_json,updated_at_ms
FROM anilist_title_patches
ORDER BY anilist_id;

-- name: UpsertAniListTitlePatch :exec
INSERT INTO anilist_title_patches (anilist_id,title_zh,synonyms_json,updated_at_ms)
VALUES (?, ?, ?, ?)
ON DUPLICATE KEY UPDATE
  title_zh=VALUES(title_zh),
  synonyms_json=VALUES(synonyms_json),
  updated_at_ms=VALUES(updated_at_ms);

-- name: DeleteAniListTitlePatches :exec
DELETE FROM anilist_title_patches;

-- name: ListImportedAniListWorks :many
SELECT w.id,w.title,w.original_title,w.lookup_names,e.external_id
FROM catalog_works w
JOIN catalog_external_ids e ON e.work_id=w.id
WHERE e.provider='anilist' AND w.metadata_provider='anilist'
ORDER BY w.id;

-- name: UpdateCatalogWorkLocalization :exec
UPDATE catalog_works
SET title=?, lookup_names=?, updated_at_ms=?
WHERE id=? AND metadata_provider='anilist';
