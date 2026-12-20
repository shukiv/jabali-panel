ALTER TABLE crs_rule_exclusions
  DROP COLUMN user_agent,
  DROP COLUMN ua_match,
  DROP COLUMN arg_name,
  DROP COLUMN arg_prefix,
  DROP COLUMN expires_at;
