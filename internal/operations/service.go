package operations

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrInput = errors.New("invalid operation")
var ErrConflict = errors.New("stale operation")
var ErrRate = errors.New("report rate limit")

type Service struct {
	db                *sql.DB
	fileLimit         int64
	ownerLimit        int
	learningCollector learningCollector
	bilibiliGateway   BilibiliGateway
	playbackVerifier  LearningPlaybackVerifier
}

func New(db *sql.DB, fileLimit int64, ownerLimit int) *Service {
	return &Service{
		db:                db,
		fileLimit:         fileLimit,
		ownerLimit:        ownerLimit,
		learningCollector: defaultLearningCollector{},
	}
}

type Record map[string]any
type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// list converts only explicitly selected columns into JSON-compatible scalar values.
func list(ctx context.Context, q queryer, query string, args ...any) ([]Record, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.ColumnTypes()
	if err != nil {
		return nil, err
	}
	out := []Record{}
	for rows.Next() {
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range cols {
			ptrs[i] = &values[i]
		}
		if err = rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		r := Record{}
		for i, c := range cols {
			v := values[i]
			if b, ok := v.([]byte); ok {
				switch c.DatabaseTypeName() {
				case "DECIMAL", "INT", "BIGINT", "TINYINT", "UNSIGNED BIGINT", "SMALLINT", "MEDIUMINT":
					n, e := strconv.ParseInt(string(b), 10, 64)
					if e != nil {
						return nil, e
					}
					v = n
				default:
					v = string(b)
				}
			}
			r[c.Name()] = v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
func uuid() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
func validText(s string, n int) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= n
}

type auditMeta struct {
	ActorRole  string
	TargetType string
	TargetID   string
	Reason     string
	RequestID  string
	Result     string
	Before     any
	After      any
}

func inferTargetType(action string) string {
	switch {
	case strings.HasPrefix(action, "report."):
		return "report"
	case strings.HasPrefix(action, "term."):
		return "term"
	case strings.HasPrefix(action, "asset."), strings.HasPrefix(action, "content."),
		strings.HasPrefix(action, "version."), action == "migration.public_version":
		return "media_asset"
	case strings.HasPrefix(action, "collection."):
		return "collection"
	case strings.HasPrefix(action, "rules."):
		return "platform_rule"
	case strings.HasPrefix(action, "room."):
		return "room"
	case strings.HasPrefix(action, "user."):
		return "user"
	case action == "learning.sync":
		return "learning_sync"
	case strings.HasPrefix(action, "learning_resource."):
		return "learning_resource"
	case strings.HasPrefix(action, "config."):
		return "config"
	default:
		return ""
	}
}

func auditJSON(value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return string(encoded), nil
}

func writeAudit(ctx context.Context, tx *sql.Tx, actor, action, target string, data any, meta auditMeta) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if meta.ActorRole == "" {
		_ = tx.QueryRowContext(ctx, "SELECT role FROM users WHERE id=?", actor).Scan(&meta.ActorRole)
	}
	if meta.TargetType == "" {
		meta.TargetType = inferTargetType(action)
	}
	if meta.TargetID == "" {
		meta.TargetID = target
	}
	if meta.Result == "" {
		meta.Result = "success"
	}
	before, err := auditJSON(meta.Before)
	if err != nil {
		return err
	}
	after, err := auditJSON(meta.After)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO operation_audit(actor,actor_role,action,target,target_type,target_id,reason,request_id,result,details,before_json,after_json,at_ms) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)",
		actor, meta.ActorRole, action, target, meta.TargetType, meta.TargetID, meta.Reason, meta.RequestID, meta.Result, string(b), before, after, time.Now().UnixMilli())
	return err
}

func audit(ctx context.Context, tx *sql.Tx, actor, action, target string, data any) error {
	return writeAudit(ctx, tx, actor, action, target, data, auditMeta{})
}

func (s *Service) write(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, e := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = fn(tx); e != nil {
		return e
	}
	return tx.Commit()
}

const publicAsset = "a.publication_status='published' AND a.deleted_at_ms IS NULL AND a.peer_room_id IS NULL AND a.playback_blocked=0 AND v.lifecycle='active' AND v.blocked=0 AND v.status='ready'"

