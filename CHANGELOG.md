# Changelog

All notable changes to RepoMan. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and versions follow [Semantic Versioning](https://semver.org/).

## [1.11.1]

The first published release of the 1.11 series: 1.11.0 was held back because of the problem below. Everything listed under 1.11.0 is included.

### Fixed

- With many writes at once on a slow disk, some uploads and other changes could fail with "database is locked". Writes now
  queue inside the server and take turns.

## [1.11.0]

### Upgrade notes

- A server whose `repoman.db` is missing while `blobs/` holds files no longer starts. Before, it started empty.
- A Docker push is refused if the registry does not have a layer the image refers to.

### Added

- `repoman backup DIR` copies the database and every artifact while the server runs, and checks them. Repeat it with
  the same directory to copy only what is new.
- The database is copied to `backups/` in the data directory before the first start of a new version, now also with
  Docker, on Windows and for manual installs. The newest three copies stay.
- Saving a cleanup policy first says how many artifacts it would delete.
- The *Verify blob store* task also checks the database.

### Fixed

**Protection against data loss**

- The daily *Compact blob store* task deleted all content when the server ran with an empty or old database, for example
  because a volume was not mounted. It now stops if many files look unused, and always keeps those of the last seven days.
- Two servers could use the same data directory and delete each other's files. The second one now refuses to start.
- Uploads confirmed in the last moments before a power cut could be lost.
- Cleanup could delete a file that was downloaded or replaced while it ran, or a layer that a Docker push had just
  relied on. "Keep the newest versions" could pick the wrong ones among versions uploaded within the same second.

**Clients**

- Current versions of `huggingface_hub` could not download a whole model from a hosted Hugging Face repository.
- Downloading a whole Hugging Face model through a proxy failed: the first answer for a file could lack its ETag, and
  clients with Xet support tried to fetch large files from Hugging Face directly.

**Web UI**

- On phones, the Delete button of a package and the sizes on the Storage page were cut off.
- Deleting a package version says how many packages depend on it.
- Package details no longer show empty rows, and task results say "Nothing to delete" instead of listing zeros.
- *Delete unused files* asks for confirmation.

## [1.10.3]

Git LFS works, and storage quotas hold.

### Upgrade notes

- Quotas are now exact: an upload that does not fit is refused, where one last upload of any size used to get through. A repository
  that is over its quota already keeps its files.
- `npm install` and `npm audit` through a proxy or group now ask the upstream registry about known vulnerabilities. npm sends the
  names and versions of the installed packages for that; packages in the group's hosted repositories are left out.

### Added

- `npm audit` works through npm proxies and groups.

### Fixed

- Git LFS clients could not upload at all, nor download from repositories that need an account: they were told that no
  credentials were needed and kept retrying.
- A storage quota could be exceeded by a single large upload, or by several at the same time. This also covers Docker layers sent in
  parts and promotions.
- The APT and YUM repositories of a new installation had no index until the first upload, so `apt update` failed.
- Groups can no longer contain each other in a loop.
- A repository can no longer be named *new*: the web UI could not open it.
- New files need readable names: control characters and invalid UTF-8 are refused. Files stored earlier are still served.
- Browser and twine uploads no longer pass through `/tmp`, which is held in memory in the hardened container setup.
  They use the data directory, unless `TMPDIR` is set.
- Search results and the *Generate token* button are readable on phones.
- An address that does not exist shows "Page not found" instead of the dashboard, and pages for administrators say so.
- The anonymous access setting no longer promises browsing, which has always needed an account.
- Accessibility: page headings, keyboard scrolling of code samples, labels for action columns, and contrast.

### Security

- A line break in a requested address could forge lines in the access log.
- Error messages to clients no longer contain the address of an upstream or paths on the server. Both are in the server log.
- The user names *system* and *proxy* are reserved, as RepoMan's own files are exempt from quotas.

## [1.10.2]

Repository deletion recovers from repeated errors.

### Fixed

- Deleting a repository is tried again until everything is gone. After repeated errors it used to wait for the next start: it was
  reported as finished, and a new repository of the same name could show the files that were left.
- A repository that cannot be removed from its groups is no longer deleted; the error is reported instead.
- Deleting a Docker image or layer reports a server error instead of "manifest unknown" or success.

## [1.10.1]

Repository deletion on a busy server.

### Fixed

- Deleting a repository could stop with "database is locked" when something else was saved at the same moment. Its files stayed
  in search until the next start, although the deletion was reported as finished. Database transactions now wait their turn,
  and a failed step is tried again. A deletion that 1.10.0 left unfinished completes when 1.10.1 starts.

## [1.10.0]

A redesigned, calmer interface, and a server that stays fast with hundreds of thousands of artifacts.

### Upgrade notes

- The first start builds new indexes and totals: about 15 seconds per million artifacts. The database grows by about a quarter.
- `GET /api/repositories/{name}/components` and `/package` now list at most the newest 100 versions (and `/package` the first
  100 files) of each package, with the full counts next to them. `/package/versions` and `/package/files` page through all.
- `GET /api/users` returns at most 1000 users per request; use `offset` for more.
- Through a group, a file no member has now gives *502* instead of *404* while a proxy member's upstream is down.

### Added

- The sidebar collapses to icons, and the choice is remembered.
- The theme can follow the system again after picking light or dark (Light, Dark, System).
- The command palette (Ctrl+K or `/`) can search all artifacts for what you typed; it replaces the second search box in the header.
- Repository filters and sorting are part of the URL, so Back returns to the same list. Columns sort by their headers.
- The tab of a package page is part of the URL.
- Webhooks and notification channels can subscribe to promotions, bulk deletions and cache warming.
- The downloads and storage growth charts show the figures of the day under the pointer.
- The group form says when a group that is not private also serves private members. The documentation and the *Private*
  setting now describe this too; the behaviour is unchanged.
- *Verify blob store* reads every file and compares checksums, instead of only checking that files exist. Damaged cached files
  are downloaded again; damaged uploads can be repaired by uploading the same file again.
- Versions and files of a package can be filtered and are shown in pages.
- Docker tag lists and the catalog support paging (`?n=`, `?last=`).
- Users can be filtered by role, and long token lists have a filter and pages.

### Changed

- Lists of users, webhooks, channels, tokens and audit events are readable on phones without scrolling sideways.
- The repository wizard keeps what you typed when you go back, and shows problems on the fields themselves.
- New layout for the dashboard: key figures in one strip, downloads next to repository health, and only the setup steps still to do.
- Text on coloured badges and secondary text have more contrast, in light and dark mode.
- Versions, events and names on badges keep their own case (`2.0.0-rc1` was shown as `2.0.0-RC1`).
- The save bar of long forms appears only while there are unsaved changes.
- The storage page lists repositories in pages.
- Much faster on large servers. With 600,000 artifacts: searching `version:` or `uploader:` without a match 380 → 1 ms, a
  group's components 310 → 10 ms, opening a large Maven group in Browse 545 → 57 ms, the dashboard after a change 457 → 64 ms.
- Deleting a repository returns at once; a large one is emptied in the background, while uploads and downloads continue.
- Simultaneous uploads to an APT or YUM repository share index rebuilds, and deleting npm packages updates only those packages.
- Checksums other than SHA-256 are computed once and kept, instead of on every view of a package.
- Webhooks and notification channels each have their own bounded queue, so one that hangs no longer delays the others.
- The web UI now uses React 19 and Mantine 9.

### Fixed

- With redeploy off, several simultaneous uploads of the same file could all be accepted. Now exactly one is.
- When an upstream was down, groups and npm proxies answered "not found" for files they could not look up. They now report the outage.
- A problem in one repository stopped the cleanup of all repositories after it.
- Uploaded files are flushed to disk before they are recorded, so a power cut cannot leave an artifact with empty content.
- Saving a repository's Access tab after its overrides had failed to load would have removed the existing overrides. The editor is now shown only once they are loaded.
- The package page was unreadable on phones.
- Checkboxes looked like radio buttons.
- With the system's reduced-motion setting on, a page could occasionally stay blank.
- Browse and Components showed nothing when loading failed, and any server error was reported as "Repository not found". Both now explain the problem and offer a retry.
- The storage page showed "0 B" while it was still loading.
- Cleanup of hosted Docker repositories deleted layers of images still in use, because clients skip layers they already
  have. Everything a used image needs is now kept, so cleanup removes less than before.
- Cleanup of hosted npm repositories could delete the metadata of packages still in use, making them "not found".
- Importing a configuration with an invalid webhook URL could crash the server.
- With redeploy off, a crafted `npm publish` could replace the tarball of an existing version.
- A download through a group that broke off halfway could look complete to the client.
- Promoting an artifact while its source was being deleted could leave an unreadable copy.
- Download counts are kept when the database is busy, instead of being lost.
- A rejected change to a user (for example a password that is too short) no longer applies the rest of the change.
- Importing a configuration keeps disabled accounts disabled.
- Testing an unsaved remote URL no longer marks the running proxy as unavailable.
- Docker proxies work with registries whose token service returns only `access_token`.
- A Git LFS request with an invalid object id gets an error instead of a dropped connection.
- Webhooks and channels limited to some repositories now receive their promotions.
- `/v2/_catalog` is much faster on large servers.

### Security

- `DELETE /api/assets/{id}` no longer reveals the names of repositories hidden from the caller.

## [1.9.4]

Dependency updates.

### Changed

- Updated klauspost/compress to 1.21.0, golang.org/x/crypto, x/mod and x/sys, and the web UI packages (Vite, icons, fonts).

## [1.9.3]

Security and dependency updates.

### Security

- Built with Go 1.26.12, which fixes vulnerabilities in the HTTP server and client and in multipart parsing.
- klauspost/compress 1.20.5, which fixes GO-2026-6865.

### Changed

- Updated the other Go and web UI dependencies, including SQLite (modernc.org/sqlite 1.64.0).
- The container image's web UI is built with Node 26, and the workflows use current GitHub Actions.

## [1.9.2]

Proxy credentials.

### Fixed

- A proxy configured with only a token (password, no user name) sent no credentials at all. It is now sent as a
  Bearer token, so private npm registries and similar upstreams work; with a user name it is still Basic auth.

## [1.9.1]

Hugging Face clients work against a proxy.

### Fixed

- `hf download` and `huggingface_hub` failed on a file that was not cached yet with "Distant resource does not have an
  ETag": the streamed first answer now carries the Hub's ETag (the file hash), and cached answers repeat it.
- A missing file answers `X-Error-Code: EntryNotFound` (a missing repository `RepoNotFound`), so `transformers` skips
  optional files instead of failing.
- Paged listings (`Link` header) point back to the proxy instead of to huggingface.co.
- `POST api/…/paths-info/…` is forwarded to the Hub instead of being refused.
- The access token of a Hugging Face proxy (the password field) is sent as a Bearer token, for gated and private repositories.

## [1.9.0]

Proxies serve large files while they download instead of after.

### Changed

- A proxy cache miss no longer makes the client wait for the whole file. The first byte reaches the client as soon as
  the upstream answers, so clients with short timeouts (Hugging Face waits 10 seconds) no longer fail on large files.
  This applies to every format. One download per file runs on its own: clients that ask meanwhile, HEAD requests and
  `Range` (resume) requests are all served from it, and the upstream is contacted once.
- Hugging Face: the commit id the hub reports is passed on and kept with the cached file, and a request pinned to
  that commit is answered from the download of the same file under `main` instead of fetching it a second time.

### Added

- *Warm cache* (repository Actions menu, `POST /api/repositories/{name}/warm`) fetches listed paths in the background.
- The Dashboard shows proxy downloads in progress with their progress and the number of clients receiving each, and
  refreshes itself; its overview cards link to their pages. `GET /api/system/downloads` and the
  `repoman_proxy_download*` metrics expose the same numbers.
- A proxy refuses to cache a file that would leave less than 256 MB free on the data disk (507 instead of a failure
  halfway through).

### Fixed

- A download whose upstream stops sending data is abandoned after one minute instead of holding the request, and
  every client waiting on the same file, forever. A truncated download is never cached.

## [1.8.0]

PyPI proxies can mirror sub-indexes and flat-layout indexes, so one PyTorch proxy serves every CUDA and CPU build.

### Added

- PyPI proxies serve sub-indexes of their remote (`/<sub>/simple/<project>/`) and detect whether the upstream uses
  the standard `simple/` layout or a flat one. One proxy of `https://download.pytorch.org/whl` now serves every
  PyTorch CUDA/CPU build, current and future. The create form offers it as a preset, and *Test connection* no
  longer fails on flat indexes.

## [1.7.1]

Fixes from a code review: Maven metadata after deletes, faster large deletes, and safer package uploads.

### Fixed

- Deleting Maven versions (cleanup policies, bulk delete, deleting a component or version, promotion with "move")
  left `maven-metadata.xml` listing them, so builds resolving `LATEST`, `RELEASE` or version ranges got 404s. The
  metadata is now rewritten, and removed with the last version.
- Large deletes and cleanups no longer make proxy requests and the repository list wait until they finish, and they
  commit in one transaction instead of one disk write per artifact. Content files are removed only after the delete
  is committed.
- A crafted Alpine package could make the server decompress it entirely into memory; packages are now read as a
  stream.
- Debian and RPM packages whose name, version or architecture contain `/` or other characters outside their format's
  rules are refused instead of being stored under stray paths that the generated indexes then pointed to.
- Importing a configuration with a group whose members are other groups failed unless the file happened to list
  them in the right order.
- After a proxy's remote URL changes, or a repository is deleted and recreated under the same name, cached
  "not found" answers and the upstream health of the old remote are forgotten.
- Cargo and npm publishes with a version or name that is not a clean path are refused; Docker cross-repository
  mounts check the digest format.
- Audit CSV exports also neutralise cells that start with a tab or carriage return (spreadsheet formula injection).

### Security

- Built with Go 1.26.10, which no longer trusts compromised intermediate certificates (GO-2026-6809). This
  affects HTTPS connections to upstreams, SSO providers, webhooks and notification servers.

## [1.7.0]

Five more formats, and a dashboard that is easier to read and no longer counts groups twice.

### Upgrade notes

- The first start adds an index on the daily download counters, for the dashboard's 30-day chart. On a large database
  this takes a moment.
- The new formats need no configuration; create repositories for them in the wizard.

### Added

- Formats: Rust / Cargo (sparse registry), Dart / Flutter (pub), Hugging Face, Git LFS and Alpine (apk).

### Changed

- The dashboard is grouped into overview, health and activity, storage and artifacts. New: the repository mix by type,
  status counts, downloads over the last 30 days, and how much storage is your own artifacts versus proxy caches.
  Formats that are set up but still empty no longer fill the storage list with empty bars.

### Fixed

- The dashboard counted a group's artifacts and bytes on top of its members', so a group of a 100 MB proxy and a
  50 MB hosted repository added 150 MB again. Groups are now left out of the totals and the per-format sizes.

## [1.6.0]

Groups show what their members hold, packages get a page of their own, and Linux and macOS get a one-line installer
with safe upgrades, rollback and migration.

### Upgrade notes

- The first start adds a few small tables and indexes dependency metadata in the background (the "Index package
  dependencies" task); the Dependents lists fill in as it finishes. Nothing needs to be done by hand.
- On Linux and macOS the installer now backs up the database before an upgrade and refuses to downgrade; see
  *Rolling back* in docs/installation.md.

### Fixed

- **A group repository showed nothing.** Browsing a group, its Components tab, its artifact count and size, and
  searching with the group selected all looked only for artifacts stored in the group itself, and a group stores
  none. They now show what its member repositories hold.
- Signing in no longer drops the query string of the page you were opening, so a link to a package page or a
  filtered search survives the sign-in screen.
- The *Delete* buttons no longer appear on a group's components, where they could not delete anything.

### Added

- **One-line install for Linux and macOS**: `curl -fsSL https://raw.githubusercontent.com/anand34577/repoman/main/scripts/get.sh | sudo sh`
  picks the right build for the machine, verifies its checksum and installs the service; running it again
  upgrades. `check`, `rollback`, `uninstall [--purge]`, `migrate-from`, `--version` and `--no-service` are
  built in, and `RM_BASE_URL` points it at a mirror for air-gapped sites.
- **Safer upgrades** (Linux and macOS installers): the database is backed up before a version change, the
  previous program is kept, downgrades are refused, and `--rollback` restores both.
- **Migration**: `--migrate-from <directory | host:/path>` adopts a data directory from a hand-run copy, a
  Docker volume, a backup or another server (over ssh), keeping whatever was there aside.
- **Usage instructions** for every package, like Maven Central's: Maven, Gradle, sbt and Ivy snippets (with
  `<classifier>` and `<type>` taken from the file you are looking at), npm/Yarn/pnpm, pip/Poetry/uv, Docker,
  Go, conda, apt and dnf. They can use the newest version instead of the one shown, and fill in your API token.
- **Package page** per component: description, licence and links read from the pom / packument / go.mod, usage
  tabs, every file with MD5, SHA-1, SHA-256, SHA-512 and signature state plus a copyable verify command, all
  versions, dependencies, the packages that **depend on it**, and a 30-day downloads chart.
  Artifact details also show checksums and downloads per day.
- **Groups**: *Browse* names the member that serves each file and lists a path held by several members once;
  *Setup* shows the order members are searched in.
- **Search** understands `version:`, `repo:`, `format:`, `uploader:` and `sha256:`, can be limited to a group,
  and keeps **saved searches** per user. The command palette (Ctrl/Cmd+K) now also finds packages.
- **Promote** versions from one hosted repository to another (staging → releases) as a copy or a move; Maven
  version metadata is regenerated in the target.
- **Bulk actions**: tick files, folders or packages in *Browse* and *Components* to delete or promote them together.
- **Storage** page: size per repository, growth over time from a daily sample, space saved by sharing identical
  files, and a scan for unused content files. New scheduled tasks record usage daily and index package dependencies.
- End-to-end browser tests (`npm --prefix frontend run e2e`), run in CI.

## [1.5.1]

An audit of the server and the web UI: faster on large installations, several fixes, and a smoother interface.
This is the first published release of the 1.5 series: 1.5.0 was tagged but never published, because its
totals cache could answer with a count that was a few microseconds out of date right after an upload.

### Performance

- The dashboard, the repository list, the *Components* tab and folder sizes in *Browse* are read from covering
  indexes and short-lived caches instead of visiting every artifact. Measured on a test database of 600,000
  artifacts: dashboard 1.8 s → 0.6 s on first load and instant afterwards, *Components* 1.3 s → 0.05 s,
  browsing a folder with 86,000 artifacts below it 1 s → 0.17 s.
- **Search uses a substring index.** Searching for part of a name took 0.6–1.3 s on that database and now takes
  0.01–0.25 s; it finds the same artifacts as before (any part of a path or component, in any case). Every
  sort order of the search page (updated, name, size, downloads) is served by an index too.
- Downloads no longer wait for a database write each: download counters are kept in memory and written every
  two seconds (and on shutdown), so many clients pulling at once are not queued behind one another.
- A token's "last used" time is written at most once a minute instead of being checked with a write statement on
  every request.
- Uploading several `.deb` or `.rpm` files in the browser rebuilds the signed index once, not once per file.
- The web UI shows a page you have opened before immediately and refreshes it in the background, and shares one
  request between parts of the page that need the same data.
- Search and the audit log skip the separate counting query when the last page is reached.

### Fixed

- A malformed npm package document (a version that is not an object) could crash the whole server when the hosted
  indexes were rebuilt. Such publishes are now rejected, existing documents are read defensively, and a failing
  maintenance task can no longer take the server down.
- Docker: finishing a blob upload without a valid `digest` stored the layer under an empty name; it is now refused.
- `/metrics` listed the name, size and download count of repositories the caller is not allowed to read.
- *Run now* for a task that does not exist answered "started"; it now answers 404.
- Importing a configuration with an invalid access level, an invalid base URL or `null` entries is reported per
  entry instead of being stored or aborting the import.
- A project name is escaped on PyPI index pages, and RPM headers with a negative entry count are rejected.
- UI assets requested with a byte range were compressed after the range was cut; fonts and images are no longer
  compressed a second time.
- *Invalidate cache* on a proxy reset the "updated" date of every cached file to 1970, which broke
  `Last-Modified`, sorting by date, and could let the cleanup policy delete files that were never downloaded
  through the UI. It now only marks index data as stale.
- Unexpected server errors no longer send the database's error text to the client; the response carries a
  reference to look up in the server log.
- Updating or deleting a webhook that does not exist answers 404 instead of success.

### Changed

- **Importing a configuration asks first.** Choosing a file shows what it contains; nothing is applied until you
  confirm. Files that are not a RepoMan export are refused with an explanation.
- Forms validate inline, in the same style everywhere, instead of with the browser's own pop-up messages.
- Phones: repositories are listed as cards, tab bars scroll instead of wrapping, page actions use the full width,
  and long repository names and URLs wrap instead of running off the screen.
- If a page fails to render, or the server was upgraded while the UI was open, a message with a *Reload* button
  replaces the blank page. When a session ends you are told why you are back at the sign-in form.
- The dashboard puts *Needs attention* first, and cards no longer stretch to the height of their neighbours.
- Exact dates are available on hover or keyboard focus for every relative time ("3 hours ago").
- Webhooks can subscribe to `task.run`, `webhook.*` and `notifier.*` events from the picker.

### Added

- **Audit log period.** Filter by *Today*, the last 7, 30 or 90 days, or a custom range picked from a calendar;
  the CSV export follows it. REST API: `from` and `to` (Unix seconds) on `GET /audit` and `GET /audit/export`.
- **Unsaved changes are protected.** Leaving repository configuration or access, server settings, single
  sign-on settings or the repository wizard with edits you have not saved asks first. (Closing or reloading
  the browser tab is not intercepted.)

### Security

- react-router is updated from 6 to 7.18, which fixes an open redirect in links and navigation
  (GHSA-wrjc-x8rr-h8h6). `npm audit` reports no known vulnerabilities.

### Upgrade notes

- New database indexes, including the search index, are built on the first start: about 40 seconds per
  million artifacts, during which the server does not answer yet. The database grows by about half
  (349 MB → 523 MB with 600,000 artifacts); the artifacts themselves are not touched.
- The web UI has one new bundled dependency, Mantine's date picker (with dayjs). Nothing is loaded from the
  network.
- Download counts and "last downloaded" times reach the database (and so the UI, the API and `/metrics`) up to
  two seconds after the download.

## [1.4.0]

Makes the web UI usable with hundreds of thousands of artifacts.

### Added

- Pagination everywhere a list can grow large: search, the audit log, folder browsing and components are paged
  on the server; repositories, users and per-repository access are paged in the browser. Page and page size
  are kept in the URL, so a page can be shared or reloaded. Search and components can be sorted; repositories
  too.
- Folder filtering in *Browse* now searches the whole folder, not just the loaded entries. Links to an artifact
  (for example from search) open it even when it is on a later page.
- The audit log export contains every matching event (streamed by the server), not only the rows on screen.
- Browser uploads show progress and can be cancelled.
- The *Access* tab can filter users and show only those with an override; unsaved changes are kept across pages.
- REST API: `offset`/`limit` and the `X-Total-Count` header on browse, components, search and audit;
  `GET /repositories/{name}/asset`, `GET /audit/export`. Responses are still plain arrays.

### Fixed

- Browsing a folder no longer loads every artifact below it into memory, and folders with non-ASCII names list
  correctly.
- On short screens, the admin sidebar no longer runs off the bottom of the window, and scrolling it no
  longer scrolls the page too.
- Lists ignore responses that arrive out of order, so fast typing in a filter can't show stale results.

### Performance

- New database indexes for search ordering, per-repository totals and the dashboard. They are created on the
  first start after upgrading, which can take a minute on very large databases.

## [1.3.0]

Adds Conda repositories and is the first release published from this repository.

### Added

- **Conda repositories** (conda, mamba, micromamba, pixi). *Hosted* channels accept `.conda` and `.tar.bz2`
  uploads (curl, HTTP `PUT`/`POST`, or drag and drop) and generate `repodata.json` for each subdir.
  *Proxy* channels cache conda-forge, bioconda or Anaconda; cached content stays available while the upstream is
  down. Conda repositories can't be grouped; list several channels in `.condarc`. New audit, webhook and
  notification event: `conda.upload`. See [Conda](docs/repositories.md#conda).
- Screenshots of the web UI in the README.

### Security

- Built with Go 1.26.9, which fixes vulnerabilities in the HTTP server and client, header parsing and TLS of
  the Go standard library (GO-2026-6603, -6605, -6607 to -6613 and -6617). Upgrading is recommended.

### Upgrade notes

- New installations get `conda-hosted` and `conda-forge` (proxy) starter repositories. Existing servers are
  not changed; create conda repositories from *Repositories → New*.
- Notification channels that use the *Problems + releases* preset now also receive `conda.upload`. Channels
  saved before the upgrade keep their old event list and show as *Custom*; pick the preset again to include
  conda uploads.

## [1.2.0]

A security, operations and integration release. **Read the upgrade notes** before upgrading from 1.1.

### Upgrade notes

- **No more default password.** New installations generate a random `admin` password (printed in the log and
  saved as `<data dir>/initial-admin-password`) unless `RM_ADMIN_PASSWORD` is set. Existing installations keep
  their accounts and passwords unchanged; if yours still uses `admin123`, change it now.
- **`X-Forwarded-*` headers are trusted only from known proxies.** Until now they were believed from anyone.
  The default trusts connections from the same machine. If your reverse proxy runs on another host or in
  another container, set `RM_TRUSTED_PROXIES` to its address or network, and set *Settings → Base URL*.
  Otherwise generated links may use `http://`, and all users share one sign-in lockout.
- **Go checksum database requests are now relayed** through Go proxy repositories instead of answering 404.
  Clients no longer need to reach `sum.golang.org`. No action needed.
- **A proxy is no longer marked "Remote unavailable" for a 401/403/4xx answer** about a single item, only
  when the upstream is unreachable, returns 5xx or rate-limits (429).
- The database is migrated automatically on first start. Back up the data directory first; downgrading is
  not supported.
- The container image is now built `FROM scratch` (no shell) and its default command is `serve`. If you
  override the command, use `repoman serve`.

### Added

- **Gotify notifications**: push messages for the events you choose, with presets, per-channel repository
  filters and priorities, a test button, retries, and one message per outage instead of a flood.
- **Scoped API tokens**: read-only, read & publish, or full access. Narrow tokens cannot manage tokens,
  passwords or SSO links. `GET /api/v1/auth/me` reports a token's scope.
- **Versioned API** under `/api/v1`, a complete [API reference](docs/api.md), and `GET /api/v1/version`.
- **Built-in HTTPS** (`RM_TLS_CERT`, `RM_TLS_KEY`) with automatic certificate reload.
- **Service support**: native Windows service (`repoman service install`), hardened systemd unit and
  launchd job, with install scripts for all three.
- **Commands**: `repoman reset-password` for account recovery, `repoman healthcheck` for containers and
  monitors, `repoman version`.
- **Configuration file**: `repoman.env` next to the binary, `--config`, and command-line flags.
- **New events** for webhooks and notifications: `repository.degraded`, `repository.recovered`,
  `repository.quota`, `task.failed`, `login.lockout`, `system.start`, `password.reset`, `notifier.*`.
  Event filters accept prefixes (`repository.*`).
- **Maven groups merge `maven-metadata.xml`** across members, with matching checksums.
- **Go checksum database relay** through proxy and group repositories; lookups for modules hosted here are
  never sent upstream.
- **Circuit breaker for unreachable upstreams**: cached content is served immediately and the upstream is
  retried every 30 seconds, instead of each request waiting for a timeout.
- Log file with rotation (`RM_LOG_FILE`), client address in the access log, `RM_ACCESS_LOG`.
- Release automation: archives for Linux (amd64, arm64, armv7, armv6), macOS (arm64, amd64) and Windows
  (amd64, arm64), multi-architecture container image, checksums and signed build provenance.
- Documentation: installation, configuration, firewall/air-gap guide, per-format guide, security,
  notifications, API, operations, troubleshooting.

### Security

- Random first-run admin password; no well-known default credential. An upgraded installation whose admin
  still uses the old default `admin123` gets a warning in the log and the reminder on the dashboard.
- Cross-site request forgery protection for the session cookie (in addition to `SameSite`).
- Content security policy for the UI (nothing can be loaded from other hosts), `Strict-Transport-Security`
  over HTTPS, `Cross-Origin-Opener-Policy`, `Permissions-Policy`, `Cache-Control: no-store` on API responses.
- Changing or resetting a password signs out the account's other sessions.
- Sign-in no longer reveals whether a user name exists through response timing.
- Passwords longer than bcrypt's 72-byte limit are rejected instead of being silently truncated.
- Management API request bodies are limited to 1 MB (import: 32 MB); login bodies to 64 KB.
- Slow-header protection and idle timeouts on the HTTP server; graceful shutdown drains requests.
- The data directory is created with owner-only permissions.
- Sign-in lockouts are recorded as events; lockout and credential-cache state is pruned hourly.
- Tokens created from a repository's Setup tab are now least-privilege (read-only for proxies and groups).

### Changed

- `/healthz` now also checks the database and answers 503 when it is unavailable.
- Registry token and upstream errors name the host that failed.
- The version is injected at build time; `repoman version` and *Settings → System* show commit and build date.

## 1.1.0 and earlier

Not recorded in this file.
