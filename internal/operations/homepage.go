package operations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"syncroom/internal/catalog"
)

type HomepageConfigSaved struct {
	Revision    int64 `json:"revision"`
	UpdatedAtMS int64 `json:"updated_at_ms"`
}

func (s *Service) SaveHomepageConfig(ctx context.Context, actor string, input catalog.HomepageConfigUpdate) (HomepageConfigSaved, error) {
	normalized, err := catalog.NormalizeHomepageConfig(input.HomepageConfig)
	if err != nil {
		return HomepageConfigSaved{}, ErrInput
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return HomepageConfigSaved{}, err
	}
	now := time.Now().UnixMilli()
	revision := input.Revision + 1
	err = s.write(ctx, func(tx *sql.Tx) error {
		var currentRevision int64
		var currentRaw []byte
		err := tx.QueryRowContext(ctx,
			"SELECT revision,value FROM configs WHERE name=? FOR UPDATE",
			catalog.HomepageConfigName,
		).Scan(&currentRevision, &currentRaw)
		if errors.Is(err, sql.ErrNoRows) {
			if input.Revision != 0 {
				return ErrConflict
			}
			if err = validateHomepageWorks(ctx, tx, normalized); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx,
				"INSERT INTO configs(name,value,revision,updated_at_ms) VALUES(?,?,1,?)",
				catalog.HomepageConfigName, encoded, now,
			); err != nil {
				return err
			}
			return writeAudit(ctx, tx, actor, "config.update", catalog.HomepageConfigName,
				map[string]any{"config": catalog.HomepageConfigName, "revision": 1},
				auditMeta{
					TargetType: "config", TargetID: catalog.HomepageConfigName,
					After: map[string]any{"revision": 1, "value": normalized},
				},
			)
		}
		if err != nil {
			return err
		}
		if currentRevision != input.Revision {
			return ErrConflict
		}
		if err = validateHomepageWorks(ctx, tx, normalized); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx,
			"UPDATE configs SET value=?,revision=revision+1,updated_at_ms=? WHERE name=? AND revision=?",
			encoded, now, catalog.HomepageConfigName, currentRevision,
		)
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected != 1 {
			return ErrConflict
		}
		revision = currentRevision + 1
		var beforeValue any = json.RawMessage(currentRaw)
		return writeAudit(ctx, tx, actor, "config.update", catalog.HomepageConfigName,
			map[string]any{"config": catalog.HomepageConfigName, "revision": revision},
			auditMeta{
				TargetType: "config", TargetID: catalog.HomepageConfigName,
				Before: map[string]any{"revision": currentRevision, "value": beforeValue},
				After:  map[string]any{"revision": revision, "value": normalized},
			},
		)
	})
	if err != nil {
		return HomepageConfigSaved{}, err
	}
	return HomepageConfigSaved{Revision: revision, UpdatedAtMS: now}, nil
}

func validateHomepageWorks(ctx context.Context, tx *sql.Tx, config catalog.HomepageConfig) error {
	for _, id := range config.Heroes {
		if err := validateHomepageWork(ctx, tx, id, ""); err != nil {
			return err
		}
	}
	for _, section := range config.Sections {
		workType, ok := catalog.HomepageSectionWorkType(section.Key)
		if !ok {
			return ErrInput
		}
		for _, id := range section.Items {
			if err := validateHomepageWork(ctx, tx, id, workType); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateHomepageWork(ctx context.Context, tx *sql.Tx, id, expectedType string) error {
	var workType, metadataProvider string
	if err := tx.QueryRowContext(ctx, "SELECT work_type,metadata_provider FROM catalog_works WHERE id=?", id).
		Scan(&workType, &metadataProvider); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInput
		}
		return err
	}
	if catalog.IsLegacyCatalogWork(metadataProvider, workType) {
		return ErrInput
	}
	if expectedType != "" && workType != expectedType {
		return ErrInput
	}
	return nil
}
