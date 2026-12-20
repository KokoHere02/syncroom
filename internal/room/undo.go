package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"syncroom/internal/room/roomdb"
)

type historyStep struct {
	Seq      int64  `json:"seq"`
	Revision int64  `json:"revision"`
	Kind     string `json:"kind"`
	Conflict bool   `json:"conflict"`
}

func historyCandidate(ctx context.Context, q *roomdb.Queries, r roomdb.Room, actor, state string) (*historyStep, roomdb.AnnotationCandidateRow, error) {
	blocked := "blockedUndo"
	if state == "undone" {
		blocked = "blockedRedo"
	}
	op, err := q.AnnotationCandidate(ctx, roomdb.AnnotationCandidateParams{RoomID: r.ID, PlaybackResourceID: r.PlaybackResourceID, ActorID: actor, StackState: state, BlockedState: blocked})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, op, nil
	}
	if err != nil {
		return nil, op, err
	}
	head, err := q.AnnotationHead(ctx, roomdb.AnnotationHeadParams{RoomID: r.ID, AnnotationID: op.AnnotationID})
	return &historyStep{op.Seq, head.Revision, op.Kind, op.State != state || (actor != r.OwnerID && actor != head.AuthorID)}, op, err
}
func restoreAnnotation(ctx context.Context, q *roomdb.Queries, r roomdb.Room, actor string, c Command, ack *Ack) (string, any, error) {
	stack, next := "applied", "undone"
	if c.Type == "annotation.redo" {
		stack, next = next, stack
	}
	step, op, err := historyCandidate(ctx, q, r, actor, stack)
	if err != nil {
		return "", nil, err
	}
	if step == nil || step.Seq != c.OperationSeq || step.Revision != c.ExpectedRevision {
		return "", nil, errRevision
	}
	transition := roomdb.SetOperationStateParams{State: next, RoomID: r.ID, Seq: step.Seq}
	if step.Conflict {
		transition.State = "discarded"
		return "annotation.history.changed", nil, q.SetOperationState(ctx, transition)
	}
	head, err := q.AnnotationHead(ctx, roomdb.AnnotationHeadParams{RoomID: r.ID, AnnotationID: op.AnnotationID})
	if err != nil {
		return "", nil, err
	}
	if actor != r.OwnerID && actor != head.AuthorID {
		return "", nil, ErrDenied
	}
	revision := op.OriginalRevision
	if c.Type == "annotation.undo" {
		revision--
	}
	restored := Annotation{ID: op.AnnotationID, Author: head.AuthorID}
	if revision > 0 {
		raw, err := q.DrawingAtRevision(ctx, roomdb.DrawingAtRevisionParams{RoomID: r.ID, AnnotationID: op.AnnotationID, Revision: revision})
		if err != nil {
			return "", nil, err
		}
		if err = json.Unmarshal(raw, &restored); err != nil {
			return "", nil, err
		}
	}
	restored.Revision = head.Revision + 1
	at := head.AtMs
	if restored.Drawing != nil {
		at = restored.Drawing.AtMS
	}
	raw, err := json.Marshal(restored)
	if err != nil {
		return "", nil, err
	}
	if err = q.AppendAnnotation(ctx, roomdb.AppendAnnotationParams{RoomID: r.ID, PlaybackResourceID: r.PlaybackResourceID, AnnotationID: op.AnnotationID, AuthorID: restored.Author, Seq: ack.Seq + 1, Revision: restored.Revision, AtMs: at, Deleted: restored.Drawing == nil, Annotation: raw}); err != nil {
		return "", nil, err
	}
	if err = q.SetOperationState(ctx, transition); err != nil {
		return "", nil, err
	}
	ack.AnnotationID, ack.Revision = op.AnnotationID, restored.Revision
	return "annotation.changed", map[string]any{"operation_seq": op.Seq, "direction": c.Type}, q.InvalidateForeignOperations(ctx, roomdb.InvalidateForeignOperationsParams{RoomID: r.ID, AnnotationID: op.AnnotationID, ActorID: actor})
}
