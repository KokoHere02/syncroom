package operations

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"syncroom/internal/platformconfig"
)

type Rules struct {
	Revision int64 `json:"revision"`
	Capacity int   `json:"room_capacity"`
	Rooms    int   `json:"owner_rooms"`
	Hours    int   `json:"invite_hours"`
	File     int64 `json:"file_bytes"`
	Storage  int64 `json:"storage_bytes"`
}

func (s *Service) Rules(ctx context.Context) (Rules, error) {
	var revision int64
	var raw []byte
	if e := s.db.QueryRowContext(ctx, "SELECT revision,value FROM configs WHERE name=?", platformconfig.RulesName).Scan(&revision, &raw); e != nil {
		return Rules{}, e
	}
	config, e := platformconfig.DecodeRules(raw)
	if e != nil {
		return Rules{}, e
	}
	r := Rules{
		Revision: revision,
		Capacity: int(config.RoomCapacity),
		Rooms:    int(config.OwnerRooms),
		Hours:    int(config.InviteHours),
		File:     config.FileBytes,
		Storage:  config.StorageBytes,
	}
	if r.File == 0 {
		r.File = s.fileLimit
	}
	if r.Rooms == 0 {
		r.Rooms = s.ownerLimit
	}
	return r, nil
}

const usage = " FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE v.expected_size_bytes>0 AND v.storage_state<>'released'"
const amounts = "COALESCE(SUM(IF(v.status='ready',v.expected_size_bytes,0)),0) used_bytes,COALESCE(SUM(IF(v.status<>'ready',v.expected_size_bytes,0)),0) reserved_bytes"

func (s *Service) Usage(ctx context.Context, user string) (Record, error) {
	rows, e := list(ctx, s.db, "SELECT "+amounts+usage+" AND a.owner_id=?", user)
	if e != nil {
		return nil, e
	}
	r, e := s.Rules(ctx)
	if e != nil {
		return nil, e
	}
	rows[0]["storage_bytes"] = r.Storage
	rows[0]["file_bytes"] = r.File
	return rows[0], nil
}
func (s *Service) ChangeRules(ctx context.Context, actor string, r Rules, preview bool) (Record, error) {
	if r.Capacity < 0 || r.Capacity > 100000 || r.Rooms < 1 || r.Rooms > 100000 || r.Hours < 1 || r.Hours > 720 || r.File < 1 || r.File > 10000*(8<<20) || r.Storage < 0 || r.Storage > 1<<53-1 {
		return nil, ErrInput
	}
	encoded, e := platformconfig.EncodeRules(platformconfig.Rules{
		RoomCapacity: int32(r.Capacity),
		OwnerRooms:   int32(r.Rooms),
		InviteHours:  int32(r.Hours),
		FileBytes:    r.File,
		StorageBytes: r.Storage,
	})
	if e != nil {
		return nil, e
	}
	var impact Record
	err := s.write(ctx, func(tx *sql.Tx) error {
		var rev int64
		if e := tx.QueryRowContext(ctx, "SELECT revision FROM configs WHERE name=? FOR UPDATE", platformconfig.RulesName).Scan(&rev); e != nil {
			return e
		}
		if rev != r.Revision {
			return ErrConflict
		}
		rows, e := list(ctx, tx, "SELECT (SELECT COUNT(*) FROM rooms WHERE status='active' AND ?>0 AND capacity>?) rooms_over_capacity,(SELECT COUNT(*) FROM (SELECT owner_id FROM rooms WHERE status='active' GROUP BY owner_id HAVING COUNT(*)>?) t) owners_over_rooms,(SELECT COUNT(*) FROM (SELECT a.owner_id "+usage+" GROUP BY a.owner_id HAVING ?>0 AND SUM(v.expected_size_bytes)>?) t) owners_over_storage,(SELECT COUNT(*) "+usage+" AND v.expected_size_bytes>?) files_over_limit", r.Capacity, r.Capacity, r.Rooms, r.Storage, r.Storage, r.File)
		if e != nil {
			return e
		}
		impact = rows[0]
		if preview {
			return nil
		}
		result, e := tx.ExecContext(ctx, "UPDATE configs SET value=?,revision=revision+1,updated_at_ms=? WHERE name=? AND revision=?", encoded, time.Now().UnixMilli(), platformconfig.RulesName, rev)
		if e != nil {
			return e
		}
		affected, e := result.RowsAffected()
		if e != nil {
			return e
		}
		if affected != 1 {
			return ErrConflict
		}
		return audit(ctx, tx, actor, "rules.update", "platform", r)
	})
	return impact, err
}

const day = int64(86400000)

func Midnight(ms int64) int64 { return (ms+28800000)/day*day - 28800000 }

const stocks = "SELECT (SELECT COUNT(*) FROM users WHERE status='active') users_count,(SELECT COUNT(*) FROM rooms WHERE status='active') rooms_count,(SELECT COUNT(*) FROM media_assets WHERE deleted_at_ms IS NULL AND peer_room_id IS NULL) videos_count," + amounts + usage

