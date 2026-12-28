-- GH #2846: publish a subdomain's DNS records in its parent's zone.
-- Storage does not change: the subdomain keeps its own dns_zones and
-- dns_records rows. Only publishing moves.

-- Server default for NEW domains.
ALTER TABLE server_settings
    ADD COLUMN dns_subdomain_in_parent_zone TINYINT(1) NOT NULL DEFAULT 0;

-- Per domain: NULL = Default (follow the server setting), 1 = Yes, 0 = No.
ALTER TABLE domains
    ADD COLUMN dns_in_parent_zone TINYINT(1) NULL DEFAULT NULL;

-- Where this zone's records are LIVE: NULL = in its own PowerDNS zone; set =
-- in that zone's push, and its own PowerDNS zone has been removed.
ALTER TABLE dns_zones
    ADD COLUMN published_in_zone_id CHAR(26) NULL DEFAULT NULL;

-- DML last: existing domains keep their own zone until someone switches them.
UPDATE domains SET dns_in_parent_zone = 0;
