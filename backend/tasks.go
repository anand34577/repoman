package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
)

type taskDef struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Every       time.Duration `json:"-"`
	run         func(*App) (string, error)
}

type taskState struct {
	LastRun    int64  `json:"lastRun"`
	DurationMs int64  `json:"durationMs"`
	Result     string `json:"result"`
	Error      string `json:"error,omitempty"`
	Running    bool   `json:"running"`
}

var taskDefs = []taskDef{
	{"cleanup", "Run cleanup policies", "Applies every repository's cleanup policy: delete artifacts unused for N days and keep only the newest N versions per component.", time.Hour, (*App).cleanupAll},
	{"purge", "Purge expired data", "Deletes expired sessions and tokens, abandoned Docker uploads, and audit events past the retention period.", time.Hour, (*App).purge},
	{"blob-compact", "Compact blob store", "Removes stored files that no artifact uses anymore, for example after a crash, and old temporary files.", 24 * time.Hour, (*App).compactBlobs},
	{"storage-snapshot", "Record storage usage", "Stores each repository's size once a day so the Storage page can chart growth, and trims download history older than 400 days.", 24 * time.Hour, (*App).storageSnapshot},
	{"optimize-db", "Optimize database", "Compacts the database (SQLite VACUUM and ANALYZE) to free disk space and keep pages fast.", 7 * 24 * time.Hour, (*App).optimizeDB},
	{"blob-verify", "Verify blob store", "Checks the database, reads every stored file and compares it with its SHA-256 checksum. Damaged files are set aside: cached ones are downloaded again when needed, uploaded ones are listed so they can be uploaded again. Takes a while on a large store.", 0, (*App).verifyBlobs},
	{"deps-index", "Index package dependencies", "Reads every Maven pom, go.mod, conda package and hosted npm package to record what depends on what (the Dependents list on package pages). New uploads are indexed automatically.", 0, (*App).indexDepsAll},
	{"rebuild-indexes", "Rebuild hosted indexes", "Regenerates apt Release/Packages, yum repodata and npm package metadata for all hosted repositories.", 0, (*App).reindexAll},
}

// scheduler runs periodic tasks whose interval has elapsed.
func (a *App) scheduler() {
	var done bool
	if !a.getJSON("depsIndexed", &done) || !done { // first start with the dependency index: fill it once
		go a.runTask("deps-index")
	}
	for range time.Tick(time.Minute) {
		for _, t := range taskDefs {
			a.tasksMu.Lock()
			st := a.tasks[t.ID]
			due := t.Every > 0 && (st == nil || (!st.Running && time.Since(time.Unix(st.LastRun, 0)) >= t.Every))
			a.tasksMu.Unlock()
			if due {
				a.startTask(t.ID, true)
			}
		}
	}
}

func (a *App) runTask(id string) error { return a.startTask(id, false) }

func (a *App) startTask(id string, scheduled bool) error {
	var def *taskDef
	for i := range taskDefs {
		if taskDefs[i].ID == id {
			def = &taskDefs[i]
		}
	}
	if def == nil {
		return errNotFound
	}
	a.tasksMu.Lock()
	st := a.tasks[id]
	if st == nil {
		st = &taskState{}
		a.tasks[id] = st
	}
	if st.Running {
		a.tasksMu.Unlock()
		return httpErr{409, "task is already running"}
	}
	st.Running = true
	a.tasksMu.Unlock()

	start := time.Now()
	result, err := func() (res string, err error) {
		// tasks run on their own goroutines: a panic here would otherwise take the whole server down
		defer func() {
			if p := recover(); p != nil {
				log.Printf("task %s panicked: %v\n%s", id, p, debug.Stack())
				err = fmt.Errorf("internal error: %v", p)
			}
		}()
		if scheduled && id == "blob-compact" {
			return a.compactBlobsAuto()
		}
		return def.run(a)
	}()
	a.tasksMu.Lock()
	st.Running, st.LastRun, st.DurationMs, st.Result, st.Error = false, start.Unix(), time.Since(start).Milliseconds(), result, ""
	if err != nil {
		st.Error = err.Error()
		log.Printf("task %s: %v", id, err)
	}
	a.setJSON("tasks", a.tasks)
	a.tasksMu.Unlock()
	if err != nil {
		a.audit(nil, "task.failed", id, def.Name+":", err.Error())
	}
	return err
}

