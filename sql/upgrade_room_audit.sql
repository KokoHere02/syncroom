-- Run after init.sql on an existing installation.
SET @upgrade_room_audit = IF(EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'media_events' AND column_name = 'target_room_id'), 'SELECT 1', 'ALTER TABLE media_events ADD COLUMN target_room_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL');
PREPARE upgrade_room_audit FROM @upgrade_room_audit;
EXECUTE upgrade_room_audit;
DEALLOCATE PREPARE upgrade_room_audit;

SET @upgrade_room_fk = IF(EXISTS(SELECT 1 FROM information_schema.key_column_usage WHERE table_schema = DATABASE() AND table_name = 'media_events' AND column_name = 'target_room_id' AND referenced_table_name = 'rooms'), 'SELECT 1', 'ALTER TABLE media_events ADD CONSTRAINT fk_media_event_room FOREIGN KEY (target_room_id) REFERENCES rooms(id)');
PREPARE upgrade_room_fk FROM @upgrade_room_fk;
EXECUTE upgrade_room_fk;
DEALLOCATE PREPARE upgrade_room_fk;
