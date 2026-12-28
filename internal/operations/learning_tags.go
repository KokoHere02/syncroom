package operations

import (
	"context"
	"database/sql"
	"strings"
	"time"
	"unicode/utf8"
)

const learningResourceTagLimit = 20

var legacySubjectTags = map[string]string{
	"advanced_math":    "高等数学",
	"computer_science": "计算机",
	"english":          "英语",
	"chinese":          "语文",
}

func normalizeLearningTagNames(values []string) ([]string, bool) {
	if len(values) > learningResourceTagLimit*2 {
		return nil, false
	}
	tags := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		name := strings.Join(strings.Fields(value), " ")
		if name == "" {
			continue
		}
		if utf8.RuneCountInString(name) > 64 {
			return nil, false
		}
		key := strings.ToLower(name)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		tags = append(tags, name)
		if len(tags) > learningResourceTagLimit {
			return nil, false
		}
	}
	return tags, true
}

func ensureLearningTagTx(ctx context.Context, tx *sql.Tx, name string) (int64, error) {
	result, err := tx.ExecContext(ctx, `INSERT INTO catalog_terms(kind,name,active,sort_order)
VALUES('tag',?,1,0)
ON DUPLICATE KEY UPDATE id=LAST_INSERT_ID(id),active=1`, name)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

func replaceLearningResourceTagsTx(ctx context.Context, tx *sql.Tx, resourceID string, tags []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM learning_resource_terms WHERE resource_id=?`, resourceID); err != nil {
		return err
	}
	for _, name := range tags {
		termID, err := ensureLearningTagTx(ctx, tx, name)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT IGNORE INTO learning_resource_terms(resource_id,term_id) VALUES(?,?)`,
			resourceID, termID); err != nil {
			return err
		}
	}
	return nil
}

func replaceLearningCollectionTagsTx(ctx context.Context, tx *sql.Tx, resourceIDs []string, tags []string) error {
	if len(resourceIDs) == 0 {
		return nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(resourceIDs)), ",")
	args := make([]any, len(resourceIDs))
	for index, id := range resourceIDs {
		args[index] = id
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM learning_resource_terms WHERE resource_id IN (`+placeholders+`)`, args...); err != nil {
		return err
	}
	termIDs := make([]int64, 0, len(tags))
	for _, name := range tags {
		termID, err := ensureLearningTagTx(ctx, tx, name)
		if err != nil {
			return err
		}
		termIDs = append(termIDs, termID)
	}
	for _, resourceID := range resourceIDs {
		for _, termID := range termIDs {
			if _, err := tx.ExecContext(ctx,
				`INSERT IGNORE INTO learning_resource_terms(resource_id,term_id) VALUES(?,?)`,
				resourceID, termID); err != nil {
				return err
			}
		}
	}
	return nil
}

func addLearningResourceTagTx(ctx context.Context, tx *sql.Tx, resourceID, name string) error {
	termID, err := ensureLearningTagTx(ctx, tx, name)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT IGNORE INTO learning_resource_terms(resource_id,term_id) VALUES(?,?)`,
		resourceID, termID)
	return err
}

