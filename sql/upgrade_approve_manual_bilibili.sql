-- 手动导入的 B 站资源视为人工审核通过：按最近一次导入审计的操作人回填历史待审记录。
UPDATE learning_resources r
JOIN (
  SELECT r2.id,
         (SELECT a.actor
            FROM operation_audit a
           WHERE a.action = 'learning_resource.import_bilibili'
             AND JSON_CONTAINS(a.details, JSON_QUOTE(r2.external_id), '$.external_ids')
           ORDER BY a.at_ms DESC, a.id DESC
           LIMIT 1) AS import_actor
    FROM learning_resources r2
   WHERE r2.provider = 'bilibili' AND r2.review_status = 'pending'
) m ON m.id = r.id
SET r.review_status = 'approved',
    r.review_note = '手动导入，视为人工审核通过',
    r.reviewed_by = m.import_actor,
    r.reviewed_at_ms = UNIX_TIMESTAMP() * 1000,
    r.updated_at_ms = UNIX_TIMESTAMP() * 1000,
    r.revision = r.revision + 1
WHERE r.provider = 'bilibili'
  AND r.review_status = 'pending'
  AND m.import_actor IS NOT NULL;
