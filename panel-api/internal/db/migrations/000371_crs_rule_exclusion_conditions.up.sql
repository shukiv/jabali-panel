-- Add optional request conditions and an expiry to operator CRS exclusions. Existing rows retain empty conditions and no expiry, preserving their current scope and lifetime.
ALTER TABLE crs_rule_exclusions
  ADD COLUMN user_agent VARCHAR(128) NOT NULL DEFAULT '',
  ADD COLUMN ua_match VARCHAR(8) NOT NULL DEFAULT '',
  ADD COLUMN arg_name VARCHAR(64) NOT NULL DEFAULT '',
  ADD COLUMN arg_prefix VARCHAR(256) NOT NULL DEFAULT '',
  ADD COLUMN expires_at DATETIME NULL;
