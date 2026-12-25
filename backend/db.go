package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS repositories (
	name TEXT PRIMARY KEY,
	format TEXT NOT NULL,
	type TEXT NOT NULL,
	config TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS assets (
	id INTEGER PRIMARY KEY,
	repo TEXT NOT NULL REFERENCES repositories(name) ON DELETE CASCADE,
	path TEXT NOT NULL,
	blob TEXT NOT NULL,
	size INTEGER NOT NULL,
	content_type TEXT NOT NULL,
	component TEXT NOT NULL DEFAULT '',
	version TEXT NOT NULL DEFAULT '',
	uploader TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	last_downloaded INTEGER NOT NULL DEFAULT 0,
	downloads INTEGER NOT NULL DEFAULT 0,
	UNIQUE(repo, path)
);
CREATE TABLE IF NOT EXISTS users (
	username TEXT PRIMARY KEY,
	password_hash TEXT NOT NULL,
	email TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS tokens (
	id INTEGER PRIMARY KEY,
	hash TEXT NOT NULL UNIQUE,
	username TEXT NOT NULL REFERENCES users(username) ON DELETE CASCADE ON UPDATE CASCADE,
	name TEXT NOT NULL,
	kind TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL DEFAULT 0,
	last_used INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS events (
	id INTEGER PRIMARY KEY,
	ts INTEGER NOT NULL,
	username TEXT NOT NULL,
	action TEXT NOT NULL,
	target TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS repo_perms (
	repo TEXT NOT NULL REFERENCES repositories(name) ON DELETE CASCADE,
	username TEXT NOT NULL REFERENCES users(username) ON DELETE CASCADE,
	level TEXT NOT NULL,
	PRIMARY KEY (repo, username)
);
CREATE TABLE IF NOT EXISTS oidc_identities (
	issuer TEXT NOT NULL,
	subject TEXT NOT NULL,
	username TEXT NOT NULL UNIQUE REFERENCES users(username) ON DELETE CASCADE ON UPDATE CASCADE,
	email TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	PRIMARY KEY (issuer, subject)
);
CREATE TABLE IF NOT EXISTS notifiers (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	kind TEXT NOT NULL,
	url TEXT NOT NULL,
	token TEXT NOT NULL DEFAULT '',
	priority INTEGER NOT NULL DEFAULT 4,
	alert_priority INTEGER NOT NULL DEFAULT 8,
	events TEXT NOT NULL DEFAULT '[]',
	repos TEXT NOT NULL DEFAULT '[]',
	enabled INTEGER NOT NULL DEFAULT 1,
	created_at INTEGER NOT NULL,
	last_status TEXT NOT NULL DEFAULT '',
	last_delivery INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS webhooks (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	url TEXT NOT NULL,
	secret TEXT NOT NULL DEFAULT '',
	events TEXT NOT NULL DEFAULT '[]',
	repos TEXT NOT NULL DEFAULT '[]',
	enabled INTEGER NOT NULL DEFAULT 1,
	created_at INTEGER NOT NULL,
	last_status TEXT NOT NULL DEFAULT '',
	last_delivery INTEGER NOT NULL DEFAULT 0
);
`

// migrations add columns to databases created by earlier versions; "duplicate column" errors are expected.
var migrations = []string{
	`ALTER TABLE assets ADD COLUMN attrs TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE users ADD COLUMN disabled INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE users ADD COLUMN last_login INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE users ADD COLUMN local_login INTEGER NOT NULL DEFAULT 1`,
	`CREATE INDEX IF NOT EXISTS events_ts ON events(ts)`,
	`ALTER TABLE tokens ADD COLUMN scope TEXT NOT NULL DEFAULT 'full'`,
	`CREATE INDEX IF NOT EXISTS assets_updated ON assets(updated_at)`,
	`CREATE INDEX IF NOT EXISTS assets_created ON assets(created_at)`, // dashboard "recently published"
	// a package's versions with their totals, from the index alone
	`CREATE INDEX IF NOT EXISTS assets_versions ON assets(repo, component, version, created_at, updated_at, size, downloads, uploader)`,
	`CREATE INDEX IF NOT EXISTS assets_dir ON assets(repo, ` + dirOf("path") + `, path)`, // the files of one folder, in order
	`CREATE INDEX IF NOT EXISTS assets_version ON assets(version, updated_at)`,           // search version:…
	`CREATE INDEX IF NOT EXISTS assets_uploader ON assets(uploader, updated_at)`,         // search uploader:…
	// indexes of earlier versions, replaced by those above and by the running totals (see totals.go)
	`DROP INDEX IF EXISTS assets_component`,
	`DROP INDEX IF EXISTS assets_components`,
	`DROP INDEX IF EXISTS assets_repo_stats`,
	`DROP INDEX IF EXISTS assets_path_size`,
	// checksums other than the SHA-256 that names the content, computed when first asked for (see sumsOf)
	`CREATE TABLE IF NOT EXISTS blob_sums (
		sha TEXT PRIMARY KEY, md5 TEXT NOT NULL, sha1 TEXT NOT NULL, sha512 TEXT NOT NULL) WITHOUT ROWID`,
	`CREATE INDEX IF NOT EXISTS assets_downloads ON assets(downloads)`,
	`CREATE INDEX IF NOT EXISTS assets_published ON assets(created_at) WHERE uploader NOT IN ('proxy','system')`,
	// "storage used" walks distinct content files: from this index alone, in order, instead of one row
	// lookup per artifact (seconds on a large database that is not in the file cache yet)
	`CREATE INDEX IF NOT EXISTS assets_blob_size ON assets(blob, size, repo)`,
	`DROP INDEX IF EXISTS assets_blob`,                                  // a prefix of assets_blob_size
	`CREATE INDEX IF NOT EXISTS assets_name ON assets(component, path)`, // search sorted by name
	`CREATE INDEX IF NOT EXISTS assets_size ON assets(size)`,            // search sorted by size
	// what each package descriptor declares it depends on (see indexDeps): "who uses this?"
	`CREATE TABLE IF NOT EXISTS deps (
		asset_id INTEGER NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
		repo TEXT NOT NULL, component TEXT NOT NULL, version TEXT NOT NULL,
		dep TEXT NOT NULL, dep_version TEXT NOT NULL DEFAULT '', scope TEXT NOT NULL DEFAULT '', optional INTEGER NOT NULL DEFAULT 0)`,
	`CREATE INDEX IF NOT EXISTS deps_dep ON deps(dep)`,
	`CREATE INDEX IF NOT EXISTS deps_asset ON deps(asset_id)`,
	// downloads per artifact per UTC day, only for days with downloads
	`CREATE TABLE IF NOT EXISTS downloads_daily (
		asset_id INTEGER NOT NULL REFERENCES assets(id) ON DELETE CASCADE, day INTEGER NOT NULL, n INTEGER NOT NULL,
		PRIMARY KEY (asset_id, day)) WITHOUT ROWID`,
	`CREATE INDEX IF NOT EXISTS downloads_daily_day ON downloads_daily(day)`, // dashboard trend and pruning by day
	// one row per repository per day (repo '' = the whole installation's distinct bytes on disk), for growth charts
	`CREATE TABLE IF NOT EXISTS storage_samples (
		day INTEGER NOT NULL, repo TEXT NOT NULL, assets INTEGER NOT NULL, bytes INTEGER NOT NULL, downloads INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (day, repo)) WITHOUT ROWID`,
	`CREATE TABLE IF NOT EXISTS saved_searches (
		id INTEGER PRIMARY KEY, username TEXT NOT NULL REFERENCES users(username) ON DELETE CASCADE ON UPDATE CASCADE,
		name TEXT NOT NULL, query TEXT NOT NULL, created_at INTEGER NOT NULL)`,
}

// searchSchema is the substring index behind artifact search: an FTS5 trigram index over
// "<path>\n<component>", kept in step with the assets table by triggers. It stores no copy of the text
// (external content, detail=none); matches are verified against the assets table.
const searchSchema = `
CREATE VIEW IF NOT EXISTS assets_search AS SELECT id, path || char(10) || component AS text FROM assets;
CREATE VIRTUAL TABLE assets_fts USING fts5(text, content='assets_search', content_rowid='id', tokenize='trigram', detail='none');
CREATE TRIGGER IF NOT EXISTS assets_fts_insert AFTER INSERT ON assets BEGIN
	INSERT INTO assets_fts(rowid, text) VALUES(new.id, new.path || char(10) || new.component);
END;
CREATE TRIGGER IF NOT EXISTS assets_fts_delete AFTER DELETE ON assets BEGIN
	INSERT INTO assets_fts(assets_fts, rowid, text) VALUES('delete', old.id, old.path || char(10) || old.component);
END;
CREATE TRIGGER IF NOT EXISTS assets_fts_update AFTER UPDATE OF path, component ON assets
WHEN old.path IS NOT new.path OR old.component IS NOT new.component BEGIN
	INSERT INTO assets_fts(assets_fts, rowid, text) VALUES('delete', old.id, old.path || char(10) || old.component);
	INSERT INTO assets_fts(rowid, text) VALUES(new.id, new.path || char(10) || new.component);
END;
INSERT INTO assets_fts(assets_fts) VALUES('rebuild');
`

// ensureSearchIndex creates and fills the search index on the first start with this version. Search
// works without it (by scanning), so a failure here is reported and not fatal.
func ensureSearchIndex(db *DB) bool {
	var n int
	if db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='assets_fts'`).Scan(&n) == nil && n > 0 {
		return true
	}
	db.QueryRow(`SELECT COUNT(*) FROM assets`).Scan(&n)
	if n > 50000 {
		log.Printf("building the search index for %d artifacts (once; about 20 seconds per million)", n)
	}
	tx, err := db.Begin()
	if err == nil {
		defer tx.Rollback()
		if _, err = tx.Exec(searchSchema); err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		log.Printf("search index unavailable, searches will scan instead: %v", err)
		return false
	}
	return true
}

func openDB(file string) (*DB, error) {
	// every transaction here writes, so it takes the write lock when it begins and waits its turn: one that starts as a
	// reader fails at once ("database is locked") when somebody else commits before its first write
	// synchronous FULL: an upload that was confirmed is still there after a power cut
	dsn := "file:" + filepath.ToSlash(file) + "?_txlock=immediate&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_pragma=synchronous(FULL)"
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db := &DB{DB: conn}
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	announceUpgrade(db)
	for _, m := range migrations {
		if _, err := db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return nil, err
		}
	}
	return db, ensureTotals(db)
}

var errNotFound = errors.New("not found")

// ---------- repositories ----------

var formats = []string{"maven", "npm", "pypi", "docker", "go", "apt", "yum", "conda", "cargo", "pub", "huggingface", "lfs", "alpine", "raw"}

type Repo struct {
	Name           string   `json:"name"`
	Format         string   `json:"format"` // see formats
	Type           string   `json:"type"`   // hosted, proxy, group
	Description    string   `json:"description,omitempty"`
	Offline        bool     `json:"offline"` // reject all client requests
	Private        bool     `json:"private"` // never readable anonymously
	RemoteURL      string   `json:"remoteUrl,omitempty"`
	RemoteUsername string   `json:"remoteUsername,omitempty"`
	RemotePassword string   `json:"remotePassword,omitempty"`
	MetadataTTL    int      `json:"metadataTtl"` // minutes before proxied metadata is re-checked
	Members        []string `json:"members,omitempty"`
	AllowRedeploy  bool     `json:"allowRedeploy"`
	Distribution   string   `json:"distribution,omitempty"` // apt hosted: suite name
	QuotaMB        int64    `json:"quotaMb"`                // hosted: refuse uploads past this size; 0 = unlimited
	CleanupDays    int      `json:"cleanupDays"`            // delete assets not downloaded for N days; 0 = off
	RetainVersions int      `json:"retainVersions"`         // keep only the newest N versions per component; 0 = off
	CreatedAt      int64    `json:"createdAt"`
	InvalidatedAt  int64    `json:"invalidatedAt,omitempty"` // proxy: index data cached before this moment is stale
	Deleting       bool     `json:"deleting,omitempty"`      // its files are being removed; to everyone it is already gone (see dropRepo)
}

func (a *App) getRepo(name string) (*Repo, error) {
	var cfg string
	err := a.db.QueryRow(`SELECT config FROM repositories WHERE name=?`, name).Scan(&cfg)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	r := &Repo{}
	if err := json.Unmarshal([]byte(cfg), r); err != nil {
		return nil, err
	}
	if r.Deleting {
		return nil, errNotFound
	}
	return r, nil
}

func (a *App) listRepos() ([]*Repo, error) {
	rows, err := a.db.Query(`SELECT config FROM repositories ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Repo
	for rows.Next() {
		var cfg string
		r := &Repo{}
		if err := rows.Scan(&cfg); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(cfg), r); err != nil {
			return nil, err
		}
		if !r.Deleting {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

func (a *App) saveRepo(r *Repo) error {
	if _, busy := a.dropping.Load(r.Name); busy && !r.Deleting {
		return httpErr{409, "the previous repository named " + r.Name + " is still being deleted; try again when it is done"}
	}
	cfg, _ := json.Marshal(r)
	_, err := a.db.Exec(`INSERT INTO repositories(name, format, type, config) VALUES(?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET config=excluded.config`, r.Name, r.Format, r.Type, string(cfg))
	return err
}

// members returns the group's online member repositories (same format only, missing ones skipped).
func (a *App) members(g *Repo) []*Repo {
	var out []*Repo
	for _, n := range g.Members {
		if m, err := a.getRepo(n); err == nil && m.Format == g.Format && !m.Offline {
			out = append(out, m)
		}
	}
	return out
}

// holders returns the repositories whose assets make up r: r itself, or for a group its stored members (nested groups expanded).
func (a *App) holders(r *Repo) []string {
	var out []string
	seen := map[string]bool{}
	var walk func(*Repo)
	walk = func(g *Repo) {
		if seen[g.Name] {
			return
		}
		seen[g.Name] = true
		if g.Type != "group" {
			out = append(out, g.Name)
			return
		}
		for _, m := range a.members(g) {
			walk(m)
		}
	}
	walk(r)
	return out
}

// repoIs is a SQL condition (no leading AND) matching assets held by r or, for a group, its members.
func (a *App) repoIs(r *Repo) (string, []any) {
	names := a.holders(r)
	if len(names) == 0 {
		return "0", nil
	}
	return "repo IN (" + placeholders(len(names)) + ")", anySlice(names)
}

func (a *App) repoSize(name string) (n int64) {
	a.db.QueryRow(`SELECT size FROM repo_totals WHERE repo=?`, name).Scan(&n)
	return n
}

// checkWritable enforces offline status and storage quota before accepting uploads.
func (a *App) checkWritable(r *Repo) error {
	if r.Offline {
		return httpErr{503, "repository " + r.Name + " is offline"}
	}
	if r.QuotaMB > 0 && a.repoSize(r.Name) >= r.QuotaMB<<20 {
		return a.quotaReached(r.Name, r.QuotaMB)
	}
	return nil
}

// quotaReached reports a refused upload: one event per hour per repository, however many uploads bounce.
func (a *App) quotaReached(repo string, mb int64) error {
	if last, ok := a.quotaWarned.Load(repo); !ok || time.Since(last.(time.Time)) > time.Hour {
		a.quotaWarned.Store(repo, time.Now())
		a.audit(nil, "repository.quota", repo, fmt.Sprintf("uploads are refused: the %d MB storage quota is reached", mb))
	}
	return httpErr{507, fmt.Sprintf("repository %s has reached its %d MB storage quota: there is no room for this upload", repo, mb)}
}

// quotaRoom returns how many bytes may still be added to a repository, and its quota in MB (0 = unlimited).
func (a *App) quotaRoom(repo string) (room, mb int64) {
	if a.db.QueryRow(`SELECT COALESCE(config->>'quotaMb', 0) FROM repositories WHERE name=?`, repo).Scan(&mb) != nil || mb <= 0 {
		return 0, 0
	}
	return mb<<20 - a.repoSize(repo), mb
}

// quotaReader stops an upload as soon as it outgrows the room left, so that one that cannot be accepted does not fill the disk first.
type quotaReader struct {
	io.Reader
	room int64
	full func() error
}

func (q *quotaReader) Read(p []byte) (int, error) {
	n, err := q.Reader.Read(p)
	if q.room -= int64(n); q.room < 0 {
		return n, q.full()
	}
	return n, err
}

// withinQuota limits an upload to the room left in a repository, of which used bytes are taken by the upload already
// (or, if negative, will be freed by it).
func (a *App) withinQuota(repo string, used int64, r io.Reader) io.Reader {
	room, mb := a.quotaRoom(repo)
	if mb == 0 {
		return r
	}
	return &quotaReader{r, room - used, func() error { return a.quotaReached(repo, mb) }}
}

// receive stores the body of an upload to a repository as a temporary blob (see storeTemp).
func (a *App) receive(repo string, r io.Reader) (tmp, sha string, size int64, err error) {
	return a.blobs.Write(a.withinQuota(repo, 0, r))
}

// checkNew decides under the write lock whether an asset may be stored: its name, the redeploy rule and the quota.
func (a *App) checkNew(repo, p, sha string, size int64, m assetMeta) error {
	if m.Uploader != "proxy" && !printablePath(p) {
		return errPathName
	}
	if m.Guard != nil { // decided under the lock: of several simultaneous uploads, one wins
		if err := a.checkRedeployOf(m.Guard, p, sha); err != nil {
			return err
		}
	}
	if m.unmetered() {
		return nil
	}
	if room, mb := a.quotaRoom(repo); mb > 0 && size > room+a.sizeOf(repo, p) {
		return a.quotaReached(repo, mb)
	}
	return nil
}

// sizeOf is the size of a stored asset, 0 if there is none.
func (a *App) sizeOf(repo, p string) (n int64) {
	a.db.QueryRow(`SELECT size FROM assets WHERE repo=? AND path=?`, repo, p).Scan(&n)
	return n
}

// ---------- assets ----------

type Asset struct {
	ID             int64           `json:"id"`
	Repo           string          `json:"repo"`
	Path           string          `json:"path"`
	Blob           string          `json:"sha256"`
	Size           int64           `json:"size"`
	ContentType    string          `json:"contentType"`
	Component      string          `json:"component"`
	Version        string          `json:"version"`
	Uploader       string          `json:"uploader"`
	CreatedAt      int64           `json:"createdAt"`
	UpdatedAt      int64           `json:"updatedAt"`
	LastDownloaded int64           `json:"lastDownloaded"`
	Downloads      int64           `json:"downloads"`
	Attrs          json.RawMessage `json:"attrs,omitempty"` // format-specific package metadata (deb control, rpm header…)
}

// All asset queries alias the table as "a".
const assetCols = `a.id, a.repo, a.path, a.blob, a.size, a.content_type, a.component, a.version, a.uploader, a.created_at, a.updated_at, a.last_downloaded, a.downloads, a.attrs`

func scanAsset(s interface{ Scan(...any) error }) (*Asset, error) {
	x := &Asset{}
	var attrs string
	err := s.Scan(&x.ID, &x.Repo, &x.Path, &x.Blob, &x.Size, &x.ContentType, &x.Component, &x.Version, &x.Uploader, &x.CreatedAt, &x.UpdatedAt, &x.LastDownloaded, &x.Downloads, &attrs)
	if attrs != "" {
		x.Attrs = json.RawMessage(attrs)
	}
	return x, err
}

func (a *App) queryAssets(where string, args ...any) ([]*Asset, error) {
	rows, err := a.db.Query(`SELECT `+assetCols+` FROM assets a `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Asset
	for rows.Next() {
		x, err := scanAsset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (a *App) findAsset(repo, p string) (*Asset, error) {
	x, err := scanAsset(a.db.QueryRow(`SELECT `+assetCols+` FROM assets a WHERE repo=? AND path=?`, repo, p))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	return x, err
}

// prefixWhere matches paths starting with prefix as a range on the (repo, path) index instead of a scan.
func prefixWhere(prefix string) (string, []any) {
	if prefix == "" {
		return "", nil
	}
	hi := []byte(prefix)
	hi[len(hi)-1]++ // a UTF-8 byte is never 0xff
	return ` AND path >= ? AND path < ?`, []any{prefix, string(hi)}
}

// assetsUnder lists assets in repo whose path starts with prefix.
func (a *App) assetsUnder(repo, prefix string) ([]*Asset, error) {
	where, args := prefixWhere(prefix)
	return a.queryAssets(`WHERE repo=?`+where+` ORDER BY path`, append([]any{repo}, args...)...)
}

type assetMeta struct {
	ContentType, Component, Version, Uploader string
	Attrs                                     string // JSON
	WantSHA                                   string // if set, content must hash to this
	Guard                                     *Repo  // if set, the upload is refused when this repository's redeploy rule forbids it
	Derived                                   bool   // follows from an upload that was accepted already: the quota must not leave it half done
}

// unmetered assets are written whatever the quota says: indexes, cached files, and what completes an accepted upload.
func (m assetMeta) unmetered() bool {
	return m.Derived || m.Uploader == "system" || m.Uploader == "proxy"
}

func (a *App) putAsset(repo, p string, r io.Reader, m assetMeta) (*Asset, error) {
	if m.Uploader != "proxy" && !printablePath(p) {
		return nil, errPathName
	}
	if !m.unmetered() {
		r = a.withinQuota(repo, -a.sizeOf(repo, p), r)
	}
	tmp, sha, size, err := a.blobs.Write(r)
	if err != nil {
		return nil, err
	}
	return a.storeTemp(repo, p, tmp, sha, size, m)
}

// storeTemp commits a blob written by Blobs.Write and records it as an asset.
func (a *App) storeTemp(repo, p, tmp, sha string, size int64, m assetMeta) (*Asset, error) {
	if m.WantSHA != "" && m.WantSHA != sha {
		a.blobs.Discard(tmp)
		return nil, httpErr{400, "content digest mismatch"}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkNew(repo, p, sha, size, m); err != nil {
		a.blobs.Discard(tmp)
		return nil, err
	}
	if err := a.blobs.Commit(tmp, sha, size); err != nil {
		a.blobs.Discard(tmp)
		return nil, err
	}
	return a.upsertLocked(repo, p, sha, size, m)
}

// linkAsset points a new path at an already stored blob (no copy).
func (a *App) linkAsset(repo, p string, src *Asset, m assetMeta) (*Asset, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := os.Stat(a.blobs.path(src.Blob)); err != nil { // src was deleted since the caller looked it up
		return nil, errNotFound
	}
	if err := a.checkNew(repo, p, src.Blob, src.Size, m); err != nil {
		return nil, err
	}
	return a.upsertLocked(repo, p, src.Blob, src.Size, m)
}

func (a *App) upsertLocked(repo, p, sha string, size int64, m assetMeta) (*Asset, error) {
	if m.ContentType == "" {
		m.ContentType = mime.TypeByExtension(path.Ext(p))
	}
	if m.ContentType == "" {
		m.ContentType = "application/octet-stream"
	}
	var old string
	a.db.QueryRow(`SELECT blob FROM assets WHERE repo=? AND path=?`, repo, p).Scan(&old)
	now := time.Now().Unix()
	a.assetGen.Add(1)
	_, err := a.db.Exec(`INSERT INTO assets(repo, path, blob, size, content_type, component, version, uploader, attrs, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repo, path) DO UPDATE SET blob=excluded.blob, size=excluded.size, content_type=excluded.content_type,
			component=excluded.component, version=excluded.version, uploader=excluded.uploader, attrs=excluded.attrs, updated_at=excluded.updated_at`,
		repo, p, sha, size, m.ContentType, m.Component, m.Version, m.Uploader, m.Attrs, now, now)
	if err != nil {
		a.gcLocked(sha)
		return nil, err
	}
	if old != "" && old != sha {
		a.gcLocked(old)
	}
	x, err := a.findAsset(repo, p)
	if err == nil && indexableDescriptor(p) {
		a.indexDeps(x)
	}
	return x, err
}

// deleteBatch is how many artifacts are deleted per turn at the write lock, so uploads and downloads that
// are being cached continue while a large folder or repository is removed.
const deleteBatch = 1000

// deleteAssets removes matching assets and garbage-collects blobs nobody references anymore.
// Use removeAssets for user-facing deletes so hosted indexes stay consistent.
func (a *App) deleteAssets(where string, args ...any) ([]*Asset, error) {
	var out []*Asset
	for {
		list, err := a.deleteSome(deleteBatch, where, args...)
		out = append(out, list...)
		if err != nil || len(list) < deleteBatch {
			if rerr := a.refreshComponents(out); err == nil {
				err = rerr
			}
			return out, err
		}
	}
}

// deleteSome deletes at most limit matching assets.
func (a *App) deleteSome(limit int, where string, args ...any) ([]*Asset, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	list, err := a.queryAssets("WHERE ("+where+") LIMIT ?", append(append([]any{}, args...), limit)...)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	// one transaction: the rows commit at once instead of one disk sync each
	tx, err := a.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	del, err := tx.Prepare(`DELETE FROM assets WHERE id=?`)
	if err != nil {
		return nil, err
	}
	for _, x := range list {
		x.Attrs = nil // callers need to know what is gone, not its package metadata
		if _, err := del.Exec(x.ID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	a.assetGen.Add(1)
	// content goes only once the rows are gone for good: a rolled-back delete must not lose files
	gone := map[string]bool{}
	for _, x := range list {
		if !gone[x.Blob] {
			gone[x.Blob] = true
			a.gcLocked(x.Blob)
		}
	}
	return list, nil
}

// refreshComponents corrects the "last change" of packages that lost files; every other total is kept by triggers.
func (a *App) refreshComponents(deleted []*Asset) error {
	done := map[[2]string]bool{}
	for _, x := range deleted {
		k := [2]string{x.Repo, x.Component}
		if x.Component == "" || done[k] {
			continue
		}
		done[k] = true
		if _, err := a.db.Exec(`UPDATE components SET updated_at=(SELECT COALESCE(MAX(updated_at),0) FROM assets WHERE repo=?1 AND component=?2 AND uploader!='system')
			WHERE repo=?1 AND name=?2`, x.Repo, x.Component); err != nil {
			return err
		}
	}
	return nil
}

// removeAssets deletes assets, then rebuilds metadata (apt/yum indexes, npm packuments, Maven
// maven-metadata.xml) of affected hosted repos.
func (a *App) removeAssets(where string, args ...any) ([]*Asset, error) {
	list, err := a.deleteAssets(where, args...)
	if rerr := a.afterDelete(list); err == nil {
		err = rerr
	}
	return list, err
}

// afterDelete brings generated metadata in line with deleted assets. Deleting in several steps needs it once, at the end.
func (a *App) afterDelete(list []*Asset) error {
	comps := map[string]map[string]bool{} // repo -> components that lost a version
	for _, x := range list {
		if comps[x.Repo] == nil {
			comps[x.Repo] = map[string]bool{}
		}
		if x.Version != "" && x.Uploader != "system" {
			comps[x.Repo][x.Component] = true
		}
	}
	for name, cs := range comps {
		repo, err := a.getRepo(name)
		if err != nil || repo.Type != "hosted" {
			continue
		}
		for c := range cs {
			switch repo.Format {
			case "npm":
				err = a.npmPrune(repo, c)
			case "maven":
				err = a.mavenRewriteMetadata(repo, c)
			}
			if err != nil {
				return err
			}
		}
		if repo.Format == "apt" || repo.Format == "yum" {
			if err := a.reindex(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---------- deleting a repository ----------

// startDrop makes a repository disappear at once and removes its files in the background, in batches: a
// repository of a million artifacts would otherwise block every upload for minutes. The returned channel
// closes when everything is gone. An interrupted deletion continues at the next start (see resumeDrops).
func (a *App) startDrop(repo *Repo, u *User) (<-chan struct{}, error) {
	if _, busy := a.dropping.LoadOrStore(repo.Name, true); busy {
		return nil, errNotFound
	}
	gone := *repo
	gone.Deleting, gone.RemotePassword = true, ""
	if err := a.saveRepo(&gone); err != nil {
		a.dropping.Delete(repo.Name)
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.dropRepo(repo.Name, u)
	}()
	return done, nil
}

// dropRepo keeps trying until everything is gone. Giving up would free the name while files are left, and a new
// repository of that name would inherit them.
func (a *App) dropRepo(name string, u *User) {
	defer a.dropping.Delete(name)
	n, failed := 0, 0
	for {
		start := time.Now()
		list, err := a.deleteSome(deleteBatch/5, "repo=?", name)
		if n += len(list); n > deleteBatch { // nobody waits for the rest: leave the disk and the lock to those who upload
			time.Sleep(time.Since(start))
		}
		if err == nil && len(list) == 0 {
			var gone bool
			if gone, err = a.dropEmptyRepo(name); gone {
				break
			}
		}
		if err == nil {
			failed = 0
			continue
		}
		if failed++; failed == 1 || failed%100 == 0 { // e.g. a full disk, or a database locked by a long VACUUM
			log.Printf("deleting repository %s: %v (trying again)", name, err)
		}
		time.Sleep(min(time.Duration(failed)*500*time.Millisecond, 30*time.Second))
	}
	a.audit(u, "repository.delete", name, n, "assets")
}

// dropEmptyRepo removes the repository itself, unless an upload that was already under way has just added a file:
// the database would remove that along with the repository, but leave its content on disk.
func (a *App) dropEmptyRepo(name string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var files bool
	if err := a.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM assets WHERE repo=?)`, name).Scan(&files); err != nil || files {
		return false, err
	}
	_, err := a.db.Exec(`DELETE FROM repositories WHERE name=?`, name)
	return err == nil, err
}

// resumeDrops finishes repository deletions that a restart interrupted.
func (a *App) resumeDrops() error {
	rows, err := a.db.Query(`SELECT name FROM repositories WHERE config->>'deleting'=1`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return err
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, n := range names {
		a.dropping.Store(n, true)
		go a.dropRepo(n, nil)
	}
	return nil
}

func (a *App) gcLocked(sha string) {
	var n int
	if a.db.QueryRow(`SELECT COUNT(*) FROM assets WHERE blob=?`, sha).Scan(&n) == nil && n == 0 {
		a.blobs.Delete(sha)
	}
}

// dlCount is the not yet written part of an asset's download counter.
type dlCount struct{ n, last int64 }

// markDownloaded counts a download in memory. Counters are written in batches (flushDownloads), so
// serving a file never waits for the database's single writer: a busy CI farm pulling cached
// artifacts would otherwise queue every download behind one UPDATE each.
func (a *App) markDownloaded(id int64) {
	a.dlMu.Lock()
	c := a.dlPending[id]
	a.dlPending[id] = dlCount{c.n + 1, time.Now().Unix()}
	a.dlMu.Unlock()
}

// flushDownloads writes the pending download counters in one transaction.
func (a *App) flushDownloads() {
	a.dlMu.Lock()
	pending := a.dlPending
	a.dlPending = map[int64]dlCount{}
	a.dlMu.Unlock()
	if len(pending) == 0 {
		return
	}
	saved := false
	defer func() {
		if saved {
			return
		}
		a.dlMu.Lock() // e.g. the database is locked by a long VACUUM: count them again next time
		for id, c := range pending {
			n := a.dlPending[id]
			a.dlPending[id] = dlCount{n.n + c.n, max(n.last, c.last)}
		}
		a.dlMu.Unlock()
	}()
	tx, err := a.db.Begin()
	if err != nil {
		return // shutting down
	}
	defer tx.Rollback()
	for id, c := range pending {
		if _, err := tx.Exec(`UPDATE assets SET downloads=downloads+?, last_downloaded=? WHERE id=?`, c.n, c.last, id); err != nil {
			log.Printf("recording downloads: %v", err)
			return
		}
		// the same count per day, for the artifact's download chart (skipped when the asset was just deleted)
		if _, err := tx.Exec(`INSERT INTO downloads_daily(asset_id, day, n) SELECT id, ?, ? FROM assets WHERE id=?
			ON CONFLICT(asset_id, day) DO UPDATE SET n=n+excluded.n`, c.last/86400, c.n, id); err != nil {
			log.Printf("recording daily downloads: %v", err)
			return
		}
	}
	if saved = tx.Commit() == nil; saved {
		a.assetGen.Add(1)
	}
}

// downloadFlusher writes download counters every couple of seconds until the database is closed.
func (a *App) downloadFlusher() {
	for range time.Tick(2 * time.Second) {
		if a.db.Ping() != nil {
			return
		}
		a.flushDownloads()
	}
}

// slowStat caches an aggregate over the assets table. One that is cheap to compute is recomputed as
// soon as assets have changed, so it is always exact. One that is expensive (slowStatCost or more) is
// recomputed at most every 20× the time it takes: half a second on a very large database means a
// refresh every ten seconds instead of on every page view.
const slowStatCost = 25 * time.Millisecond

type slowStat[T any] struct {
	mu   sync.Mutex
	key  string
	gen  int64
	at   time.Time
	cost time.Duration
	val  T
	ok   bool
}

func (s *slowStat[T]) get(key string, gen int64, compute func() (T, error)) (T, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ok && s.key == key && (s.gen == gen || (s.cost >= slowStatCost && time.Since(s.at) < min(20*s.cost, 30*time.Second))) {
		return s.val, nil
	}
	start := time.Now()
	v, err := compute()
	if err != nil {
		return v, err
	}
	s.key, s.gen, s.at, s.cost, s.val, s.ok = key, gen, time.Now(), time.Since(start), v, true
	return v, nil
}

func (a *App) readAsset(x *Asset) ([]byte, error) {
	f, err := a.blobs.Open(x.Blob)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// ---------- settings & audit ----------

type Settings struct {
	AnonymousAccess bool   `json:"anonymousAccess"` // anonymous read access to non-private repositories
	BaseURL         string `json:"baseUrl"`         // public URL override, e.g. https://repo.example.com
	Banner          string `json:"banner"`          // optional notice shown to all users in the UI
	AuditRetention  int    `json:"auditRetentionDays"`
}

func (a *App) settings() Settings {
	s := Settings{AnonymousAccess: true, AuditRetention: 90}
	a.getJSON("settings", &s)
	return s
}

func (a *App) saveSettings(s Settings) error { return a.setJSON("settings", s) }

func (a *App) getJSON(key string, v any) bool {
	var s string
	if a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&s) != nil {
		return false
	}
	return json.Unmarshal([]byte(s), v) == nil
}

func (a *App) setJSON(key string, v any) error {
	b, _ := json.Marshal(v)
	_, err := a.db.Exec(`INSERT INTO settings(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(b))
	return err
}

// audit records an event and forwards it to matching webhooks and notification channels.
func (a *App) audit(u *User, action, target string, detail ...any) {
	who := "system"
	if u != nil {
		who = u.Username
	}
	d := strings.TrimSpace(fmt.Sprintln(detail...))
	ts := time.Now().Unix()
	a.db.Exec(`INSERT INTO events(ts, username, action, target, detail) VALUES(?,?,?,?,?)`, ts, who, action, target, d)
	e := Event{Event: action, Actor: who, Target: target, Detail: d, Timestamp: ts}
	a.emitWebhooks(e)
	a.emitNotifications(e)
}
