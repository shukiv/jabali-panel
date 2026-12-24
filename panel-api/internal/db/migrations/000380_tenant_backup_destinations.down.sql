ALTER TABLE hosting_packages
  DROP COLUMN tenant_backup_destination_kinds;

DROP TABLE IF EXISTS user_backup_destinations;
