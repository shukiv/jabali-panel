-- A package's PHP worker cap (fpm_max_children_cap) is 1 to 2000. A stored 0
-- skipped the cap, so the panel now refuses 0 and reads an old 0 as the default
-- 20. Store 20 in those rows, admin and reseller packages alike (a reseller
-- package keeps the cap of its base), so an edit of such a package is not
-- refused for a field the admin did not touch.
UPDATE hosting_packages SET fpm_max_children_cap = 20 WHERE fpm_max_children_cap = 0;
