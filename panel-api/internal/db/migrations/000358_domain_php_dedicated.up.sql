-- GH #2680 phase 2: admin opt-in dedicated PHP-FPM master per site. 0 = the
-- domain runs as a section of its account's pool (the default). NULL CPU
-- quota = the default cap (half the account's CPU quota, 100 when unlimited).
ALTER TABLE domains
  ADD COLUMN php_dedicated TINYINT(1) NOT NULL DEFAULT 0,
  ADD COLUMN php_cpu_quota_percent INT UNSIGNED NULL DEFAULT NULL;