func (a *App) listTasksAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	type view struct {
		taskDef
		taskState
		Schedule string `json:"schedule"`
		NextRun  int64  `json:"nextRun"`
	}
	a.tasksMu.Lock()
	defer a.tasksMu.Unlock()
	out := []view{}
	for _, t := range taskDefs {
		v := view{taskDef: t, Schedule: "Manual"}
		if st := a.tasks[t.ID]; st != nil {
			v.taskState = *st
		}
		if t.Every > 0 {
			v.Schedule = map[time.Duration]string{time.Hour: "Hourly", 24 * time.Hour: "Daily", 7 * 24 * time.Hour: "Weekly"}[t.Every]
			v.NextRun = max(v.LastRun+int64(t.Every.Seconds()), time.Now().Unix())
		}
		out = append(out, v)
	}
	return out, nil
}

func (a *App) runTaskAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	id := r.PathValue("id")
	if !slices.ContainsFunc(taskDefs, func(t taskDef) bool { return t.ID == id }) {
		return nil, errNotFound
	}
	a.tasksMu.Lock()
	running := a.tasks[id] != nil && a.tasks[id].Running
	a.tasksMu.Unlock()
	if running {
		return nil, httpErr{409, "task is already running"}
	}
	go a.runTask(id)
	a.audit(u, "task.run", id)
	return map[string]bool{"started": true}, nil
}

// ---------- cleanup policies ----------

