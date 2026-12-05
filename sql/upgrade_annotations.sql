CREATE TABLE IF NOT EXISTS room_annotation_changes (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    media_version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    annotation_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    author_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    seq BIGINT NOT NULL,
    revision BIGINT NOT NULL,
    at_ms BIGINT NOT NULL,
    deleted BOOLEAN NOT NULL,
    annotation JSON NOT NULL,
    PRIMARY KEY (room_id, seq),
    UNIQUE KEY annotation_revision (room_id, annotation_id, revision),
    KEY annotation_delta (room_id, media_version_id, seq),
    KEY annotation_time (room_id, media_version_id, at_ms, annotation_id),
    FOREIGN KEY (room_id) REFERENCES rooms(id),
    FOREIGN KEY (media_version_id) REFERENCES media_versions(id),
    FOREIGN KEY (author_id) REFERENCES users(id)
) ENGINE=InnoDB;