type Term struct {
	ID          int64  `json:"id"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Active      bool   `json:"active"`
	Revision    int64  `json:"revision"`
	Order       int    `json:"sort_order"`
	Replacement int64  `json:"replacement_id,omitempty"`
}

func (s *Service) Terms(ctx context.Context) ([]Record, error) {
	return list(ctx, s.db, "SELECT id,kind,name,active,revision,sort_order FROM catalog_terms ORDER BY kind,sort_order,name,id")
}
func (s *Service) SaveTerm(ctx context.Context, actor string, t Term) error {
	t.Name = strings.Join(strings.Fields(t.Name), " ")
	if !validText(t.Name, 64) || t.Kind != "category" && t.Kind != "tag" {
		return ErrInput
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if t.ID == 0 {
			res, e := tx.ExecContext(ctx, "INSERT INTO catalog_terms(kind,name,active,sort_order) VALUES(?,?,?,?)", t.Kind, t.Name, t.Active, t.Order)
			if e != nil {
				return e
			}
			t.ID, e = res.LastInsertId()
			if e != nil {
				return e
			}
		} else {
			res, e := tx.ExecContext(ctx, "UPDATE catalog_terms SET name=?,active=?,sort_order=?,revision=revision+1 WHERE id=? AND revision=? AND kind=?", t.Name, t.Active, t.Order, t.ID, t.Revision, t.Kind)
			if e != nil {
				return e
			}
			n, e := res.RowsAffected()
			if e != nil {
				return e
			}
			if n != 1 {
				return ErrConflict
			}
			rows, e := tx.QueryContext(ctx, "SELECT asset_id FROM asset_terms WHERE term_id=? ORDER BY asset_id", t.ID)
			if e != nil {
				return e
			}
			var ids []string
			for rows.Next() {
				var id string
				if e = rows.Scan(&id); e != nil {
					rows.Close()
					return e
				}
				ids = append(ids, id)
			}
			e = rows.Err()
			rows.Close()
			if e != nil {
				return e
			}
			if t.Replacement != 0 {
				if t.Active || t.ID == t.Replacement {
					return ErrInput
				}
				var replacement string
				if e = tx.QueryRowContext(ctx, "SELECT kind FROM catalog_terms WHERE id=? AND active FOR UPDATE", t.Replacement).Scan(&replacement); e != nil {
					return e
				}
				if replacement != t.Kind {
					return ErrInput
				}
				if _, e = tx.ExecContext(ctx, "INSERT IGNORE INTO asset_terms(asset_id,term_id) SELECT asset_id,? FROM asset_terms WHERE term_id=?", t.Replacement, t.ID); e != nil {
					return e
				}
				if _, e = tx.ExecContext(ctx, "DELETE FROM asset_terms WHERE term_id=?", t.ID); e != nil {
					return e
				}
				if _, e = tx.ExecContext(ctx, "INSERT IGNORE INTO learning_resource_terms(resource_id,term_id) SELECT resource_id,? FROM learning_resource_terms WHERE term_id=?", t.Replacement, t.ID); e != nil {
					return e
				}
				if _, e = tx.ExecContext(ctx, "DELETE FROM learning_resource_terms WHERE term_id=?", t.ID); e != nil {
					return e
				}
			}
			for _, id := range ids {
				if e = refreshTerms(ctx, tx, id); e != nil {
					return e
				}
			}
		}
		return audit(ctx, tx, actor, "term.save", strconv.FormatInt(t.ID, 10), t)
	})
}
func refreshTerms(ctx context.Context, tx *sql.Tx, id string) error {
	var category, tags string
	e := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(IF(t.kind='category',t.name,NULL)),''),COALESCE(GROUP_CONCAT(IF(t.kind='tag',t.name,NULL) ORDER BY t.name SEPARATOR ' '),'') FROM asset_terms x JOIN catalog_terms t ON t.id=x.term_id AND t.active WHERE x.asset_id=?", id).Scan(&category, &tags)
	if e != nil {
		return e
	}
	if utf8.RuneCountInString(tags) > 256 {
		return ErrInput
	}
	_, e = tx.ExecContext(ctx, "UPDATE media_assets SET curated=1,catalog_category=?,catalog_tags=?,revision=revision+1 WHERE id=?", category, tags, id)
	return e
}

type Binding struct {
	Revision int64   `json:"revision"`
	Terms    []int64 `json:"terms"`
}

func (s *Service) Bind(ctx context.Context, actor, id string, in Binding) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var rev int64
		if e := tx.QueryRowContext(ctx, "SELECT revision FROM media_assets WHERE id=? AND publication_status='published' AND deleted_at_ms IS NULL FOR UPDATE", id).Scan(&rev); e != nil {
			return e
		}
		if in.Revision != rev {
			return ErrConflict
		}
		if len(in.Terms) > 20 {
			return ErrInput
		}
		if _, e := tx.ExecContext(ctx, "DELETE FROM asset_terms WHERE asset_id=?", id); e != nil {
			return e
		}
		category := false
		for _, tid := range in.Terms {
			var kind string
			if e := tx.QueryRowContext(ctx, "SELECT kind FROM catalog_terms WHERE id=? AND active FOR SHARE", tid).Scan(&kind); e != nil {
				return e
			}
			if kind == "category" {
				if category {
					return ErrInput
				}
				category = true
			}
			if _, e := tx.ExecContext(ctx, "INSERT INTO asset_terms(asset_id,term_id) VALUES(?,?)", id, tid); e != nil {
				return e
			}
		}
		if e := refreshTerms(ctx, tx, id); e != nil {
			return e
		}
		return audit(ctx, tx, actor, "asset.terms", id, in)
	})
}

type Collection struct {
	ID          string   `json:"id"`
	Revision    int64    `json:"revision"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Items       []string `json:"items"`
}

