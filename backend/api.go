package main

import (
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func jsonString(v any) string { b, _ := json.Marshal(v); return string(b) }

// placeholders returns "?,?,?" for n args (n >= 1).
func placeholders(n int) string { return "?" + strings.Repeat(",?", n-1) }

func anySlice(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

// pageParams reads ?offset= and ?limit= for list endpoints; limit defaults to def and is capped at 1000.
func pageParams(r *http.Request, def int) (limit, offset int) {
	limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ = strconv.Atoi(r.URL.Query().Get("offset"))
	if limit <= 0 {
		limit = def
	}
	return min(limit, 1000), max(offset, 0)
}

func setTotal(w http.ResponseWriter, n int) { w.Header().Set("X-Total-Count", strconv.Itoa(n)) }

// maxCount caps match counts so totals stay cheap on tables with millions of rows; clients show "10,000+".
const maxCount = 10000

// setCappedTotal counts the rows of a "FROM … WHERE …" clause, stopping at maxCount+1.
func (a *App) setCappedTotal(w http.ResponseWriter, from string, args ...any) error {
	var n int
	err := a.db.QueryRow(`SELECT COUNT(*) FROM (SELECT 1 `+from+` LIMIT `+strconv.Itoa(maxCount+1)+`)`, args...).Scan(&n)
	setTotal(w, n)
	return err
}

// setPageTotal sets X-Total-Count for a page that was just read. A page that came back short is the
// last one, so the total is known without scanning the table a second time to count.
func (a *App) setPageTotal(w http.ResponseWriter, got, limit, offset int, from string, args ...any) error {
	if got < limit && (got > 0 || offset == 0) {
		setTotal(w, min(offset+got, maxCount+1))
		return nil
	}
	return a.setCappedTotal(w, from, args...)
}

// ---------- repositories ----------

type repoView struct {
	*Repo
	AssetCount int64        `json:"assetCount"`
	Size       int64        `json:"size"`
	Downloads  int64        `json:"downloads"`
	Status     string       `json:"status"` // online, offline, degraded
	Health     *proxyHealth `json:"health,omitempty"`
	Access     string       `json:"access"` // caller's level: read or write
}

var repoNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

var (
	distributionRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
	goUploadRe     = regexp.MustCompile(`/@v/v[^/]+\.(zip|mod|info)$`)
)

func redact(r *Repo) *Repo {
	c := *r
	c.RemotePassword = ""
	return &c
}

// repoFor loads the {name} repository and checks the caller may read (or write) it.
func (a *App) repoFor(r *http.Request, u *User, write bool) (*Repo, error) {
	repo, err := a.getRepo(r.PathValue("name"))
	if err != nil || !a.can(u, repo, false) {
		return nil, errNotFound
	}
	if write && !a.can(u, repo, true) {
		return nil, httpErr{403, "you don't have write access to " + repo.Name}
	}
	return repo, nil
}

func (a *App) view(u *User, repo *Repo, stats map[string]repoView) repoView {
	v := stats[repo.Name]
	if repo.Type == "group" { // a group stores nothing itself: show what its members hold
		v = repoView{}
		for _, n := range a.holders(repo) {
			v.AssetCount += stats[n].AssetCount
			v.Size += stats[n].Size
			v.Downloads += stats[n].Downloads
		}
	}
	v.Repo = redact(repo)
	v.Status, v.Health = a.status(repo)
	v.Access = a.access(u, repo)
	return v
}

// repoStats returns artifact count, bytes and downloads per repository. Callers must not modify the map.
func (a *App) repoStats() (map[string]repoView, error) {
	return a.repoTotals.get("", a.assetGen.Load(), func() (map[string]repoView, error) {
		stats := map[string]repoView{}
		rows, err := a.db.Query(`SELECT repo, assets, size, downloads FROM repo_totals WHERE repo!=''`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			var v repoView
			if err := rows.Scan(&name, &v.AssetCount, &v.Size, &v.Downloads); err != nil {
				return nil, err
			}
			stats[name] = v
		}
		return stats, rows.Err()
	})
}

// repoIn restricts a query to the repositories a caller may read: " AND <col> IN (…)" with its arguments.
// When that is every repository the clause is left out, so the planner is free to walk an ORDER BY index
// instead of visiting each repository in turn.
func repoIn(col string, repos []string, all bool) (string, []any) {
	switch {
	case all:
		return "", nil
	case len(repos) == 0:
		return " AND 0", nil
	}
	return " AND " + col + " IN (" + placeholders(len(repos)) + ")", anySlice(repos)
}

// storedTotals counts the distinct content files behind the given repositories and their bytes on disk.
func (a *App) storedTotals(repos []string, all bool) (files, bytes int64, err error) {
	if all { // every repository: kept as a running total
		if err := a.db.QueryRow(`SELECT assets, size FROM repo_totals WHERE repo=''`).Scan(&files, &bytes); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, 0, err
		}
		return files, bytes, nil
	}
	in, args := repoIn("repo", repos, all)
	v, err := a.storedBytes.get(strings.Join(repos, "\x00"), a.assetGen.Load(), func() (v [2]int64, err error) {
		err = a.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(size),0) FROM (SELECT MAX(size) AS size FROM assets WHERE 1`+in+` GROUP BY blob)`, args...).Scan(&v[0], &v[1])
		return v, err
	})
	return v[0], v[1], err
}

func (a *App) listReposAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	repos, err := a.listRepos()
	if err != nil {
		return nil, err
	}
	stats, err := a.repoStats()
	if err != nil {
		return nil, err
	}
	out := []repoView{}
	for _, repo := range repos {
		if a.can(u, repo, false) {
			out = append(out, a.view(u, repo, stats))
		}
	}
	return out, nil
}

func (a *App) getRepoAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	repo, err := a.repoFor(r, u, false)
	if err != nil {
		return nil, err
	}
	stats, err := a.repoStats()
	if err != nil {
		return nil, err
	}
	return a.view(u, repo, stats), nil
}

// groupContains reports whether a group has the named repository among its members, however deeply nested.
func (a *App) groupContains(g *Repo, name string, seen map[string]bool) bool {
	if g.Type != "group" || seen[g.Name] {
		return false
	}
	seen[g.Name] = true
	for _, m := range g.Members {
		if m == name {
			return true
		}
		if mr, err := a.getRepo(m); err == nil && a.groupContains(mr, name, seen) {
			return true
		}
	}
	return false
}

func (a *App) validateRepo(r *Repo) error {
	if !repoNameRe.MatchString(r.Name) {
		return httpErr{400, "name must start with a letter or digit and contain only lowercase letters, digits, '.', '_' or '-'"}
	}
	if !slices.Contains(formats, r.Format) {
		return httpErr{400, "unsupported format " + r.Format}
	}
	if r.Format == "lfs" && r.Type != "hosted" {
		return httpErr{400, "Git LFS repositories can only be hosted"}
	}
	switch r.Type {
	case "hosted":
		r.RemoteURL, r.RemoteUsername, r.RemotePassword, r.Members = "", "", "", nil
		if r.Format == "apt" {
			if r.Distribution == "" {
				r.Distribution = "stable"
			}
			if !distributionRe.MatchString(r.Distribution) {
				return httpErr{400, "distribution must be lowercase, e.g. stable or bookworm"}
			}
		}
	case "proxy":
		u, err := url.Parse(r.RemoteURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return httpErr{400, "proxy repositories need a valid http(s) remote URL"}
		}
		r.Members, r.QuotaMB = nil, 0
	case "group":
		if r.Format == "apt" || r.Format == "yum" || r.Format == "alpine" {
			return httpErr{400, r.Format + " repositories can't be grouped: their signed indexes can't be merged. Configure clients with several sources instead."}
		}
		if r.Format == "conda" {
			return httpErr{400, "conda repositories can't be grouped: public channel indexes are too large to merge (conda-forge's noarch index alone is about 29 MB compressed). List several channels in .condarc instead (conda searches them in order)."}
		}
		r.RemoteURL, r.RemoteUsername, r.RemotePassword, r.QuotaMB, r.CleanupDays, r.RetainVersions = "", "", "", 0, 0, 0
		if len(r.Members) == 0 {
			return httpErr{400, "a group needs at least one member"}
		}
		for _, m := range r.Members {
			mr, err := a.getRepo(m)
			if err != nil || m == r.Name || mr.Format != r.Format {
				return httpErr{400, "invalid group member: " + m}
			}
			if a.groupContains(mr, r.Name, map[string]bool{}) {
				return httpErr{400, "group " + m + " already contains " + r.Name + ": groups can't contain each other"}
			}
		}
	default:
		return httpErr{400, "type must be hosted, proxy or group"}
	}
	if r.Format != "apt" || r.Type != "hosted" {
		r.Distribution = ""
	}
	if r.MetadataTTL < 0 || r.CleanupDays < 0 || r.RetainVersions < 0 || r.QuotaMB < 0 {
		return httpErr{400, "numeric settings must not be negative"}
	}
	return nil
}

func (a *App) createRepoAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	var repo Repo
	if err := readJSON(r, &repo); err != nil {
		return nil, err
	}
	if repo.Name == "new" { // the address of the web UI's form for a new repository
		return nil, httpErr{400, "the name new is reserved"}
	}
	if _, err := a.getRepo(repo.Name); err == nil {
		return nil, httpErr{409, "a repository named " + repo.Name + " already exists"}
	}
	if err := a.validateRepo(&repo); err != nil {
		return nil, err
	}
	repo.CreatedAt, repo.InvalidatedAt, repo.Deleting = time.Now().Unix(), 0, false
	if err := a.saveRepo(&repo); err != nil {
		return nil, err
	}
	if err := a.reindex(repo.Name); err != nil { // empty apt/yum indexes so clients can connect right away
		return nil, err
	}
	a.audit(u, "repository.create", repo.Name, repo.Format, repo.Type)
	return redact(&repo), nil
}

func (a *App) updateRepoAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	old, err := a.getRepo(r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	var repo Repo
	if err := readJSON(r, &repo); err != nil {
		return nil, err
	}
	// name, format and type are fixed after creation
	repo.Name, repo.Format, repo.Type, repo.CreatedAt, repo.InvalidatedAt = old.Name, old.Format, old.Type, old.CreatedAt, old.InvalidatedAt
	repo.Deleting = false
	if repo.RemotePassword == "" && repo.RemoteUsername == old.RemoteUsername {
		repo.RemotePassword = old.RemotePassword // blank means "unchanged"
	}
	if err := a.validateRepo(&repo); err != nil {
		return nil, err
	}
	if err := a.saveRepo(&repo); err != nil {
		return nil, err
	}
	if repo.Distribution != old.Distribution {
		a.reindex(repo.Name)
	}
	if repo.RemoteURL != old.RemoteURL { // what the old upstream lacked or how it failed says nothing about the new one
		a.forgetNotFound(repo.Name)
		a.health.Delete(repo.Name)
	}
	a.audit(u, "repository.update", repo.Name)
	return redact(&repo), nil
}

func (a *App) deleteRepoAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	repo, err := a.getRepo(r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	all, err := a.listRepos()
	if err != nil {
		return nil, err
	}
	for _, g := range all { // first out of its groups: a member left behind would let in a later repository of the same name
		if i := slices.Index(g.Members, repo.Name); i >= 0 {
			g.Members = slices.Delete(g.Members, i, i+1)
			if err := a.saveRepo(g); err != nil {
				return nil, err
			}
		}
	}
	done, err := a.startDrop(repo, u)
	if err != nil {
		return nil, err
	}
	a.health.Delete(repo.Name)
	a.forgetNotFound(repo.Name) // a new repository of the same name starts with a clean slate
	a.quotaWarned.Delete(repo.Name)
	select { // a small repository is gone by the time the caller gets an answer
	case <-done:
		return nil, nil
	case <-time.After(3 * time.Second):
		return map[string]bool{"deleting": true}, nil
	}
}

func (a *App) testRemoteAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	var repo Repo
	if err := readJSON(r, &repo); err != nil {
		return nil, err
	}
	if repo.RemotePassword == "" && repo.Name != "" { // testing a saved repo with an unchanged password
		if old, err := a.getRepo(repo.Name); err == nil && old.RemoteUsername == repo.RemoteUsername {
			repo.RemotePassword = old.RemotePassword
		}
	}
	if pu, err := url.Parse(repo.RemoteURL); err != nil || pu.Host == "" {
		return remoteTest{Message: "Enter a complete URL such as https://repo.example.com"}, nil
	}
	res := a.testRemote(r.Context(), &repo)
	if repo.Name != "" { // only the saved upstream says something about the repository's health, not a URL being tried out
		if old, err := a.getRepo(repo.Name); err == nil && old.RemoteURL == repo.RemoteURL &&
			old.RemoteUsername == repo.RemoteUsername && old.RemotePassword == repo.RemotePassword {
			a.recordHealth(repo.Name, map[bool]error{false: errString(res.Message)}[res.OK])
		}
	}
	return res, nil
}

// forgetNotFound drops a proxy's cached "not found" answers.
func (a *App) forgetNotFound(repo string) {
	a.negCache.Range(func(k, _ any) bool {
		if strings.HasPrefix(k.(string), repo+"\x00") {
			a.negCache.Delete(k)
		}
		return true
	})
}

type errString string

func (e errString) Error() string { return string(e) }

type browseEntry struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Folder bool   `json:"folder"`
	Count  int    `json:"count,omitempty"` // assets under a folder
	Size   int64  `json:"size,omitempty"`  // bytes under a folder
	Asset  *Asset `json:"asset,omitempty"`
}

// servedBy is a condition (alias a) that lists a path held by several members of a group once: as the member that
// would serve it, the first in order.
func servedBy(members []string) (string, []any) {
	if len(members) < 2 {
		return "", nil
	}
	order := "," + strings.Join(members, ",") + ","
	return ` AND NOT EXISTS (SELECT 1 FROM assets b WHERE b.path=a.path AND b.repo IN (` + placeholders(len(members)) + `)
		AND instr(?, ',' || b.repo || ',') < instr(?, ',' || a.repo || ','))`, append(anySlice(members), order, order)
}

// browseAPI lists one folder: subfolders first, then files, each by name. Folders are folded in SQL, so a
// folder holding a million artifacts returns one page without loading them; ?q= filters names, ?offset=/?limit= page.
func (a *App) browseAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	repo, err := a.repoFor(r, u, false)
	if err != nil {
		return nil, err
	}
	prefix := strings.Trim(r.URL.Query().Get("path"), "/")
	if prefix != "" {
		prefix += "/"
	}
	filter := strings.ToLower(r.URL.Query().Get("q"))
	limit, offset := pageParams(r, 1000)
	held, hargs := a.repoIs(repo)
	// subfolders, added up from the running totals of the folders below this one
	start := utf8.RuneCountInString(prefix) + 1 // substr counts characters, not bytes
	below, bargs := ` AND dir>''`, []any{}
	if prefix != "" {
		_, bargs = prefixWhere(prefix)
		below = ` AND dir>? AND dir<?`
	}
	rows, err := a.db.Query(`SELECT substr(rest, 1, instr(rest, '/')-1) AS name, SUM(assets), SUM(size)
		FROM (SELECT substr(dir, ?) AS rest, assets, size FROM folders WHERE `+held+below+`) GROUP BY name ORDER BY name`,
		append(append([]any{start}, hargs...), bargs...)...)
	if err != nil {
		return nil, err
	}
	folders := []*browseEntry{}
	for rows.Next() {
		e := &browseEntry{Folder: true}
		rows.Scan(&e.Name, &e.Count, &e.Size)
		if strings.Contains(strings.ToLower(e.Name), filter) {
			e.Path = prefix + e.Name
			folders = append(folders, e)
		}
	}
	rows.Close()

	members := a.holders(repo)
	files, fargs := `WHERE `+held+` AND `+dirOf("a.path")+`=?`, append(append([]any{}, hargs...), prefix)
	if filter != "" {
		files += ` AND substr(a.path, ?) LIKE ? ESCAPE '\'`
		fargs = append(fargs, start, "%"+likeEscape(filter)+"%")
	}
	once, oargs := servedBy(members)
	files, fargs = files+once, append(fargs, oargs...)
	var nfiles int
	if filter == "" && len(members) == 1 {
		a.db.QueryRow(`SELECT assets FROM folders WHERE repo=? AND dir=?`, members[0], prefix).Scan(&nfiles)
	} else if err := a.db.QueryRow(`SELECT COUNT(*) FROM assets a `+files, fargs...).Scan(&nfiles); err != nil {
		return nil, err
	}
	setTotal(w, len(folders)+nfiles)

	out := folders[min(offset, len(folders)):min(offset+limit, len(folders))]
	if room := limit - len(out); room > 0 {
		list, err := a.queryAssets(files+` ORDER BY path LIMIT ? OFFSET ?`, append(fargs, room, max(0, offset-len(folders)))...)
		if err != nil {
			return nil, err
		}
		for _, x := range list {
			out = append(out, &browseEntry{Name: x.Path[len(prefix):], Path: x.Path, Asset: x})
		}
	}
	return out, nil
}

// assetAPI returns one artifact by path, for deep links into folders too large for one page.
func (a *App) assetAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	repo, err := a.repoFor(r, u, false)
	if err != nil {
		return nil, err
	}
	for _, n := range a.holders(repo) {
		if x, err := a.findAsset(n, r.URL.Query().Get("path")); err == nil {
			return x, nil
		}
	}
	return nil, errNotFound
}

