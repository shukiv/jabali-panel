-- Reseller package ownership is database-enforced: derived packages reference
-- admin bases, ownership is immutable, and users can only use their reseller's
-- package. The user triggers backstop every package assignment writer.
-- owner_key is a plain column kept by the insert trigger because MariaDB refuses
-- generated columns over owner_reseller_id (error 1901).
-- Keep each SIGNAL MESSAGE_TEXT synchronized with repository trigger message constants.

ALTER TABLE hosting_packages
    ADD COLUMN owner_reseller_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NULL,
    ADD COLUMN base_package_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NULL,
    ADD COLUMN owner_key CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
    ADD KEY ix_packages_base (base_package_id),
    ADD CONSTRAINT fk_packages_owner FOREIGN KEY (owner_reseller_id) REFERENCES users (id) ON DELETE RESTRICT,
    ADD CONSTRAINT fk_packages_base FOREIGN KEY (base_package_id) REFERENCES hosting_packages (id) ON DELETE RESTRICT,
    ADD CONSTRAINT ck_packages_owner_base CHECK ((owner_reseller_id IS NULL) = (base_package_id IS NULL));

ALTER TABLE hosting_packages
    DROP INDEX ux_packages_name,
    ADD UNIQUE KEY ux_packages_owner_name (owner_key, name);

-- MESSAGE_TEXT must match repository.triggerBaseNotAdminPackage.
CREATE TRIGGER trg_packages_derived_insert
  BEFORE INSERT ON hosting_packages
  FOR EACH ROW
  BEGIN
    SET NEW.owner_key = IFNULL(NEW.owner_reseller_id, '');
    IF NEW.owner_reseller_id IS NOT NULL AND NOT EXISTS (
      SELECT 1 FROM hosting_packages p WHERE p.id = NEW.base_package_id AND p.owner_reseller_id IS NULL
    ) THEN
      SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'reseller package base must be an admin package';
    END IF;
  END;

-- MESSAGE_TEXT must match repository.triggerResellerPackageImmutable.
CREATE TRIGGER trg_packages_owner_immutable
  BEFORE UPDATE ON hosting_packages
  FOR EACH ROW
  BEGIN
    IF NOT (OLD.owner_reseller_id <=> NEW.owner_reseller_id) OR NOT (OLD.base_package_id <=> NEW.base_package_id) OR NOT (OLD.owner_key <=> NEW.owner_key) THEN
      SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'reseller package ownership is immutable';
    END IF;
  END;

-- MESSAGE_TEXT must match repository.triggerPackageOwnerMismatch.
CREATE TRIGGER trg_users_package_owner_insert
  BEFORE INSERT ON users
  FOR EACH ROW
  BEGIN
    DECLARE v CHAR(26);
    IF NEW.package_id IS NOT NULL THEN
      SET v = (SELECT owner_reseller_id FROM hosting_packages WHERE id = NEW.package_id);
      IF v IS NOT NULL AND NOT (v <=> NEW.parent_user_id) THEN
        SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'package owner does not match user parent';
      END IF;
    END IF;
  END;

CREATE TRIGGER trg_users_package_owner_update
  BEFORE UPDATE ON users
  FOR EACH ROW
  BEGIN
    DECLARE v CHAR(26);
    IF NEW.package_id IS NOT NULL THEN
      SET v = (SELECT owner_reseller_id FROM hosting_packages WHERE id = NEW.package_id);
      IF v IS NOT NULL AND NOT (v <=> NEW.parent_user_id) THEN
        SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'package owner does not match user parent';
      END IF;
    END IF;
  END;
