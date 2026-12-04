CREATE TABLE IF NOT EXISTS room_messages (
    room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    seq BIGINT NOT NULL,
    actor_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL,
    command_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL,
    media_version_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL,
    created_at_ms BIGINT NOT NULL,
    message JSON NOT NULL,
    PRIMARY KEY (room_id, seq),
    UNIQUE KEY message_command (room_id, actor_id, command_id),
    KEY message_rate (room_id, actor_id, created_at_ms),
    FOREIGN KEY (room_id) REFERENCES rooms(id) ON DELETE CASCADE,
    FOREIGN KEY (actor_id) REFERENCES users(id),
    FOREIGN KEY (media_version_id) REFERENCES media_versions(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;