type versionView struct {
	Version   string `json:"version"`
	Assets    int    `json:"assets"`
	Size      int64  `json:"size"`
	Downloads int64  `json:"downloads"`
	UpdatedAt int64  `json:"updatedAt"`
}

type componentView struct {
	Name      string        `json:"name"`
	Versions  []versionView `json:"versions"` // the newest maxVersions
	NVersions int           `json:"versionCount"`
	Assets    int           `json:"assets"`
	Size      int64         `json:"size"`
	Downloads int64         `json:"downloads"`
	UpdatedAt int64         `json:"updatedAt"`
}

var componentSort = map[string]string{
	"name": "name", "updated": "MAX(updated_at) DESC", "downloads": "SUM(downloads) DESC", "size": "SUM(size) DESC",
}

// maxVersions bounds the versions sent along with a package; /package/versions pages through all of them.
const maxVersions = 100

// componentsAPI groups a repository's assets by component and version, one page of components at a time.
func (a *App) componentsAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	repo, err := a.repoFor(r, u, false)
	if err != nil {
		return nil, err
	}
	limit, offset := pageParams(r, 1000)
	order := componentSort[r.URL.Query().Get("sort")]
	if order == "" {
		order = "name"
	}
	if order != "name" {
		order += ", name"
	}
	held, hargs := a.repoIs(repo)
	where, args := `WHERE `+held, append([]any{}, hargs...)
	if q := r.URL.Query().Get("q"); q != "" {
		where += ` AND name LIKE ? ESCAPE '\'`
		args = append(args, "%"+likeEscape(q)+"%")
	}
	var total int
	if err := a.db.QueryRow(`SELECT COUNT(DISTINCT name) FROM components `+where, args...).Scan(&total); err != nil {
		return nil, err
	}
	setTotal(w, total)
	rows, err := a.db.Query(`SELECT name, SUM(assets), SUM(size), SUM(downloads), MAX(updated_at) FROM components `+where+`
		GROUP BY name ORDER BY `+order+` LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	out := []*componentView{}
	byName := map[string]*componentView{}
	names := []any{}
	for rows.Next() {
		c := &componentView{Versions: []versionView{}}
		rows.Scan(&c.Name, &c.Assets, &c.Size, &c.Downloads, &c.UpdatedAt)
		out = append(out, c)
		byName[c.Name] = c
		names = append(names, c.Name)
	}
	rows.Close()
	if len(out) == 0 {
		return out, nil
	}
	rows, err = a.db.Query(`SELECT component, version, COUNT(*), SUM(size), SUM(downloads), MAX(updated_at) FROM assets
		WHERE `+held+` AND uploader!='system' AND version!='' AND component IN (`+placeholders(len(names))+`)
		GROUP BY component, version ORDER BY component, MAX(created_at) DESC`, append(append([]any{}, hargs...), names...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var v versionView
		rows.Scan(&name, &v.Version, &v.Assets, &v.Size, &v.Downloads, &v.UpdatedAt)
		c := byName[name]
		if c.NVersions++; c.NVersions <= maxVersions {
			c.Versions = append(c.Versions, v)
		}
	}
	return out, rows.Err()
}

func (a *App) deleteComponentAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	repo, err := a.repoFor(r, u, true)
	if err != nil {
		return nil, err
	}
	comp, ver := r.URL.Query().Get("component"), r.URL.Query().Get("version")
	if comp == "" {
		return nil, httpErr{400, "component is required"}
	}
	var list []*Asset
	if ver == "" {
		list, err = a.removeAssets(`repo=? AND component=?`, repo.Name, comp)
	} else {
		list, err = a.removeAssets(`repo=? AND component=? AND version=?`, repo.Name, comp, ver)
	}
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, errNotFound
	}
	a.audit(u, "component.delete", repo.Name+"/"+comp, ver, len(list), "assets")
	return map[string]int{"deleted": len(list)}, nil
}

// uploadAPI accepts browser uploads for hosted repositories of path-based or package-file formats.
func (a *App) uploadAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	repo, err := a.repoFor(r, u, true)
	if err != nil {
		return nil, err
	}
	if repo.Type != "hosted" || !slices.Contains([]string{"raw", "maven", "apt", "yum", "go", "conda", "alpine", "huggingface"}, repo.Format) {
		return nil, httpErr{400, "browser upload isn't available for " + repo.Format + " " + repo.Type + " repositories; use the native client shown under Setup"}
	}
	if err := a.checkWritable(repo); err != nil {
		return nil, err
	}
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		return nil, httpErr{400, "invalid upload"}
	}
	defer r.MultipartForm.RemoveAll()
	dir := strings.Trim(r.FormValue("path"), "/")
	files := r.MultipartForm.File["file"]
	if len(files) == 0 {
		return nil, httpErr{400, "no files selected"}
	}
	stored := []string{}
	// apt and yum indexes are rebuilt once for the whole batch, also when a later file is rejected
	defer func() {
		if len(stored) > 0 && (repo.Format == "apt" || repo.Format == "yum") {
			if err := a.reindex(repo.Name); err != nil {
				log.Printf("upload to %s: rebuilding the index failed: %v", repo.Name, err)
			}
		}
	}()
	for _, fh := range files {
		name := path.Base(fh.Filename)
		f, err := fh.Open()
		if err != nil {
			return nil, err
		}
		var x *Asset
		switch repo.Format {
		case "apt":
			x, err = a.storeDeb(repo, f, u)
		case "yum":
			target := ""
			if dir != "" {
				target = path.Join(dir, name)
			}
			x, err = a.storeRPM(repo, f, target, u)
		case "conda":
			x, err = a.ingestConda(repo, f, "", u) // subdir and file name come from the package itself
		case "alpine":
			x, err = a.alpineStore(repo, path.Join(dir, name), f, u)
		default:
			p := path.Join(dir, name)
			if repo.Format == "huggingface" {
				var ok bool
				if p, ok = hfMain(p); !ok {
					err = httpErr{400, "Hugging Face files go in the directory <org>/<model>/resolve/main"}
					break
				}
			}
			if !validPath(p) {
				err = httpErr{400, "invalid path: " + p}
				break
			}
			if repo.Format == "go" && !goUploadRe.MatchString(p) {
				err = httpErr{400, "Go modules are uploaded as <module>/@v/<version>.zip and .mod (directory <module>/@v)"}
				break
			}
			if err = a.checkRedeploy(repo, p); err != nil {
				break
			}
			comp, ver := componentOf(repo.Format, p)
			x, err = a.putAsset(repo.Name, p, f, assetMeta{Component: comp, Version: ver, Uploader: u.Username, Guard: repo})
			if err == nil {
				a.audit(u, "asset.upload", repo.Name+"/"+p)
			}
		}
		f.Close()
		if err != nil {
			code := 400
			var he httpErr
			if errors.As(err, &he) {
				code = he.code
			}
			msg := name + ": " + err.Error()
			if len(stored) > 0 {
				msg += fmt.Sprintf(" (%d earlier file(s) in this upload were stored)", len(stored))
			}
			return nil, httpErr{code, msg}
		}
		stored = append(stored, x.Path)
	}
	return map[string]any{"uploaded": stored}, nil
}

func (a *App) cleanupAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	repo, err := a.getRepo(r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	if q.Get("dryRun") != "" { // a policy can be tried before it is saved
		for name, v := range map[string]*int{"cleanupDays": &repo.CleanupDays, "retainVersions": &repo.RetainVersions} {
			if q.Has(name) {
				if *v, err = strconv.Atoi(q.Get(name)); err != nil || *v < 0 {
					return nil, httpErr{400, name + " must be a number, 0 or more"}
				}
			}
		}
	}
	if repo.CleanupDays <= 0 && repo.RetainVersions <= 0 {
		return nil, httpErr{400, "no cleanup policy configured for this repository"}
	}
	if q.Get("dryRun") != "" {
		list, err := a.cleanupCandidates(repo)
		if err != nil {
			return nil, err
		}
		var size int64
		for _, x := range list {
			size += x.Size
		}
		return map[string]any{"count": len(list), "size": size, "sample": append([]*Asset{}, list[:min(50, len(list))]...)}, nil
	}
	n, size, err := a.cleanup(repo)
	if err != nil {
		return nil, err
	}
	a.audit(u, "cleanup", repo.Name, n, "assets")
	return map[string]any{"deleted": n, "size": size}, nil
}

// invalidateAPI marks all cached proxy metadata stale and forgets cached "not found" answers.
func (a *App) invalidateAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	repo, err := a.getRepo(r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	if repo.Type != "proxy" {
		return nil, httpErr{400, "only proxy repositories have a cache"}
	}
	// index data cached up to this second counts as stale (see proxyGet); the files keep their dates
	repo.InvalidatedAt = time.Now().Unix() + 1
	if err := a.saveRepo(repo); err != nil {
		return nil, err
	}
	a.forgetNotFound(repo.Name)
	if v, ok := a.health.Load(repo.Name); ok { // and try the upstream again right away
		a.healthMu.Lock()
		v.(*proxyHealth).downSince = time.Time{}
		a.healthMu.Unlock()
	}
	a.audit(u, "cache.invalidate", repo.Name)
	return nil, nil
}

func (a *App) reindexAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	repo, err := a.getRepo(r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	if err := a.reindex(repo.Name); err != nil {
		return nil, err
	}
	a.audit(u, "repository.reindex", repo.Name)
	return nil, nil
}

func (a *App) getPermsAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	rows, err := a.db.Query(`SELECT repo, username, level FROM repo_perms WHERE repo=? ORDER BY username`, r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []permRow{}
	for rows.Next() {
		var p permRow
		rows.Scan(&p.Repo, &p.Username, &p.Level)
		out = append(out, p)
	}
	return out, nil
}

// putPermsAPI replaces the repository's per-user overrides.
func (a *App) putPermsAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	repo, err := a.getRepo(r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	var perms []permRow
	if err := readJSON(r, &perms); err != nil {
		return nil, err
	}
	tx, err := a.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	tx.Exec(`DELETE FROM repo_perms WHERE repo=?`, repo.Name)
	for _, p := range perms {
		if !slices.Contains([]string{accessNone, accessRead, accessWrite}, p.Level) {
			return nil, httpErr{400, "level must be none, read or write"}
		}
		if _, err := tx.Exec(`INSERT INTO repo_perms(repo, username, level) VALUES(?,?,?)`, repo.Name, p.Username, p.Level); err != nil {
			return nil, httpErr{400, "unknown user " + p.Username}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	a.audit(u, "repository.permissions", repo.Name, len(perms), "overrides")
	return nil, nil
}

// ---------- assets / search / stats ----------

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s)
}

// Every order ends in the row id, so pages are stable, and is served by an index (see migrations).
var searchSort = map[string]string{
	"updated": "a.updated_at DESC, a.id DESC", "name": "a.component, a.path, a.id",
	"size": "a.size DESC, a.id DESC", "downloads": "a.downloads DESC, a.id DESC",
}

// sparseMatches is the number of matches up to which a search reads them all from the index and sorts
// them. A term that matches more is common enough for a scan in the requested order to fill a page quickly.
const sparseMatches = 2000

// indexedTerm reports whether the trigram index can answer a substring search for term: it needs three
// characters, and SQLite only hands a LIKE without ESCAPE to the index.
func indexedTerm(term string) bool {
	return utf8.RuneCountInString(term) >= 3 && !strings.ContainsAny(term, "%_\\\n")
}

func (a *App) searchAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	q := r.URL.Query()
	repos, all := a.readable(u)
	if len(repos) == 0 {
		setTotal(w, 0)
		return []*Asset{}, nil
	}
	limit, offset := pageParams(r, 500)
	order := searchSort[q.Get("sort")]
	if order == "" {
		order = searchSort["updated"]
	}
	text, ops := parseSearch(q.Get("q"))
	repoName, format := q.Get("repo"), q.Get("format")
	if ops["repo"] != "" {
		repoName = ops["repo"]
	}
	if ops["format"] != "" {
		format = ops["format"]
	}
	if repoName != "" || format != "" {
		if repos = a.narrow(repos, repoName, format); len(repos) == 0 {
			setTotal(w, 0)
			return []*Asset{}, nil
		}
		all = false
	}

	// what a match must satisfy, whichever way it is found
	filters, args := ` AND a.path NOT LIKE '%/blobs/sha256:%' AND a.uploader!='system'`, []any{}
	ofs := searchFilters(ops) // field operators: version:, uploader:, sha256:
	for _, f := range ofs {
		filters, args = filters+f.sql, append(args, f.args...)
	}
	in, inArgs := repoIn("a.repo", repos, all)
	matches, margs := filters+in, append(append([]any{}, args...), inArgs...)
	like := ""
	if text != "" {
		like = "%" + likeEscape(text) + "%"
		matches += ` AND (a.path LIKE ? ESCAPE '\' OR a.component LIKE ? ESCAPE '\')`
		margs = append(margs, like, like)
	}
	page := func(ids []any) (any, error) { // few candidates: check them all, sort them and cut out the page
		if len(ids) == 0 {
			setTotal(w, 0)
			return []*Asset{}, nil
		}
		where, wargs := `WHERE a.id IN (`+placeholders(len(ids))+`)`+matches, append(ids, margs...)
		var total int
		if err := a.db.QueryRow(`SELECT COUNT(*) FROM assets a `+where, wargs...).Scan(&total); err != nil {
			return nil, err
		}
		setTotal(w, total)
		list, err := a.queryAssets(where+` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(wargs, limit, offset)...)
		return orEmpty(list), err
	}

	// Look for the condition that leaves few candidates: each probe reads one index and stops early.
	for _, f := range ofs {
		ids, err := a.assetIDs(`SELECT a.id FROM assets a WHERE 1`+f.sql+` LIMIT ?`, append(append([]any{}, f.args...), sparseMatches+1)...)
		if err != nil {
			return nil, err
		}
		if len(ids) <= sparseMatches {
			return page(ids)
		}
	}
	count, cargs := `FROM assets a WHERE 1`+matches, margs
	if fts, fargs := a.textIndex(text); fts != "" {
		ids, err := a.assetIDs(`SELECT f.rowid FROM assets_fts f WHERE `+fts+` LIMIT ?`, append(append([]any{}, fargs...), sparseMatches+1)...)
		if err != nil {
			return nil, err
		}
		if len(ids) <= sparseMatches {
			return page(ids)
		}
		// a common term, perhaps rare within the other filters (CROSS JOIN pins the index as the driving table)
		count, cargs = `FROM assets_fts f CROSS JOIN assets a ON a.id=f.rowid WHERE `+fts+matches, append(fargs, margs...)
		if len(ofs) > 0 || !all {
			if ids, err = a.assetIDs(`SELECT a.id `+count+` LIMIT ?`, append(append([]any{}, cargs...), sparseMatches+1)...); err != nil {
				return nil, err
			}
			if len(ids) <= sparseMatches {
				return page(ids)
			}
		}
	}

	if fts, _ := a.textIndex(text); fts == "" && text != "" {
		// Too short for the text index: read names from their own index, which is a fraction of the table. A rare
		// term is settled here; a common one stops this early and is found quickly below.
		ids, err := a.assetIDs(`SELECT a.id FROM assets a INDEXED BY assets_name WHERE a.path LIKE ? ESCAPE '\' OR a.component LIKE ? ESCAPE '\' LIMIT ?`, like, like, sparseMatches+1)
		if err != nil {
			return nil, err
		}
		if len(ids) <= sparseMatches {
			return page(ids)
		}
	}

	// Many matches. Walking the requested order fills a page quickly, except when the repositories asked for hold
	// only a small part of everything: then their own index is read and sorted.
	walk := matches
	if stats, err := a.repoStats(); err == nil && !all {
		var held, total int64
		for _, v := range stats {
			total += v.AssetCount
		}
		for _, n := range repos {
			held += stats[n].AssetCount
		}
		if held > max(20000, total/10) {
			walk = strings.Replace(matches, " AND a.repo IN", " AND +a.repo IN", 1) // "+": not through the repository index
		}
	}
	list, err := a.queryAssets(`WHERE 1`+walk+` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(append([]any{}, margs...), limit, offset)...)
	if err != nil {
		return nil, err
	}
	return orEmpty(list), a.setPageTotal(w, len(list), limit, offset, count, cargs...)
}

func orEmpty(list []*Asset) []*Asset {
	if list == nil {
		return []*Asset{}
	}
	return list
}

// narrow keeps the repositories that a search for one repository or format covers. A group stores nothing
// itself: searching it means searching its members.
func (a *App) narrow(repos []string, name, format string) []string {
	want := map[string]bool{name: true}
	if g, err := a.getRepo(name); err == nil && g.Type == "group" {
		want = map[string]bool{}
		for _, n := range a.holders(g) {
			want[n] = true
		}
	}
	formatOf := map[string]string{}
	if format != "" {
		list, _ := a.listRepos()
		for _, r := range list {
			formatOf[r.Name] = r.Format
		}
	}
	return slices.DeleteFunc(slices.Clone(repos), func(n string) bool {
		return (name != "" && !want[n]) || (format != "" && formatOf[n] != format)
	})
}

// textIndex is the condition that finds a search text in the trigram index, or "" when it cannot.
func (a *App) textIndex(text string) (string, []any) {
	if !a.searchIndex || !indexedTerm(text) {
		return "", nil
	}
	return `f.text LIKE ?`, []any{"%" + text + "%"}
}

func (a *App) assetIDs(query string, args ...any) ([]any, error) {
	rows, err := a.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []any
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (a *App) deleteAssetAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	list, err := a.queryAssets(`WHERE id=?`, id)
	if err != nil || len(list) == 0 {
		return nil, errNotFound
	}
	repo, err := a.getRepo(list[0].Repo)
	if err != nil || !a.can(u, repo, false) {
		return nil, errNotFound // same answer as for an unknown id: hidden repositories are not named
	}
	if !a.can(u, repo, true) {
		return nil, httpErr{403, "you don't have write access to " + list[0].Repo}
	}
	if _, err := a.removeAssets("id=?", id); err != nil {
		return nil, err
	}
	a.audit(u, "asset.delete", list[0].Repo+"/"+list[0].Path)
	return nil, nil
}

func (a *App) statsAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	type formatStat struct {
		Format string `json:"format"`
		Repos  int    `json:"repos"`
		Assets int64  `json:"assets"`
		Bytes  int64  `json:"bytes"`
	}
	var s struct {
		Repositories int             `json:"repositories"`
		Assets       int64           `json:"assets"`
		Downloads    int64           `json:"downloads"`
		StorageBytes int64           `json:"storageBytes"` // deduplicated
		LogicalBytes int64           `json:"logicalBytes"`
		Users        int             `json:"users"`
		Types        map[string]int  `json:"types"`       // repositories per type
		Statuses     map[string]int  `json:"statuses"`    // repositories per status (online, degraded, offline)
		HostedBytes  int64           `json:"hostedBytes"` // what people published
		CachedBytes  int64           `json:"cachedBytes"` // what proxies copied from upstream
		Daily        []dayCount      `json:"downloadsDaily"`
		Formats      []formatStat    `json:"formats"`
		Attention    []repoView      `json:"attention"` // offline/degraded/near quota
		Recent       []*Asset        `json:"recent"`
		Popular      []*Asset        `json:"popular"`
		Setup        map[string]bool `json:"setup"`
	}
	a.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&s.Users)
	all, err := a.listRepos()
	if err != nil {
		return nil, err
	}
	stats, err := a.repoStats()
	if err != nil {
		return nil, err
	}
	s.Types, s.Statuses = map[string]int{}, map[string]int{}
	byFormat := map[string]*formatStat{}
	for _, f := range formats {
		byFormat[f] = &formatStat{Format: f}
	}
	// totals cover only repositories the caller can read
	var repos []string
	for _, rp := range all {
		if !a.can(u, rp, false) {
			continue
		}
		repos = append(repos, rp.Name)
		fs := byFormat[rp.Format]
		v := a.view(u, rp, stats)
		fs.Repos++
		s.Types[rp.Type]++
		s.Statuses[v.Status]++
		if v.Status != "online" || (rp.QuotaMB > 0 && v.Size*10 >= rp.QuotaMB<<20*9) {
			s.Attention = append(s.Attention, v)
		}
		if rp.Type == "group" { // a group holds nothing itself; its members are counted on their own
			continue
		}
		fs.Assets += v.AssetCount
		fs.Bytes += v.Size
		s.Assets, s.Downloads, s.LogicalBytes = s.Assets+v.AssetCount, s.Downloads+v.Downloads, s.LogicalBytes+v.Size
		if rp.Type == "proxy" {
			s.CachedBytes += v.Size
		} else {
			s.HostedBytes += v.Size
		}
	}
	s.Repositories = len(repos)
	for _, f := range formats {
		s.Formats = append(s.Formats, *byFormat[f])
	}
	if _, s.StorageBytes, err = a.storedTotals(repos, len(repos) == len(all)); err != nil {
		return nil, err
	}
	in, args := repoIn("repo", repos, len(repos) == len(all))
	days := map[int64]int64{}
	since := time.Now().Unix()/86400 - 29
	dq := `SELECT day, SUM(n) FROM downloads_daily WHERE day>=? GROUP BY day`
	if in != "" { // only the repositories the caller can read
		dq = `SELECT d.day, SUM(d.n) FROM downloads_daily d JOIN assets a ON a.id=d.asset_id WHERE d.day>=?` + strings.ReplaceAll(in, "repo", "a.repo") + ` GROUP BY d.day`
	}
	if rows, err := a.db.Query(dq, append([]any{since}, args...)...); err == nil {
		for rows.Next() {
			var d, n int64
			rows.Scan(&d, &n)
			days[d] = n
		}
		rows.Close()
	}
	s.Daily = fillDays(days, 30)
	if s.Recent, err = a.queryAssets(`WHERE uploader NOT IN ('proxy','system') AND path NOT LIKE '%/blobs/sha256:%'`+in+` ORDER BY created_at DESC LIMIT 8`, args...); err != nil {
		return nil, err
	}
	if s.Popular, err = a.queryAssets(`WHERE downloads>0 AND uploader!='system' AND path NOT LIKE '%/blobs/sha256:%'`+in+` ORDER BY downloads DESC LIMIT 8`, args...); err != nil {
		return nil, err
	}
	var tokens, published, channels int
	var initialOwner string
	a.db.QueryRow(`SELECT COUNT(*) FROM notifiers`).Scan(&channels)
	a.db.QueryRow(`SELECT COUNT(*) FROM tokens WHERE username=? AND kind='api'`, u.Username).Scan(&tokens)
	a.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM assets WHERE uploader NOT IN ('proxy','system') OR downloads>0)`).Scan(&published) // EXISTS stops at the first row
	s.Setup = map[string]bool{
		"passwordChanged": !a.getJSON("initial_password", &initialOwner),
		"baseUrl":         a.settings().BaseURL != "",
		"token":           tokens > 0,
		"clientConnected": published > 0,
		"teamInvited":     s.Users > 1,
		"notifications":   channels > 0,
	}
	return s, nil
}

// ---------- users ----------

func (a *App) users() ([]*User, error) { return a.queryUsers(` ORDER BY username`) }

func (a *App) queryUsers(where string, args ...any) ([]*User, error) {
	rows, err := a.db.Query(`SELECT `+userCols+` FROM users u`+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*User{}
	for rows.Next() {
		x, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}

// listUsersAPI returns one page of users; ?q= matches name and email, ?role= the role, ?override= having their
// own access level on that repository.
func (a *App) listUsersAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	q := r.URL.Query()
	limit, offset := pageParams(r, 1000)
	where, args := ` WHERE 1`, []any{}
	if s := q.Get("q"); s != "" {
		like := "%" + likeEscape(s) + "%"
		where, args = where+` AND (username LIKE ? ESCAPE '\' OR email LIKE ? ESCAPE '\')`, append(args, like, like)
	}
	if s := q.Get("role"); s != "" {
		where, args = where+` AND role=?`, append(args, s)
	}
	if s := q.Get("override"); s != "" { // users with their own access level on this repository
		where, args = where+` AND username IN (SELECT username FROM repo_perms WHERE repo=?)`, append(args, s)
	}
	var total int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM users`+where, args...).Scan(&total); err != nil {
		return nil, err
	}
	setTotal(w, total)
	return a.queryUsers(where+` ORDER BY username LIMIT ? OFFSET ?`, append(args, limit, offset)...)
}

// userStatsAPI counts users per role for the Users page.
func (a *App) userStatsAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	rows, err := a.db.Query(`SELECT role, COUNT(*), SUM(disabled) FROM users GROUP BY role`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{roleViewer: 0, roleDeveloper: 0, roleAdmin: 0, "total": 0, "disabled": 0}
	for rows.Next() {
		var role string
		var n, off int
		rows.Scan(&role, &n, &off)
		out[role] += n
		out["total"] += n
		out["disabled"] += off
	}
	return out, rows.Err()
}

type userBody struct {
	Username, Password, Email, Role string
	Disabled                        bool
}

func (a *App) createUserAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	var b userBody
	if err := readJSON(r, &b); err != nil {
		return nil, err
	}
	if err := a.createUser(b.Username, b.Password, b.Email, b.Role); err != nil {
		return nil, err
	}
	a.audit(u, "user.create", b.Username, b.Role)
	return nil, nil
}

func (a *App) updateUserAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	name := r.PathValue("name")
	var b userBody
	if err := readJSON(r, &b); err != nil {
		return nil, err
	}
	if roleRank[b.Role] == 0 {
		return nil, httpErr{400, "invalid role"}
	}
	if name == u.Username && (b.Role != roleAdmin || b.Disabled) {
		return nil, httpErr{400, "you can't remove your own admin role or disable yourself"}
	}
	if b.Password != "" { // before anything is saved: a rejected update must change nothing
		if err := validPassword(b.Password); err != nil {
			return nil, err
		}
	}
	res, err := a.db.Exec(`UPDATE users SET email=?, role=?, disabled=? WHERE username=?`, b.Email, b.Role, b.Disabled, name)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errNotFound
	}
	if b.Password != "" {
		if err := a.setPassword(name, b.Password); err != nil {
			return nil, err
		}
	}
	if b.Disabled || b.Password != "" { // sign the account out everywhere
		a.db.Exec(`DELETE FROM tokens WHERE username=? AND kind='session'`, name)
	}
	a.authMu.Lock()
	a.authCache = map[string]cachedAuth{} // role/disabled changes apply immediately
	a.authMu.Unlock()
	a.audit(u, "user.update", name, b.Role, map[bool]string{true: "disabled"}[b.Disabled])
	return nil, nil
}

func (a *App) deleteUserAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	name := r.PathValue("name")
	if name == u.Username {
		return nil, httpErr{400, "you can't delete yourself"}
	}
	res, err := a.db.Exec(`DELETE FROM users WHERE username=?`, name)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errNotFound
	}
	a.authMu.Lock()
	a.authCache = map[string]cachedAuth{}
	a.authMu.Unlock()
	a.audit(u, "user.delete", name)
	return nil, nil
}

// ---------- API tokens ----------

type tokenView struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Scope     string `json:"scope"`
	CreatedAt int64  `json:"createdAt"`
	ExpiresAt int64  `json:"expiresAt"`
	LastUsed  int64  `json:"lastUsed"`
}

func (a *App) listTokensAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	rows, err := a.db.Query(`SELECT id, name, scope, created_at, expires_at, last_used FROM tokens WHERE username=? AND kind='api' ORDER BY id DESC`, u.Username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []tokenView{}
	for rows.Next() {
		var t tokenView
		rows.Scan(&t.ID, &t.Name, &t.Scope, &t.CreatedAt, &t.ExpiresAt, &t.LastUsed)
		out = append(out, t)
	}
	return out, nil
}

func (a *App) createTokenAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	var b struct {
		Name        string
		Scope       string
		ExpiresDays int
	}
	if err := readJSON(r, &b); err != nil {
		return nil, err
	}
	if b.Scope == "" {
		b.Scope = scopeFull
	}
	if !slices.Contains([]string{scopeRead, scopeWrite, scopeFull}, b.Scope) {
		return nil, httpErr{400, "scope must be read, write or full"}
	}
	if b.Name = strings.TrimSpace(b.Name); b.Name == "" || len(b.Name) > 100 {
		return nil, httpErr{400, "token name is required (at most 100 characters)"}
	}
	if b.ExpiresDays < 0 || b.ExpiresDays > 3650 {
		return nil, httpErr{400, "expiry must be between 0 (never) and 3650 days"}
	}
	tok, err := a.createToken(u.Username, b.Name, "api", b.Scope, time.Duration(b.ExpiresDays)*24*time.Hour)
	if err != nil {
		return nil, err
	}
	a.audit(u, "token.create", b.Name, "scope", b.Scope)
	return map[string]string{"token": tok, "scope": b.Scope}, nil
}

func (a *App) deleteTokenAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	res, err := a.db.Exec(`DELETE FROM tokens WHERE id=? AND username=? AND kind='api'`, r.PathValue("id"), u.Username)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errNotFound
	}
	a.audit(u, "token.delete", r.PathValue("id"))
	return nil, nil
}

// ---------- settings & audit ----------

func (a *App) getSettingsAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	return a.settings(), nil
}

// validSettings normalizes and checks settings from the API or an imported configuration.
func validSettings(s Settings) (Settings, error) {
	s.BaseURL = strings.TrimSuffix(strings.TrimSpace(s.BaseURL), "/")
	if s.BaseURL != "" {
		if pu, err := url.Parse(s.BaseURL); err != nil || pu.Host == "" || (pu.Scheme != "http" && pu.Scheme != "https") {
			return s, httpErr{400, "base URL must be absolute, e.g. https://repo.example.com"}
		}
	}
	if s.AuditRetention < 0 {
		return s, httpErr{400, "retention must not be negative"}
	}
	return s, nil
}

func (a *App) putSettingsAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	var s Settings
	if err := readJSON(r, &s); err != nil {
		return nil, err
	}
	s, err := validSettings(s)
	if err != nil {
		return nil, err
	}
	if err := a.saveSettings(s); err != nil {
		return nil, err
	}
	a.audit(u, "settings.update", "global")
	return s, nil
}

// auditWhere filters events by ?q= (user, action or target), ?action= (a prefix) and the time range
// ?from= (inclusive) to ?to= (exclusive), both Unix seconds; 0 or absent leaves that end open.
func auditWhere(r *http.Request) (string, []any) {
	q := r.URL.Query()
	from, _ := strconv.ParseInt(q.Get("from"), 10, 64)
	to, _ := strconv.ParseInt(q.Get("to"), 10, 64)
	return `FROM events WHERE (?1='%%' OR username LIKE ?1 ESCAPE '\' OR action LIKE ?1 ESCAPE '\' OR target LIKE ?1 ESCAPE '\')
			AND (?2='' OR action LIKE ?2 || '%') AND (?3<=0 OR ts>=?3) AND (?4<=0 OR ts<?4)`,
		[]any{"%" + likeEscape(q.Get("q")) + "%", q.Get("action"), from, to}
}

func (a *App) auditAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	limit, offset := pageParams(r, 1000)
	from, args := auditWhere(r)
	rows, err := a.db.Query(`SELECT id, ts, username, action, target, detail `+from+` ORDER BY id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type event struct {
		ID       int64  `json:"id"`
		TS       int64  `json:"ts"`
		Username string `json:"username"`
		Action   string `json:"action"`
		Target   string `json:"target"`
		Detail   string `json:"detail"`
	}
	out := []event{}
	for rows.Next() {
		var e event
		rows.Scan(&e.ID, &e.TS, &e.Username, &e.Action, &e.Target, &e.Detail)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, a.setPageTotal(w, len(out), limit, offset, from, args...)
}

// auditExportAPI streams every matching event as CSV, newest first.
func (a *App) auditExportAPI(w http.ResponseWriter, r *http.Request, u *User) (any, error) {
	from, args := auditWhere(r)
	rows, err := a.db.Query(`SELECT ts, username, action, target, detail `+from+` ORDER BY id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="repoman-audit-`+time.Now().UTC().Format("2006-01-02")+`.csv"`)
	cw := csv.NewWriter(w)
	cw.Write([]string{"time", "user", "action", "target", "detail"})
	for rows.Next() {
		var ts int64
		var user, action, target, detail string
		rows.Scan(&ts, &user, &action, &target, &detail)
		cw.Write([]string{time.Unix(ts, 0).UTC().Format(time.RFC3339), csvSafe(user), action, csvSafe(target), csvSafe(detail)})
	}
	cw.Flush()
	return written, nil
}

// csvSafe stops spreadsheet apps from evaluating a cell as a formula.
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) { // tab and CR start formulas in some apps too
		return "'" + s
	}
	return s
}
