-- name: CreateCatalogWork :exec
INSERT INTO catalog_works
  (id, work_type, title, original_title, overview, release_year, poster_url, backdrop_url, popularity, rating, genre_names, source_url, region, air_status, release_date, episode_count, alias_names, updated_at_ms, created_at_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateCatalogWork :exec
UPDATE catalog_works
SET title=?, original_title=?, overview=?, release_year=?, poster_url=?, backdrop_url=?,
    popularity=?, rating=?, genre_names=?, source_url=?, region=?, air_status=?, release_date=?, episode_count=?, alias_names=?, updated_at_ms=?
WHERE id=?;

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
WHERE (?='' OR work_type=?)
  AND (?='' OR LOCATE(LOWER(?),LOWER(CONCAT_WS(' ',title,original_title,alias_names,genre_names)))>0)
  AND (?='' OR LOCATE(CONCAT(' ',?, ' '),CONCAT(' ',genre_names,' '))>0)
  AND (?='' OR region=?)
  AND (? IS NULL OR release_year>=?)
  AND (? IS NULL OR release_year<=?)
  AND (?='' OR air_status=? OR ?='')
ORDER BY
  CASE
    WHEN ?='rating' THEN rating
    WHEN ?='release_year' THEN release_year
    ELSE popularity
  END DESC,
  CASE WHEN ?='title' THEN title END ASC,
  CASE WHEN ?='updated_at' THEN updated_at_ms END DESC,
  id
LIMIT ? OFFSET ?;

-- name: GetCatalogWork :one
SELECT * FROM catalog_works WHERE id=?;

-- name: ListCatalogSeasons :many
SELECT * FROM catalog_seasons WHERE work_id=? ORDER BY season_number,id;

-- name: ListCatalogEpisodes :many
SELECT e.* FROM catalog_episodes e WHERE e.work_id=? ORDER BY e.season_id,e.episode_number,e.id;

-- name: ListRecommendedCatalogWorks :many
SELECT * FROM catalog_works WHERE id<>? AND work_type=? ORDER BY popularity DESC,id LIMIT ?;

-- name: CreateCatalogSyncJob :exec
INSERT INTO catalog_sync_jobs (id,provider,work_type,status,started_at_ms)
VALUES (?, ?, ?, 'running', ?);

-- name: FinishCatalogSyncJob :exec
UPDATE catalog_sync_jobs
SET status=?, pages_done=?, works_upserted=?, error_message=?, finished_at_ms=?
WHERE id=?;

-- name: ListCatalogSyncJobs :many
SELECT * FROM catalog_sync_jobs ORDER BY started_at_ms DESC,id LIMIT 20;
