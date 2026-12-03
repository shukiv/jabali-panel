-- GH #2680 follow-up: admin override of the per-site PHP-FPM worker cap.
-- hosting_packages.fpm_site_max_children: 0 = the default rule (half the
-- account's pm_max_children, at least 2); >0 = the cap every site of an
-- account on this package gets (the agent clamps it to the pool total).
ALTER TABLE hosting_packages
  ADD COLUMN fpm_site_max_children INT UNSIGNED NOT NULL DEFAULT 0;
-- domains.php_max_children: admin-only per-domain site cap. NULL = follow the
-- package value, then the default rule.
ALTER TABLE domains
  ADD COLUMN php_max_children INT UNSIGNED NULL DEFAULT NULL;
