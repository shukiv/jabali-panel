=== Jabali Migrator ===
Contributors: jabali
Tags: migration, migrate, transfer
Requires at least: 5.6
Requires PHP: 7.4
Stable tag: 0.1.3
License: GPLv2 or later

Migrate this WordPress site into a Jabali panel with no SSH access. Generate a
one-time token; the Jabali panel pulls the database and files over an
authenticated REST API.

== Description ==
Secure token auth + ping/manifest/db-export/files-manifest/file endpoints under
/wp-json/jabali-migrator/v1/. DB exports include a completion marker so Jabali
can refuse failed or cut-off database transfers. Pairs with the Jabali panel's
WordPress-plugin migration flow.

== Changelog ==

= 0.1.3 =
* Preserve percent signs in the pure-PHP database export.
* Add completion and failure markers to database exports.

= 0.1.2 =
* files-archive: stream the whole tree as ONE gzip tarball (was file-by-file — very slow over the internet).

= 0.1.1 =
* db-export: pure-PHP \$wpdb fallback when php-fpm disables proc_open (mysqldump path 501'd on Jabali + hardened hosts).
= 0.1.0 =
* First cut: token auth, ping, manifest, db-export (mysqldump), file endpoints
  with realpath containment.
