SET @ddl = IF(EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='rooms' AND column_name='invite_valid_hours'),'SELECT 1','ALTER TABLE rooms ADD COLUMN invite_valid_hours INT NOT NULL DEFAULT 24 CHECK (invite_valid_hours BETWEEN 1 AND 720)');
PREPARE invite_upgrade FROM @ddl;
EXECUTE invite_upgrade;
DEALLOCATE PREPARE invite_upgrade;
SET @ddl = IF(EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='rooms' AND column_name='invite_max_uses'),'SELECT 1','ALTER TABLE rooms ADD COLUMN invite_max_uses INT NOT NULL DEFAULT 0 CHECK (invite_max_uses >= 0)');
PREPARE invite_upgrade FROM @ddl;
EXECUTE invite_upgrade;
DEALLOCATE PREPARE invite_upgrade;