// cleanupCandidates returns what a repository's cleanup policy would delete (generated indexes excluded).
func (a *App) cleanupCandidates(r *Repo) ([]*Asset, error) {
	a.flushDownloads() // "unused for N days" must see downloads that are still only counted in memory
	var out []*Asset
	seen := map[int64]bool{}
	add := func(list []*Asset) {
		for _, x := range list {
			if !seen[x.ID] {
				seen[x.ID] = true
				out = append(out, x)
			}
		}
	}
	if r.CleanupDays > 0 {
		cutoff := time.Now().AddDate(0, 0, -r.CleanupDays).Unix()
		keep := ""
		if r.Type == "hosted" && r.Format == "npm" { // package metadata is rebuilt, and removed with the last version, by npmPrune
			keep = ` AND (path NOT LIKE '%/package.json' OR path LIKE '%/-/%')`
		}
		list, err := a.queryAssets(`WHERE repo=? AND uploader!='system' AND MAX(last_downloaded, updated_at) < ?`+keep, r.Name, cutoff)
		if err != nil {
			return nil, err
		}
		if r.Type == "hosted" && r.Format == "docker" {
			if list, err = a.dropUsedImages(r, list); err != nil {
				return nil, err
			}
		}
		add(list)
	}
	if r.RetainVersions > 0 {
		rows, err := a.db.Query(`SELECT component, version FROM assets WHERE repo=? AND component!='' AND version!='' AND uploader!='system'
			GROUP BY component, version ORDER BY component, MAX(created_at) DESC, MAX(id) DESC`, r.Name) // id: several versions uploaded in the same second
		if err != nil {
			return nil, err
		}
		var old [][2]string
		count := map[string]int{}
		for rows.Next() {
			var c, v string
			if err := rows.Scan(&c, &v); err != nil {
				rows.Close()
				return nil, err
			}
			if count[c]++; count[c] > r.RetainVersions {
				old = append(old, [2]string{c, v})
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		for _, cv := range old {
			list, err := a.queryAssets(`WHERE repo=? AND component=? AND version=?`, r.Name, cv[0], cv[1])
			if err != nil {
				return nil, err
			}
			add(list)
		}
	}
	return out, nil
}

// dropUsedImages removes from a hosted Docker repository's unused files those that belong to an image in use.
// Clients skip layers they already have, and may read a tag only by its digest, so the parts of an image
// pulled every day can look unused on their own.
func (a *App) dropUsedImages(r *Repo, unused []*Asset) ([]*Asset, error) {
	candidate := map[int64]bool{}
	for _, x := range unused {
		candidate[x.ID] = true
	}
	inUse := map[string]map[string]bool{} // image -> content its used manifests need; nil: keep everything
	needs := func(image string) (map[string]bool, error) {
		manifests, err := a.assetsUnder(r.Name, image+"/manifests/")
		if err != nil {
			return nil, err
		}
		byBlob, used, todo := map[string]*Asset{}, map[string]bool{}, []string{}
		for _, m := range manifests {
			byBlob[m.Blob] = m
			if !candidate[m.ID] {
				todo = append(todo, m.Blob)
			}
		}
		for len(todo) > 0 {
			sha := todo[len(todo)-1]
			todo = todo[:len(todo)-1]
			if used[sha] {
				continue
			}
			used[sha] = true
			m := byBlob[sha]
			if m == nil { // a layer or config
				continue
			}
			data, err := a.readAsset(m)
			if err != nil { // what it needs is unknown: keep the whole image rather than break it
				log.Printf("cleanup of %s: keeping image %s, its manifest is unreadable: %v", r.Name, image, err)
				return nil, nil
			}
			type ref struct{ Digest string }
			var doc struct {
				Config    ref
				Layers    []ref
				Manifests []ref // multi-platform index
				FSLayers  []struct{ BlobSum string }
			}
			json.Unmarshal(data, &doc)
			for _, d := range append(append(doc.Layers, doc.Manifests...), doc.Config) {
				todo = append(todo, strings.TrimPrefix(d.Digest, "sha256:"))
			}
			for _, d := range doc.FSLayers {
				todo = append(todo, strings.TrimPrefix(d.BlobSum, "sha256:"))
			}
		}
		return used, nil
	}
	var out []*Asset
	for _, x := range unused {
		used, ok := inUse[x.Component]
		if !ok {
			var err error
			if used, err = needs(x.Component); err != nil {
				return nil, err
			}
			inUse[x.Component] = used
		}
		if used != nil && !used[x.Blob] {
			out = append(out, x)
		}
	}
	return out, nil
}

func (a *App) cleanup(r *Repo) (int, int64, error) {
	list, err := a.cleanupCandidates(r)
	if err != nil || len(list) == 0 {
		return 0, 0, err
	}
	var bytes int64
	gone, err := a.deleteListed(list, true)
	for _, x := range gone {
		bytes += x.Size
	}
	return len(gone), bytes, err
}

// deleteListed deletes the given assets in steps and then updates generated metadata once. With unchanged it
// spares those that were replaced or used since they were listed: between listing and deleting, minutes can pass.
func (a *App) deleteListed(list []*Asset, unchanged bool) (gone []*Asset, err error) {
	for i := 0; i < len(list) && err == nil; i += deleteBatch / 2 {
		part := list[i:min(i+deleteBatch/2, len(list))]
		args := []any{}
		for _, x := range part {
			args = append(args, x.ID)
		}
		where := `id IN (` + placeholders(len(part)) + `)`
		if unchanged {
			a.flushDownloads()
			where += ` AND (id, updated_at, last_downloaded) IN (VALUES ` + strings.TrimSuffix(strings.Repeat("(?,?,?),", len(part)), ",") + `)`
			for _, x := range part {
				args = append(args, x.ID, x.UpdatedAt, x.LastDownloaded)
			}
		}
		var some []*Asset
		some, err = a.deleteAssets(where, args...)
		gone = append(gone, some...)
	}
	if rerr := a.afterDelete(gone); err == nil {
		err = rerr
	}
	return gone, err
}

func (a *App) cleanupAll() (string, error) {
	repos, err := a.listRepos()
	if err != nil {
		return "", err
	}
	total, bytes := 0, int64(0)
	var failed []error // one repository's problem must not stop the cleanup of the others
	for _, r := range repos {
		if r.CleanupDays == 0 && r.RetainVersions == 0 {
			continue
		}
		n, b, err := a.cleanup(r)
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", r.Name, err))
		}
		if n > 0 {
			a.audit(nil, "cleanup", r.Name, n, "assets")
		}
		total, bytes = total+n, bytes+b
	}
	if total == 0 {
		return "Nothing to delete", errors.Join(failed...)
	}
	return fmt.Sprintf("Deleted %s (%s)", counted(total, "artifact"), humanBytes(bytes)), errors.Join(failed...)
}

// ---------- maintenance ----------

func (a *App) purge() (string, error) {
	now := time.Now()
	res, err := a.db.Exec(`DELETE FROM tokens WHERE expires_at > 0 AND expires_at < ?`, now.Unix())
	if err != nil {
		return "", err
	}
	tokens, _ := res.RowsAffected()
	days := a.settings().AuditRetention
	var events int64
	if days > 0 {
		res, err = a.db.Exec(`DELETE FROM events WHERE ts < ?`, now.AddDate(0, 0, -days).Unix())
		if err != nil {
			return "", err
		}
		events, _ = res.RowsAffected()
	}
	uploads := 0
	entries, _ := os.ReadDir(a.uploads)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > 24*time.Hour {
			os.Remove(filepath.Join(a.uploads, e.Name()))
			uploads++
		}
	}
	a.negCache.Range(func(k, v any) bool {
		if now.After(v.(time.Time)) {
			a.negCache.Delete(k)
		}
		return true
	})
	a.authMu.Lock() // forget finished lockouts and expired credential-cache entries
	for ip, f := range a.fails {
		if now.Sub(f.first) > 15*time.Minute {
			delete(a.fails, ip)
		}
	}
	for k, c := range a.authCache {
		if now.After(c.exp) {
			delete(a.authCache, k)
		}
	}
	a.authMu.Unlock()
	if tokens+events+int64(uploads) == 0 {
		return "Nothing had expired", nil
	}
	return fmt.Sprintf("Removed %d expired tokens/sessions, %d audit events, %d abandoned uploads", tokens, events, uploads), nil
}

