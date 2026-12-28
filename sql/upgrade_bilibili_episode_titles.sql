-- 记录 B 站每个分 P 的独立标题，合集标题仍保留在 learning_resources.title。
-- 可重复执行；执行前仍建议备份 learning_resources。
SET @schema_name := DATABASE();
SET @has_episode_title := (
  SELECT COUNT(*)
  FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA = @schema_name
    AND TABLE_NAME = 'learning_resources'
    AND COLUMN_NAME = 'episode_title'
);
SET @statement := IF(
  @has_episode_title > 0,
  'SELECT 1',
  'ALTER TABLE learning_resources ADD COLUMN episode_title VARCHAR(255) NOT NULL DEFAULT '''' AFTER title'
);
PREPARE migration_statement FROM @statement;
EXECUTE migration_statement;
DEALLOCATE PREPARE migration_statement;
