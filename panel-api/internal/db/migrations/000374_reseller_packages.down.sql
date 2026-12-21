-- A refused down leaves version 373 dirty with the schema unchanged.
-- Run `jabali migrate force 374` before retrying.
DROP PROCEDURE IF EXISTS refuse_reseller_package_down;
CREATE PROCEDURE refuse_reseller_package_down()
BEGIN
  IF EXISTS (SELECT 1 FROM hosting_packages WHERE owner_reseller_id IS NOT NULL) THEN
    SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'cannot remove reseller package schema while reseller packages exist';
  END IF;
END;
CALL refuse_reseller_package_down();
DROP PROCEDURE refuse_reseller_package_down;

DROP TRIGGER IF EXISTS trg_users_package_owner_update;
DROP TRIGGER IF EXISTS trg_users_package_owner_insert;
DROP TRIGGER IF EXISTS trg_packages_owner_immutable;
DROP TRIGGER IF EXISTS trg_packages_derived_insert;
ALTER TABLE hosting_packages
    DROP CONSTRAINT ck_packages_owner_base,
    DROP FOREIGN KEY fk_packages_owner,
    DROP FOREIGN KEY fk_packages_base,
    DROP INDEX ix_packages_base,
    DROP INDEX ux_packages_owner_name,
    DROP COLUMN owner_key,
    DROP COLUMN base_package_id,
    DROP COLUMN owner_reseller_id,
    ADD UNIQUE KEY ux_packages_name (name);
