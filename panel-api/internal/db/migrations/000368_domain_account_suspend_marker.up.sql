ALTER TABLE domains
    ADD COLUMN account_suspended TINYINT(1) NOT NULL DEFAULT 0;

UPDATE domains d
JOIN users u ON u.id = d.user_id
SET d.account_suspended = 1
WHERE u.suspended = 1
  AND d.is_enabled = 0
  AND d.is_quota_suspended = 0;