func (s *Service) SaveCollection(ctx context.Context, actor string, c Collection, publish bool) (string, error) {
	if !publish && (!validText(c.Title, 120) || utf8.RuneCountInString(c.Description) > 1000 || len(c.Items) > 300) {
		return "", ErrInput
	}
	id := c.ID
	if id == "" {
		id = uuid()
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		rev := int64(1)
		if c.ID == "" {
			if publish || c.Revision != 0 {
				return ErrInput
			}
			if _, e := tx.ExecContext(ctx, "INSERT INTO collections(id,title,description) VALUES(?,?,?)", id, c.Title, c.Description); e != nil {
				return e
			}
		} else {
			if e := tx.QueryRowContext(ctx, "SELECT revision FROM collections WHERE id=? FOR UPDATE", id).Scan(&rev); e != nil {
				return e
			}
			if rev != c.Revision {
				return ErrConflict
			}
			if publish {
				var total, available int
				if e := tx.QueryRowContext(ctx, "SELECT COUNT(*),COALESCE(SUM(IF("+publicAsset+",1,0)),0) FROM collection_items i LEFT JOIN media_assets a ON a.id=i.asset_id LEFT JOIN media_versions v ON v.id=a.published_version_id WHERE i.collection_id=? AND i.revision=?", id, rev).Scan(&total, &available); e != nil {
					return e
				}
				if total == 0 || total != available {
					return ErrConflict
				}
				if _, e := tx.ExecContext(ctx, "UPDATE collections SET public_revision=revision,public_title=title,public_description=description WHERE id=?", id); e != nil {
					return e
				}
				return audit(ctx, tx, actor, "collection.publish", id, rev)
			}
			rev++
			if _, e := tx.ExecContext(ctx, "UPDATE collections SET title=?,description=?,revision=? WHERE id=?", c.Title, c.Description, rev, id); e != nil {
				return e
			}
		}
		for i, asset := range c.Items {
			var ok int
			if e := tx.QueryRowContext(ctx, "SELECT 1 FROM media_assets a JOIN media_versions v ON v.id=a.published_version_id WHERE a.id=? AND "+publicAsset+" FOR SHARE", asset).Scan(&ok); e != nil {
				return e
			}
			if _, e := tx.ExecContext(ctx, "INSERT INTO collection_items(collection_id,revision,position,asset_id) VALUES(?,?,?,?)", id, rev, i+1, asset); e != nil {
				return e
			}
		}
		return audit(ctx, tx, actor, "collection.save", id, rev)
	})
	return id, err
}
func (s *Service) Collections(ctx context.Context, staff bool, keyword, category string) ([]Record, error) {
	if staff {
		return list(ctx, s.db, "SELECT id,title,description,revision,public_revision FROM collections ORDER BY title,id")
	}
	return list(ctx, s.db, "SELECT c.id,c.public_title title,c.public_description description,c.public_revision revision FROM collections c WHERE c.public_revision>0 AND EXISTS(SELECT 1 FROM collection_items i JOIN media_assets a ON a.id=i.asset_id JOIN media_versions v ON v.id=a.published_version_id WHERE i.collection_id=c.id AND i.revision=c.public_revision AND "+publicAsset+" AND (?='' OR IF(a.curated,a.catalog_category,a.category)=?) AND (LOCATE(?,c.public_title)>0 OR LOCATE(?,c.public_description)>0 OR LOCATE(?,a.title)>0 OR LOCATE(?,IF(a.curated,a.catalog_tags,a.tags))>0)) ORDER BY c.public_title,c.id", category, category, keyword, keyword, keyword, keyword)
}
func (s *Service) Collection(ctx context.Context, id string, staff bool) (Record, error) {
	rev := "public_revision"
	title := "public_title"
	desc := "public_description"
	if staff {
		rev = "revision"
		title = "title"
		desc = "description"
	}
	var name, description string
	var revision, public int64
	if e := s.db.QueryRowContext(ctx, "SELECT "+title+","+desc+","+rev+",public_revision FROM collections WHERE id=?", id).Scan(&name, &description, &revision, &public); e != nil {
		return nil, e
	}
	items, e := list(ctx, s.db, "SELECT i.position,IF("+publicAsset+",a.revision,NULL) asset_revision,IF("+publicAsset+",a.id,IF(?,i.asset_id,NULL)) asset_id,IF("+publicAsset+",a.title,NULL) title,IF("+publicAsset+",v.id,NULL) version_id,IF("+publicAsset+",v.playback_resource_id,NULL) playback_resource_id FROM collection_items i LEFT JOIN media_assets a ON a.id=i.asset_id LEFT JOIN media_versions v ON v.id=a.published_version_id WHERE i.collection_id=? AND i.revision=? ORDER BY i.position", staff, id, revision)
	if e != nil {
		return nil, e
	}
	if !staff {
		found := false
		for _, item := range items {
			if item["version_id"] != nil {
				found = true
				break
			}
		}
		if !found {
			return nil, sql.ErrNoRows
		}
	}
	return Record{"id": id, "title": name, "description": description, "items": items, "revision": revision, "public_revision": public}, nil
}
func (s *Service) Assets(ctx context.Context) ([]Record, error) {
	return list(ctx, s.db, "SELECT a.id,a.title,a.revision,a.catalog_category,a.catalog_tags,COALESCE((SELECT GROUP_CONCAT(x.term_id ORDER BY x.term_id) FROM asset_terms x WHERE x.asset_id=a.id),'') term_ids,v.playback_resource_id FROM media_assets a JOIN media_versions v ON v.id=a.published_version_id WHERE "+publicAsset+" ORDER BY a.title,a.id")
}
func (s *Service) Pending(ctx context.Context) ([]Record, error) {
	return list(ctx, s.db, "SELECT a.id,a.title,a.revision,v.id version_id,v.playback_resource_id,v.version_no,v.review_note,u.nickname provider,a.rights_source,v.created_at_ms submitted_at_ms,IF(v.size_bytes>0,v.size_bytes,v.expected_size_bytes) size_bytes,v.duration_ms,v.status FROM media_versions v JOIN media_assets a ON a.id=v.asset_id JOIN users u ON u.id=a.owner_id WHERE v.lifecycle='pending' AND NOT v.blocked AND a.publication_status='published' AND a.deleted_at_ms IS NULL AND NOT a.playback_blocked ORDER BY v.created_at_ms,v.id")
}
