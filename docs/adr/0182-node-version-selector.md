# ADR-0182: Node.js versions for apps (24 and 26 next to the system's 22)

**Date**: 2026-12-06
**Status**: Proposed
**Deciders**: shuki + Claude
**Supersedes**: ADR-0175's "Node version" decision (the host's Node 22 only)
**Related**: ADR-0175 (Node.js apps), ADR-0131 (Python Application Manager),
Discussion #2701.

## Context

ADR-0175 ran every Node.js app on the host's Node 22 LTS from NodeSource and
left "another major" for later, as an admin-installed addition. Users now ask
for newer majors (Discussion #2701): frameworks move their minimum Node
version forward, and Node 24 is the current LTS.

Constraints:

- NodeSource's apt repo installs one major per host, and the panel UI build
  and the webmail depend on that 22. A second major can't come from apt.
- Existing apps on 22 must not change: a new unit, env file or build marker
  would restart every Node.js app and run `npm ci` on all of them on the
  first pass after the update.
- The download is code that runs as every app owner. It must be verified the
  way Node.js signs its releases, not just fetched over HTTPS.

## Decision

- **Majors**: 22 stays the system's and can't be removed. The admin can add
  24 and 26 (an allowlist in code, `agentwire.NodeRuntimeMajors`, shared by
  the panel and the agent). Nothing else is offered.
- **Where**: `/opt/jabali/node/<major>/<version>/`, with `<major>/current` a
  symlink flipped atomically. The previous version is kept for running apps;
  older ones are pruned. Root-owned, 0755, no setuid bits, no group or other
  write.
- **Download and checks** (the agent, as root):
  - HTTPS to `nodejs.org` only; redirects to any other host are refused;
    connect and total timeouts; `SHASUMS256.txt` and its `.sig` capped at
    1 MiB, the tarball at 200 MiB, counted while streaming.
  - `SHASUMS256.txt.sig` is checked with `gpgv` against the Node.js release
    keys, embedded in the agent (from `nodejs/release-keys`). The signer's
    primary fingerprint must also be in a pinned list; a test pins the list
    to the committed key files.
  - The tarball's name must match the major and the host's architecture
    (x64, arm64), and its SHA-256 must match the verified SHASUMS line.
  - The tarball is a `.tar.gz` (Go's standard library reads it; xz is not on
    every host). A strict extractor allows only directories, regular files
    and relative symlinks that stay inside the tree.
  - Never a downgrade; never across majors.
- **Updates**: `jabali-node-runtime.timer` runs `jabali node version update`
  daily. Each installed major moves to its latest release, and only the apps
  on a major that changed restart (no rebuild: a patch keeps the ABI). With
  no major added, it does nothing and makes no network call. A failed run
  changes nothing and raises the `node.runtime.update.fail` event to the
  admins.
- **Admin**: Server Settings > Apps > Node.js Versions; `GET`, `POST`,
  `POST /update` and `DELETE /admin/node-versions`. An install or update runs
  in its own unit (`jabali-node-runtime-op.service`), because a download can
  outlast an HTTP request; the UI polls. The daily run counts as running too:
  while either runs, another start is refused, and a run that finds the lock
  taken is skipped without an alert. A run cut short (the agent restarted)
  leaves nothing behind for long: the next run clears its download and
  half-made tree. Remove is refused while any app is on
  the major: the panel names the apps from its rows, and the agent refuses
  too while a unit references the major. CLI: `jabali node version
  list|install|update|remove`.
- **Per app**: the major stays in `python_apps.python_version` (no
  migration). A new app picks 22 or an installed major; `PUT
  /python-apps/:id/node-version` (and `jabali python-app node-version`) moves
  an app, which rebuilds and restarts it on the next pass. A major other than
  22 is accepted only when the agent says it is installed; if the agent can't
  say, the request fails rather than guessing.
- **22 stays byte-identical**: an app on 22 keeps the same unit, env file and
  build marker as before. For another major the unit runs
  `/opt/jabali/node/<major>/current/bin/{node,npm}`, the env file sets `PATH`
  with that `bin` first (written after the tenant's own variables, so it
  wins, like `PORT`/`HOST`), builds run with the same `PATH`, and the build
  marker includes the major, so switching versions rebuilds.

## Consequences

- Apps can use the current LTS and the next major without Docker.
- A Node.js release-key rotation needs a Jabali update: until then an install
  or update fails with "signed by a key that is not pinned" and the admins are
  told. That is the intended failure mode.
- `gpgv` becomes a dependency of the agent's Node.js installs. It is priority
  "important" on Debian and the installer makes sure it is present.
- The agent reaches `nodejs.org` as root. The per-user egress firewall
  sorts traffic by tenant user and cgroup, so root's requests are expected to
  pass; this is to be confirmed on a server with the firewall enforced.
- A third major means adding it to the allowlist and shipping an update.
