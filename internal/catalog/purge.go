package catalog

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"syncroom/internal/storage"
)

// PurgeDeletedMedia removes only object keys generated for this asset or version.
func (s *Service) PurgeDeletedMedia(ctx context.Context, owner string) error {
	for {
		var id, cover string
		err := s.db.QueryRowContext(ctx, `SELECT a.id,a.cover_object_key FROM account_deletions d JOIN users u ON u.id=d.user_id AND u.status='deleted'
            JOIN media_assets a ON a.owner_id=u.id AND a.deleted_at_ms IS NOT NULL AND a.id>d.last_asset_id
            WHERE d.user_id=? AND d.completed_at_ms IS NULL ORDER BY a.id LIMIT 1`, owner).Scan(&id, &cover)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err = s.purgeAsset(ctx, id, cover); err != nil {
			return err
		}
		if _, err = s.db.ExecContext(ctx, "UPDATE account_deletions SET last_asset_id=? WHERE user_id=?", id, owner); err != nil {
			return err
		}
	}
}
func (s *Service) purgeAsset(ctx context.Context, asset, cover string) error {
	rows, e := s.db.QueryContext(ctx, "SELECT id,object_key,upload_id FROM media_versions WHERE asset_id=?", asset)
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		var version, key, upload string
		if e = rows.Scan(&version, &key, &upload); e != nil {
			return e
		}

		if key == "media/"+version+".mp4" && key != s.sample {
			if upload != "" {
				if e = s.store.Abort(ctx, key, upload); e != nil && !storage.Missing(e) {
					return e
				}
			}
			if e = s.store.Delete(ctx, key); e != nil {
				return e
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if strings.HasPrefix(cover, "covers/"+asset+"/") {
		return s.store.DeleteCovers(ctx, asset, s.sample)
	}
	return nil
}

func PurgeWithoutStorage(ctx context.Context, db *sql.DB, owner string) error {
	var needs bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM media_assets a JOIN media_versions v ON v.asset_id=a.id WHERE a.owner_id=? AND (a.cover_object_key<>'' OR v.object_key=CONCAT('media/',v.id,'.mp4')))`, owner).Scan(&needs)
	if err == nil && needs {
		return errors.New("media storage unavailable")
	}
	return err
}
