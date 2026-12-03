-- Apply sql/init.sql first to create the two new tables. Safe to rerun.
SET @ddl = IF(EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='room_members' AND column_name='membership_version'),'SELECT 1','ALTER TABLE room_members ADD COLUMN membership_version BIGINT NOT NULL DEFAULT 1');
PREPARE membership_upgrade FROM @ddl;
EXECUTE membership_upgrade;
DEALLOCATE PREPARE membership_upgrade;
ALTER TABLE room_events MODIFY actor_id CHAR(36) CHARACTER SET ascii COLLATE ascii_general_ci NULL;
