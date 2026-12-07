package operations

import (
	"context"
	"database/sql"
	"errors"
	_ "github.com/go-sql-driver/mysql"
	"os"
	"testing"
)

func TestRoomDispositionReplaysOriginalReason(t *testing.T) {
	dsn := os.Getenv("SYNCROOM_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires disposable MySQL schema")
	}
	db, e := sql.Open("mysql", dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	s := New(db, 1024, 3)
	ctx := context.Background()
	id, room, reporter, admin := uuid(), uuid(), uuid(), uuid()
	_, e = db.Exec("INSERT INTO reports(id,reporter,operation_id,kind,target_id,title,reason,detail,created_at_ms) VALUES(?,?,?,'room',?,'测试房间','abuse','测试材料',0)", id, reporter, uuid(), room)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Decide(ctx, admin, "admin", id, Decision{Revision: 1, Action: "claim"}, nil); e != nil {
		t.Fatal(e)
	}
	attempts := 0
	lost := errors.New("simulated lost receipt")
	end := func(ctx context.Context, target, actor, operation, reason string) error {
		attempts++
		if target != room || actor != admin || operation != id || reason != "已核查" {
			t.Fatal("room disposition changed on retry")
		}
		if attempts == 1 {
			return lost
		}
		return nil
	}
	decision := Decision{Revision: 2, Action: "end", Note: "已核查", Outcome: "房间已结束"}
	if _, e = s.Decide(ctx, admin, "admin", id, decision, end); !errors.Is(e, lost) {
		t.Fatal(e)
	}
	decision.Note = "重试时改变的说明"
	decision.Outcome = "不同结论"
	if _, e = s.Decide(ctx, admin, "admin", id, decision, end); e != nil {
		t.Fatal(e)
	}
	reports, e := s.Reports(ctx, reporter, false, id, nil)
	if e != nil || len(reports) != 1 || reports[0]["status"] != "closed" || reports[0]["outcome"] != "房间已结束" || reports[0]["detail"] != nil {
		t.Fatal("reporter receipt", reports, e)
	}
	history, e := s.ReportHistory(ctx, id, false)
	if e != nil || len(history) != 2 || history[1]["note"] != nil {
		t.Fatal("public history", history, e)
	}
}
func TestShanghaiDayBoundary(t *testing.T) {
	const before = int64(86399999 - 28800000)
	if Midnight(before) != -28800000 || Midnight(before+1) != before+1 {
		t.Fatal("Shanghai midnight")
	}
}
