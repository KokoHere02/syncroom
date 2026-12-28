-- 去掉 B 站学习资源标题末尾的分 P 后缀“ · Pn”，分集信息由 episode_title/item_key 表达。
-- 可重复执行；执行前建议备份 learning_resources 与 playback_resources。
UPDATE learning_resources
SET title = TRIM(REGEXP_REPLACE(title, ' · P[0-9]+$', ''))
WHERE provider = 'bilibili'
  AND title REGEXP ' · P[0-9]+$';

UPDATE playback_resources
SET title = TRIM(REGEXP_REPLACE(title, ' · P[0-9]+$', ''))
WHERE title REGEXP ' · P[0-9]+$';

UPDATE playback_resource_origins
SET collection_title = TRIM(REGEXP_REPLACE(collection_title, ' · P[0-9]+$', ''))
WHERE collection_title REGEXP ' · P[0-9]+$';
