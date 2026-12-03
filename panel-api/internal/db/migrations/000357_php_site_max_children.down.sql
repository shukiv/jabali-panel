ALTER TABLE domains
  DROP COLUMN php_max_children;
ALTER TABLE hosting_packages
  DROP COLUMN fpm_site_max_children;