func (s *Service) Snapshot(ctx context.Context) error {
	now := time.Now().UnixMilli()
	_, e := s.db.ExecContext(ctx, "INSERT INTO platform_daily(day_start_ms,captured_at_ms,users_count,rooms_count,videos_count,used_bytes,reserved_bytes) SELECT ?,?,z.* FROM ("+stocks+") z ON DUPLICATE KEY UPDATE captured_at_ms=VALUES(captured_at_ms),users_count=VALUES(users_count),rooms_count=VALUES(rooms_count),videos_count=VALUES(videos_count),used_bytes=VALUES(used_bytes),reserved_bytes=VALUES(reserved_bytes)", Midnight(now), now)
	return e
}
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for {
		if e := s.Snapshot(ctx); e != nil && ctx.Err() == nil {
			slog.Warn("platform statistics snapshot deferred")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func (s *Service) Stats(ctx context.Context, from, to int64) (Record, error) {
	now := time.Now().UnixMilli()
	if from == 0 && to == 0 {
		to = Midnight(now) + day
		from = to - 7*day
	}
	if from < 0 || to <= from || to-from > 31*day || Midnight(from) != from || Midnight(to) != to {
		return nil, ErrInput
	}
	current, e := list(ctx, s.db, stocks)
	if e != nil {
		return nil, e
	}
	queues, e := list(ctx, s.db, "SELECT (SELECT COUNT(*) FROM reports WHERE status IN ('open','processing','ending')) pending_reports,(SELECT MIN(created_at_ms) FROM reports WHERE status='open') oldest_report_ms,(SELECT COUNT(*) FROM media_versions WHERE storage_state='cleanup') pending_cleanup,(SELECT COALESCE(SUM(v.size_bytes),0) FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE v.expected_size_bytes=0 AND v.status='ready' AND a.peer_room_id IS NULL AND a.deleted_at_ms IS NULL) shared_bytes,(SELECT COUNT(*) FROM media_assets WHERE publication_status='published' AND deleted_at_ms IS NULL AND peer_room_id IS NULL) published_count,(SELECT COUNT(*) FROM media_versions v JOIN media_assets a ON a.id=v.asset_id WHERE v.status='ready' AND a.deleted_at_ms IS NULL AND a.peer_room_id IS NULL) ready_versions")
	if e != nil {
		return nil, e
	}
	daily := []Record{}
	byDay := map[int64]Record{}
	for t := from; t < to; t += day {
		r := Record{"day_start_ms": t, "snapshot": nil}
		daily = append(daily, r)
		byDay[t] = r
	}
	for _, metric := range []struct{ name, table, column, aggregate, filter string }{
		{"registered", "users", "created_at_ms", "COUNT(*)", "1"}, {"rooms_created", "rooms", "created_at_ms", "COUNT(*)", "1"}, {"rooms_ended", "rooms", "ended_at_ms", "COUNT(*)", "1"}, {"rooms_active", "room_events", "created_at_ms", "COUNT(DISTINCT room_id)", "(event_type LIKE 'playback.%' OR event_type LIKE '%annotation%' OR event_type LIKE '%message%' OR event_type LIKE '%media.changed%')"}, {"versions", "media_versions v JOIN media_assets a ON a.id=v.asset_id", "v.created_at_ms", "COUNT(*)", "a.peer_room_id IS NULL"}, {"failed", "media_versions", "failed_at_ms", "COUNT(*)", "1"}, {"reported", "reports", "created_at_ms", "COUNT(*)", "1"}, {"closed", "reports", "closed_at_ms", "COUNT(*)", "1"}} {
		for _, r := range daily {
			r[metric.name] = 0
		}
		c := metric.column
		rows, e := s.db.QueryContext(ctx, "SELECT FLOOR(("+c+"+28800000)/86400000)*86400000-28800000 bucket,"+metric.aggregate+" FROM "+metric.table+" WHERE "+c+">=? AND "+c+"<? AND "+metric.filter+" GROUP BY bucket", from, to)
		if e != nil {
			return nil, e
		}
		for rows.Next() {
			var t, n int64
			if e = rows.Scan(&t, &n); e != nil {
				rows.Close()
				return nil, e
			}
			byDay[t][metric.name] = n
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return nil, e
		}
	}
	snapshots, e := list(ctx, s.db, "SELECT * FROM platform_daily WHERE day_start_ms>=? AND day_start_ms<?", from, to)
	if e != nil {
		return nil, e
	}
	for _, r := range snapshots {
		if t, ok := r["day_start_ms"].(int64); ok && byDay[t] != nil {
			byDay[t]["snapshot"] = r
		}
	}
	return Record{"current": current[0], "queue": queues[0], "days": daily, "from_ms": from, "to_ms": to, "timezone": "Asia/Shanghai", "generated_at_ms": now}, nil
}
