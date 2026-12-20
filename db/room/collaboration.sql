-- name: IndexQuestion :exec
INSERT INTO room_questions(room_id,seq,status) VALUES(?,?,?) ON DUPLICATE KEY UPDATE status=VALUES(status);
-- name: FilterQuestions :many
SELECT m.message FROM room_questions q JOIN room_messages m ON m.room_id=q.room_id AND m.seq=q.seq
WHERE q.room_id=? AND (q.status=sqlc.arg(state_filter) OR sqlc.arg(state_filter)='all') AND q.seq<sqlc.arg(before_seq)
ORDER BY q.seq DESC LIMIT 31;
-- name: RoomRequests :many
SELECT c.id,c.user_id,c.capability,c.state FROM capability_requests c
JOIN room_members m ON m.room_id=c.room_id AND m.user_id=c.user_id AND m.membership_version=c.membership_version AND m.status='active'
WHERE c.room_id=? AND (c.user_id=sqlc.arg(viewer) OR sqlc.arg(owner_view)=1)
AND (c.state='pending' OR (c.user_id=sqlc.arg(viewer) AND c.state='rejected' AND NOT EXISTS
(SELECT 1 FROM capability_requests later WHERE later.room_id=c.room_id AND later.user_id=c.user_id AND later.capability=c.capability AND later.membership_version=c.membership_version AND later.created_at_ms>c.created_at_ms)))
ORDER BY c.created_at_ms,c.id;
-- name: PendingRequest :one
SELECT id,room_id,user_id,membership_version,capability,state,created_at_ms FROM capability_requests WHERE room_id=? AND id=? AND state='pending';
-- name: NewRequest :exec
INSERT INTO capability_requests(id,room_id,user_id,membership_version,capability,state,created_at_ms) VALUES(?,?,?,?,?,'pending',?);
-- name: LastCapabilityRequest :one
SELECT state,created_at_ms FROM capability_requests WHERE room_id=? AND user_id=? AND membership_version=? AND capability=? ORDER BY created_at_ms DESC LIMIT 1;
-- name: DecideRequest :exec
UPDATE capability_requests SET state=? WHERE room_id=? AND id=?;
-- name: GrantedRequests :exec
UPDATE capability_requests SET state='approved' WHERE room_id=? AND user_id=? AND membership_version=? AND capability=? AND state='pending';
-- name: CloseRequests :exec
UPDATE capability_requests SET state='closed' WHERE room_id=? AND (user_id=sqlc.arg(member_filter) OR sqlc.arg(member_filter)='') AND state='pending';
-- name: RoomChatLimits :many
SELECT * FROM room_chat_limits WHERE room_id=? AND (user_id=sqlc.arg(viewer) OR sqlc.arg(owner_view)=1);
-- name: ChatLimit :one
SELECT muted,revision FROM room_chat_limits WHERE room_id=? AND user_id=?;
-- name: SaveChatLimit :exec
INSERT INTO room_chat_limits(room_id,user_id,muted,revision) VALUES(?,?,?,?) ON DUPLICATE KEY UPDATE muted=VALUES(muted),revision=VALUES(revision);
-- name: ClearOwnerMute :exec
UPDATE room_chat_limits SET muted=FALSE,revision=revision+1 WHERE room_id=? AND user_id=? AND muted=TRUE;
-- name: MessageBySeq :one
SELECT message FROM room_messages WHERE room_id=? AND seq=?;
-- name: SaveQuestionStatus :exec
UPDATE room_messages SET message=? WHERE room_id=? AND seq=?;
-- name: NewAnnotationOperation :exec
INSERT INTO annotation_operations(room_id,seq,playback_resource_id,actor_id,annotation_id,kind,state,original_revision) VALUES(?,?,?,?,?,?,'applied',?);
-- name: InvalidateForeignOperations :exec
UPDATE annotation_operations SET state=CASE WHEN state='applied' THEN 'blockedUndo' ELSE 'blockedRedo' END WHERE room_id=? AND annotation_id=? AND actor_id<>? AND state IN ('applied','undone');
-- name: DiscardRedo :exec
UPDATE annotation_operations SET state='discarded' WHERE room_id=? AND playback_resource_id=? AND actor_id=? AND state IN ('undone','blockedRedo');
-- name: AnnotationCandidate :one
SELECT o.seq,o.annotation_id,o.kind,o.original_revision,o.state
FROM annotation_operations o WHERE o.room_id=? AND o.playback_resource_id=? AND o.actor_id=? AND (o.state=sqlc.arg(stack_state) OR o.state=sqlc.arg(blocked_state))
ORDER BY CASE WHEN o.state IN ('undone','blockedRedo') THEN o.seq END ASC,o.seq DESC LIMIT 1;
-- name: SetOperationState :exec
UPDATE annotation_operations SET state=? WHERE room_id=? AND seq=?;
-- name: DrawingAtRevision :one
SELECT annotation FROM room_annotation_changes WHERE room_id=? AND annotation_id=? AND revision=?;
