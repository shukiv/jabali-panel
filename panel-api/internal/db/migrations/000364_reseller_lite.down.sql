-- Reverse reseller lite L1a.
DROP TABLE IF EXISTS reseller_packages;
DROP TABLE IF EXISTS reseller_quotas;

ALTER TABLE users DROP FOREIGN KEY fk_users_parent;
ALTER TABLE users DROP KEY ix_users_parent_user_id;
ALTER TABLE users DROP COLUMN parent_user_id;
ALTER TABLE users DROP COLUMN is_reseller;
