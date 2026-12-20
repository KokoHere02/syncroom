-- name: AnnotationHead :one
SELECT author_id, playback_resource_id, revision, deleted, at_ms FROM room_annotation_changes
WHERE room_id=? AND annotation_id=? ORDER BY revision DESC LIMIT 1;

-- name: AppendAnnotation :exec
INSERT INTO room_annotation_changes(room_id, playback_resource_id, annotation_id, author_id, seq, revision, at_ms, deleted, annotation)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: LiveAnnotations :many
SELECT seq, annotation FROM room_annotation_changes
WHERE room_id=? AND playback_resource_id=? AND seq>sqlc.arg(after_seq) AND seq<=sqlc.arg(through_seq)
ORDER BY seq LIMIT 128;

-- name: AnnotationDelta :many
SELECT seq, annotation FROM room_annotation_changes WHERE room_id=? AND playback_resource_id=?
AND seq>sqlc.arg(after_seq) AND seq<=sqlc.arg(through_seq) ORDER BY seq LIMIT 33;

-- name: AnnotationBaseline :many
SELECT a.seq, a.annotation FROM room_annotation_changes a
WHERE a.room_id=sqlc.arg(room_id) AND a.playback_resource_id=sqlc.arg(playback_resource_id)
AND a.seq>sqlc.arg(after_seq) AND a.seq<=sqlc.arg(through_seq) AND a.deleted=0
AND NOT EXISTS (SELECT 1 FROM room_annotation_changes b WHERE b.room_id=a.room_id
AND b.annotation_id=a.annotation_id AND b.revision>a.revision AND b.seq<=sqlc.arg(through_seq))
ORDER BY a.seq LIMIT 33;
