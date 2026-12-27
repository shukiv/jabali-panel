-- Before migrating down, set every domain to No and wait one reconcile tick, so no subdomain is still merged into its parent zone.
ALTER TABLE dns_zones DROP COLUMN published_in_zone_id;
ALTER TABLE domains DROP COLUMN dns_in_parent_zone;
ALTER TABLE server_settings DROP COLUMN dns_subdomain_in_parent_zone;