func attachLegacySubjectTagTx(ctx context.Context, tx *sql.Tx, provider, externalID, subject string) error {
	name := legacySubjectTags[subject]
	if name == "" {
		return nil
	}
	var resourceID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM learning_resources WHERE provider=? AND external_id=?`,
		provider, externalID).Scan(&resourceID); err != nil {
		return err
	}
	return addLearningResourceTagTx(ctx, tx, resourceID, name)
}

func loadLearningResourceTags(ctx context.Context, queryer queryer, ids []string) (map[string][]string, error) {
	result := make(map[string][]string, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for index, id := range ids {
		args[index] = id
	}
	rows, err := queryer.QueryContext(ctx, `SELECT x.resource_id,t.name
FROM learning_resource_terms x
JOIN catalog_terms t ON t.id=x.term_id AND t.kind='tag' AND t.active=1
WHERE x.resource_id IN (`+placeholders+`)
ORDER BY t.sort_order,t.name,x.resource_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var resourceID, name string
		if err = rows.Scan(&resourceID, &name); err != nil {
			return nil, err
		}
		result[resourceID] = append(result[resourceID], name)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Service) learningAvailableTags(ctx context.Context, publicOnly bool) ([]string, error) {
	join := `JOIN learning_resources r ON r.id=x.resource_id`
	where := `t.kind='tag' AND t.active=1`
	if publicOnly {
		where += ` AND r.review_status='approved'`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT t.name,t.sort_order
FROM catalog_terms t
JOIN learning_resource_terms x ON x.term_id=t.id
`+join+`
WHERE `+where+`
ORDER BY t.sort_order,t.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tags := []string{}
	for rows.Next() {
		var name string
		var order int
		if err = rows.Scan(&name, &order); err != nil {
			return nil, err
		}
		tags = append(tags, name)
	}
	return tags, rows.Err()
}

func (s *Service) UpdateLearningResourceTags(
	ctx context.Context, actorID, resourceID string, input LearningResourceTagsUpdate,
) (LearningResourceTagsResult, error) {
	if !identifier.MatchString(actorID) || !identifier.MatchString(resourceID) || input.Revision < 1 {
		return LearningResourceTagsResult{}, ErrInput
	}
	tags, valid := normalizeLearningTagNames(input.Tags)
	if !valid {
		return LearningResourceTagsResult{}, ErrInput
	}
	result := LearningResourceTagsResult{ID: resourceID, Tags: tags}
	err := s.write(ctx, func(tx *sql.Tx) error {
		var revision int64
		if err := tx.QueryRowContext(ctx, `SELECT revision FROM learning_resources WHERE id=? FOR UPDATE`,
			resourceID).Scan(&revision); err != nil {
			return err
		}
		if revision != input.Revision {
			return ErrConflict
		}
		if err := replaceLearningResourceTagsTx(ctx, tx, resourceID, tags); err != nil {
			return err
		}
		now := time.Now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `UPDATE learning_resources
SET revision=revision+1,updated_at_ms=? WHERE id=?`, now, resourceID); err != nil {
			return err
		}
		result.Revision = revision + 1
		return audit(ctx, tx, actorID, "learning_resource.tags", resourceID, map[string]any{"tags": tags})
	})
	if err != nil {
		return LearningResourceTagsResult{}, err
	}
	return result, nil
}

func (s *Service) UpdateLearningCollectionTags(
	ctx context.Context, actorID, collectionID string, input LearningResourceTagsUpdate,
) (LearningResourceCollectionTagsResult, error) {
	collectionID = strings.TrimSpace(collectionID)
	if !identifier.MatchString(actorID) || !validLearningCollectionID(collectionID) || input.Revision < 1 {
		return LearningResourceCollectionTagsResult{}, ErrInput
	}
	tags, valid := normalizeLearningTagNames(input.Tags)
	if !valid {
		return LearningResourceCollectionTagsResult{}, ErrInput
	}
	result := LearningResourceCollectionTagsResult{CollectionID: collectionID, Tags: tags}
	err := s.write(ctx, func(tx *sql.Tx) error {
		items, revisionSum, err := lockLearningCollectionTx(ctx, tx, collectionID)
		if err != nil {
			return err
		}
		if revisionSum != input.Revision {
			return ErrConflict
		}
		resourceIDs := lockedLearningResourceIDs(items)
		if err = replaceLearningCollectionTagsTx(ctx, tx, resourceIDs, tags); err != nil {
			return err
		}
		where, whereArgs := learningCollectionWhere(collectionID)
		updateArgs := []any{time.Now().UnixMilli()}
		updateArgs = append(updateArgs, whereArgs...)
		updated, err := tx.ExecContext(ctx, `UPDATE learning_resources
 SET revision=revision+1,updated_at_ms=? WHERE `+where, updateArgs...)
		if err != nil {
			return err
		}
		affected, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if affected != int64(len(items)) {
			return ErrConflict
		}
		nextRevision := revisionSum + int64(len(items))
		if err = audit(ctx, tx, actorID, "learning_resource.tags", collectionID, map[string]any{
			"collection_id": collectionID,
			"episode_ids":   resourceIDs,
			"episode_count": len(items),
			"tags":          tags,
			"revision":      nextRevision,
		}); err != nil {
			return err
		}
		result.Revision = nextRevision
		result.EpisodeCount = len(items)
		return nil
	})
	if err != nil {
		return LearningResourceCollectionTagsResult{}, err
	}
	return result, nil
}