var shaName = regexp.MustCompile(`^[0-9a-f]{64}$`)

// orphanGrace is how long the daily run leaves unreferenced content alone: when a slightly older database was
// restored by mistake, everything uploaded since is still there for the right one.
const orphanGrace = 7 * 24 * time.Hour

// compactBlobsAuto is the daily run, which nobody watches. A few unreferenced files are left by crashes; many mean
// that this is the wrong database, and deleting them would destroy the artifacts for good.
func (a *App) compactBlobsAuto() (string, error) {
	total, orphans := 0, 0
	err := filepath.WalkDir(a.blobs.dir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() || !shaName.MatchString(d.Name()) {
			return nil
		}
		used := true
		if err := a.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM assets WHERE blob=?)`, d.Name()).Scan(&used); err != nil {
			return err
		}
		if total++; !used {
			orphans++
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if orphans > 10 && orphans*4 > total {
		return "", fmt.Errorf("%d of %d content files belong to no artifact. That many suggest that an old or empty database is in use, so nothing was deleted. "+
			"Restore the right database, or run this task yourself to delete the files", orphans, total)
	}
	return a.compact(orphanGrace)
}

func (a *App) compactBlobs() (string, error) { return a.compact(0) }

func (a *App) compact(grace time.Duration) (string, error) {
	removed, freed, err := a.scanBlobs(true, grace)
	if err == nil {
		_, err = a.db.Exec(`DELETE FROM blob_sums WHERE NOT EXISTS (SELECT 1 FROM assets WHERE blob=blob_sums.sha)`)
	}
	if removed == 0 {
		return "No unused files found", err
	}
	return fmt.Sprintf("Removed %s, freed %s", counted(removed, "unused file"), humanBytes(freed)), err
}

// verifyBlobs reads every content file and compares it with the checksum it is stored under.
func (a *App) verifyBlobs() (string, error) {
	if err := checkDatabase(a.db.DB); err != nil {
		return "", err
	}
	checked, recached, last := 0, 0, ""
	var bad []string
	for {
		type file struct{ sha, example string }
		var page []file
		rows, err := a.db.Query(`SELECT blob, MIN(repo || '/' || path) FROM assets WHERE blob>? GROUP BY blob ORDER BY blob LIMIT 500`, last)
		if err != nil {
			return "", err
		}
		for rows.Next() {
			var f file
			rows.Scan(&f.sha, &f.example)
			page = append(page, f)
		}
		rows.Close() // not held open while files are read: that can take hours
		if len(page) == 0 {
			break
		}
		last = page[len(page)-1].sha
		for _, f := range page {
			checked++
			sum, err := a.hashBlob(f.sha)
			switch {
			case err == nil && sum == f.sha:
				continue
			case err != nil && !os.IsNotExist(err): // unreadable is not proof of damage: leave it where it is
				bad = append(bad, f.example+" ("+err.Error()+")")
				continue
			}
			a.mu.Lock()
			if err == nil {
				err = a.blobs.SetAside(f.sha)
			}
			a.mu.Unlock()
			if err != nil && !os.IsNotExist(err) {
				return "", err
			}
			n, err := a.deleteAssets(`blob=? AND uploader='proxy'`, f.sha) // a cached copy is simply fetched again
			if err != nil {
				return "", err
			}
			recached += len(n)
			var left int
			a.db.QueryRow(`SELECT COUNT(*) FROM assets WHERE blob=?`, f.sha).Scan(&left)
			if left > 0 {
				bad = append(bad, f.example)
			}
		}
	}
	note := ""
	if recached > 0 {
		note = fmt.Sprintf(" %d damaged cached files were removed and will be downloaded again when needed.", recached)
	}
	if len(bad) == 0 {
		return fmt.Sprintf("Checked %d content files: every uploaded file is intact.%s", checked, note), nil
	}
	return fmt.Sprintf("%d of %d content files are missing or damaged; upload them again to repair them: %s.%s", len(bad), checked, strings.Join(bad[:min(5, len(bad))], ", "), note),
		fmt.Errorf("%d missing or damaged content files", len(bad))
}

func (a *App) hashBlob(sha string) (string, error) {
	f, err := a.blobs.Open(sha)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}

func (a *App) reindexAll() (string, error) {
	repos, err := a.listRepos()
	if err != nil {
		return "", err
	}
	n := 0
	var failed []error
	for _, r := range repos {
		if r.Type == "hosted" && (r.Format == "apt" || r.Format == "yum" || r.Format == "npm") {
			if err := a.reindex(r.Name); err != nil {
				failed = append(failed, fmt.Errorf("%s: %w", r.Name, err))
				continue
			}
			n++
		}
	}
	return fmt.Sprintf("Rebuilt indexes of %d repositories", n), errors.Join(failed...)
}

func (a *App) optimizeDB() (string, error) {
	if a.searchIndex { // merge the search index's segments; cheap when there is little to merge
		if _, err := a.db.Exec(`INSERT INTO assets_fts(assets_fts) VALUES('optimize')`); err != nil {
			return "", err
		}
	}
	if err := a.recountTotals(); err != nil {
		return "", err
	}
	if _, err := a.db.Exec(`VACUUM`); err != nil {
		return "", err
	}
	if _, err := a.db.Exec(`ANALYZE`); err != nil {
		return "", err
	}
	return "Database vacuumed and analyzed", nil
}

func counted(n int, one string) string {
	if n != 1 {
		one += "s"
	}
	return strconv.Itoa(n) + " " + one
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
