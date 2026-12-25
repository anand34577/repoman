package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const adm = "admin:admin123"

func (e *testEnv) put(repo, path, body string) { // uploads and expects success
	e.t.Helper()
	e.must("upload "+path, 201, "PUT", "/repository/"+repo+"/"+path, strings.NewReader(body), adm)
}

func (e *testEnv) json(path string, v any) http.Header {
	e.t.Helper()
	c, b, h := e.req("GET", path, nil, adm)
	if c != 200 {
		e.t.Fatalf("GET %s -> %d %s", path, c, b)
	}
	if err := json.Unmarshal([]byte(b), v); err != nil {
		e.t.Fatalf("GET %s: %v", path, err)
	}
	return h
}

// Of many simultaneous uploads to one path, a repository without redeploy accepts exactly one.
func TestNoRedeployHoldsUnderConcurrency(t *testing.T) {
	e := newEnv(t)
	mkRepo(e, "rel", "raw", "hosted", map[string]any{"allowRedeploy": false})
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			c, _, _ := e.req("PUT", "/repository/rel/app/1.0/app.bin", strings.NewReader(fmt.Sprint("content ", i)), adm)
			if c == 201 {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatalf("%d uploads of the same file were accepted, want 1", ok.Load())
	}
}

// A group must not answer "not found" when the member that might have the file could not be asked.
func TestGroupReportsOutage(t *testing.T) {
	e := newEnv(t)
	var down atomic.Bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(503)
			return
		}
		if strings.Contains(r.URL.Path, "secret") {
			w.WriteHeader(403)
			return
		}
		w.WriteHeader(404)
	}))
	defer up.Close()
	paths := map[string]string{
		"raw": "/repository/raw-g/a.bin", "npm": "/repository/npm-g/left-pad", "pypi": "/repository/pypi-g/simple/requests/",
		"go": "/repository/go-g/example.com/m/@v/list", "cargo": "/repository/cargo-g/se/rd/serde",
		"pub": "/repository/pub-g/api/packages/path", "docker": "/v2/docker-g/library/nginx/manifests/latest",
	}
	for f := range paths {
		mkRepo(e, f+"-h", f, "hosted", nil)
		mkRepo(e, f+"-p", f, "proxy", map[string]any{"remoteUrl": up.URL})
		mkRepo(e, f+"-g", f, "group", map[string]any{"members": []string{f + "-h", f + "-p"}})
	}
	for f, p := range paths {
		e.must(f+": really missing", 404, "GET", p, nil, adm)
	}
	e.must("one item refused by the upstream", 404, "GET", "/repository/raw-g/secret.bin", nil, adm)
	down.Store(true)
	for f := range paths {
		e.a.forgetNotFound(f + "-p")
	}
	e.put("raw-h", "local.txt", "here")
	for f, p := range paths {
		if c, b, _ := e.req("GET", p, nil, adm); c != 502 && c != 503 {
			t.Errorf("%s: upstream down -> %d %s, want a gateway error", f, c, b)
		}
	}
	e.must("what a member has is still served", 200, "GET", "/repository/raw-g/local.txt", nil, adm)
}

// checkTotals compares the running totals with a full count.
func (e *testEnv) checkTotals(when string) {
	e.t.Helper()
	dump := func(q string) string {
		rows, err := e.a.db.Query(q)
		if err != nil {
			e.t.Fatal(err)
		}
		defer rows.Close()
		var b strings.Builder
		for rows.Next() {
			var k1, k2 string
			var n, s, d, u int64
			if err := rows.Scan(&k1, &k2, &n, &s, &d, &u); err != nil {
				e.t.Fatal(err)
			}
			fmt.Fprintln(&b, k1, k2, n, s, d, u)
		}
		return b.String()
	}
	for _, q := range [][2]string{
		{`SELECT repo, '', assets, size, downloads, 0 FROM repo_totals WHERE repo!='' ORDER BY 1`,
			`SELECT repo, '', COUNT(*), SUM(size), SUM(downloads), 0 FROM assets GROUP BY repo ORDER BY 1`},
		{`SELECT '', '', COALESCE(SUM(assets),0), COALESCE(SUM(size),0), 0, 0 FROM repo_totals WHERE repo=''`,
			`SELECT '', '', COUNT(*), COALESCE(SUM(size),0), 0, 0 FROM (SELECT MAX(size) AS size FROM assets GROUP BY blob)`},
		{`SELECT repo, name, assets, size, downloads, updated_at FROM components ORDER BY 1, 2`,
			`SELECT repo, component, COUNT(*), SUM(size), SUM(downloads), MAX(updated_at) FROM assets WHERE component!='' AND uploader!='system' GROUP BY 1, 2 ORDER BY 1, 2`},
		{`SELECT repo, dir, assets, size, 0, 0 FROM folders ORDER BY 1, 2`,
			`SELECT repo, ` + dirOf("path") + `, COUNT(*), SUM(size), 0, 0 FROM assets GROUP BY 1, 2 ORDER BY 1, 2`},
	} {
		if got, want := dump(q[0]), dump(q[1]); got != want {
			e.t.Fatalf("%s: totals are off\n%s\ngot:\n%s\nwant:\n%s", when, q[0], got, want)
		}
	}
}

func TestRunningTotals(t *testing.T) {
	e := newEnv(t)
	e.put("raw-hosted", "top.txt", "same")
	e.put("raw-hosted", "a/b/one.txt", "same")
	e.put("raw-hosted", "a/ünï/two.txt", "two")
	for _, v := range []string{"1.0", "1.1", "2.0"} {
		e.put("maven-releases", "com/acme/app/"+v+"/app-"+v+".jar", "jar "+v)
	}
	e.checkTotals("after uploads")
	e.put("raw-hosted", "a/b/one.txt", "replaced with something longer")
	e.checkTotals("after replacing content")
	e.must("download", 200, "GET", "/repository/raw-hosted/a/b/one.txt", nil, adm)
	e.must("download", 200, "GET", "/repository/maven-releases/com/acme/app/2.0/app-2.0.jar", nil, adm)
	e.a.flushDownloads()
	e.checkTotals("after downloads")
	e.a.db.Exec(`UPDATE assets SET updated_at=updated_at-100 WHERE version='1.0'`)
	e.must("delete the newest", 200, "DELETE", "/api/repositories/maven-releases/components?component=com.acme:app&version=2.0", nil, adm)
	e.checkTotals("after deleting a version")
	e.must("delete", 204, "DELETE", "/repository/raw-hosted/top.txt", nil, adm)
	e.must("delete repository", 204, "DELETE", "/api/repositories/maven-releases", nil, adm)
	e.checkTotals("after deleting a repository")
	before := e.a.recountTotals()
	e.checkTotals(fmt.Sprint("after a recount ", before))
}

// A database written by an earlier version gets its totals on the first start.
func TestTotalsAreBuiltForExistingData(t *testing.T) {
	dir := t.TempDir()
	a, err := newApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.bootstrap("admin123")
	for i := range 5 {
		a.putAsset("raw-hosted", fmt.Sprintf("d%d/f.txt", i%2), strings.NewReader(fmt.Sprint(i)), assetMeta{Component: "c", Uploader: "x"})
	}
	for _, q := range []string{`DROP TRIGGER assets_totals_insert`, `DROP TRIGGER assets_totals_update`, `DROP TRIGGER assets_totals_delete`,
		`DROP TRIGGER assets_totals_downloads`, `DROP TABLE repo_totals`, `DROP TABLE components`, `DROP TABLE folders`} {
		if _, err := a.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	a.putAsset("raw-hosted", "later.txt", strings.NewReader("later"), assetMeta{Uploader: "x"})
	a.db.Close()
	if a, err = newApp(dir); err != nil {
		t.Fatal(err)
	}
	defer a.db.Close()
	e := &testEnv{t: t, a: a}
	e.checkTotals("after the upgrade")
	if s, _ := a.repoStats(); s["raw-hosted"].AssetCount != 3 {
		t.Fatalf("want 3 artifacts, got %+v", s["raw-hosted"])
	}
}

func TestLargeRepositoryDeletion(t *testing.T) {
	e := newEnv(t)
	mkRepo(e, "big", "raw", "hosted", nil)
	mkRepo(e, "all", "raw", "group", map[string]any{"members": []string{"big", "raw-hosted"}})
	n := deleteBatch*2 + 5
	if _, err := e.a.db.Exec(`WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM s WHERE i<?)
		INSERT INTO assets(repo, path, blob, size, content_type, component, uploader, created_at, updated_at)
		SELECT 'big', 'f/'||i, printf('%064d', i), 1, 'x', 'c', 'admin', 1, 1 FROM s`, n); err != nil {
		t.Fatal(err)
	}
	e.checkTotals("bulk insert")
	// as after a crash in the middle: marked as deleting, files still there
	r, _ := e.a.getRepo("big")
	r.Deleting = true
	e.a.dropping.Store("big", true)
	if err := e.a.saveRepo(r); err != nil {
		t.Fatal(err)
	}
	e.must("invisible while it is being deleted", 404, "GET", "/api/repositories/big", nil, adm)
	var found []*Asset
	if e.json("/api/search?q=f/1", &found); len(found) != 0 {
		t.Fatalf("search still finds %d files of a repository being deleted", len(found))
	}
	e.must("the name is not free yet", 409, "POST", "/api/repositories", strings.NewReader(`{"name":"big","format":"raw","type":"hosted"}`), adm)
	e.a.dropping.Delete("big")
	if err := e.a.resumeDrops(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, busy := e.a.dropping.Load("big"); !busy {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("the interrupted deletion did not finish")
		}
	}
	e.checkTotals("after the deletion")
	mkRepo(e, "big", "raw", "hosted", nil)
	if s, _ := e.a.repoStats(); s["big"].AssetCount != 0 {
		t.Fatal("the new repository of the same name is not empty")
	}
}

func TestVerifyAndRepairContent(t *testing.T) {
	e := newEnv(t)
	mkRepo(e, "rel", "raw", "hosted", map[string]any{"allowRedeploy": false})
	e.put("rel", "good.txt", "good")
	e.put("rel", "bad.txt", "original")
	e.a.putAsset("raw-proxy-cache", "x", strings.NewReader("x"), assetMeta{}) // no such repository: refused by the database
	mkRepo(e, "cache", "raw", "proxy", map[string]any{"remoteUrl": "http://127.0.0.1:1"})
	c, err := e.a.putAsset("cache", "c.txt", strings.NewReader("cached"), assetMeta{Uploader: "proxy"})
	if err != nil {
		t.Fatal(err)
	}
	if msg, err := e.a.verifyBlobs(); err != nil {
		t.Fatal(msg, err)
	}
	x, _ := e.a.findAsset("rel", "bad.txt")
	for _, sha := range []string{x.Blob, c.Blob} { // same length, other bytes
		p := e.a.blobs.path(sha)
		b, _ := os.ReadFile(p)
		b[0] ^= 0xff
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	msg, err := e.a.verifyBlobs()
	if err == nil || !strings.Contains(msg, "rel/bad.txt") || strings.Contains(msg, "good.txt") {
		t.Fatalf("verify: %q %v", msg, err)
	}
	if _, err := e.a.findAsset("cache", "c.txt"); !errors.Is(err, errNotFound) {
		t.Fatal("a damaged cached file must be forgotten, so it is fetched again")
	}
	e.must("other content is still refused", 400, "PUT", "/repository/rel/bad.txt", strings.NewReader("tampered"), adm)
	e.put("rel", "bad.txt", "original")
	if b := e.must("repaired", 200, "GET", "/repository/rel/bad.txt", nil, adm); b != "original" {
		t.Fatalf("got %q", b)
	}
	e.must("intact files stay protected", 400, "PUT", "/repository/rel/bad.txt", strings.NewReader("original"), adm)
	if msg, err := e.a.verifyBlobs(); err != nil {
		t.Fatal(msg, err)
	}
}

func TestCleanupContinuesPastFailure(t *testing.T) {
	e := newEnv(t)
	for _, n := range []string{"aa", "zz"} {
		mkRepo(e, n, "raw", "hosted", map[string]any{"cleanupDays": 1})
		e.put(n, "old.txt", n)
	}
	e.a.db.Exec(`UPDATE assets SET updated_at=1`)
	if _, err := e.a.db.Exec(`CREATE TRIGGER broken BEFORE DELETE ON assets WHEN old.repo='aa' BEGIN SELECT RAISE(ABORT, 'disk trouble'); END`); err != nil {
		t.Fatal(err)
	}
	msg, err := e.a.cleanupAll()
	if err == nil || !strings.Contains(err.Error(), "aa: ") || !strings.HasPrefix(msg, "Deleted 1 artifact ") {
		t.Fatalf("%q %v", msg, err)
	}
	if _, err := e.a.findAsset("zz", "old.txt"); err == nil {
		t.Fatal("the repository after the failing one was not cleaned")
	}
}

func TestIndexRebuildsAreShared(t *testing.T) {
	var r rebuilds
	var runs atomic.Int32
	started, release := make(chan bool, 1), make(chan bool)
	build := func() error {
		if runs.Add(1) == 1 {
			started <- true
			<-release
		}
		return nil
	}
	var wg sync.WaitGroup
	wg.Go(func() { r.do("apt", build) })
	<-started
	for range 10 {
		wg.Go(func() { r.do("apt", build) })
	}
	for waiting := false; !waiting; time.Sleep(time.Millisecond) {
		r.mu.Lock()
		waiting = r.lanes["apt"].next != nil
		r.mu.Unlock()
	}
	time.Sleep(50 * time.Millisecond) // let the others join
	close(release)
	wg.Wait()
	if n := runs.Load(); n != 2 {
		t.Fatalf("11 requests cost %d rebuilds, want 2", n)
	}
	if err := r.do("apt", func() error { panic("boom") }); err == nil {
		t.Fatal("a panicking rebuild must be reported")
	}
	if err := r.do("apt", func() error { return nil }); err != nil {
		t.Fatal("the next rebuild must work again:", err)
	}
}

// A dead receiver delays only its own messages, and its queue is bounded.
func TestOutboxIsBoundedPerReceiver(t *testing.T) {
	var o outbox
	release := make(chan bool)
	var slow, fast atomic.Int32
	var retried atomic.Int32
	for range outboxLimit + 50 {
		o.send("slow", func(retry bool) bool {
			<-release
			if retry {
				retried.Add(1)
			}
			slow.Add(1)
			return false
		})
	}
	done := make(chan bool)
	o.send("fast", func(bool) bool { fast.Add(1); close(done); return true })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a slow receiver holds up the others")
	}
	close(release)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		o.mu.Lock()
		left := len(o.lanes)
		o.mu.Unlock()
		if left == 0 {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("the queue did not drain")
		}
	}
	if n := slow.Load(); n < outboxLimit || n > outboxLimit+1 {
		t.Fatalf("%d messages delivered, want about %d", n, outboxLimit)
	}
	if retried.Load() != 1 {
		t.Fatalf("%d messages retried after a failure, want only the first", retried.Load())
	}
}

func TestPackageLists(t *testing.T) {
	e := newEnv(t)
	tx, _ := e.a.db.Begin()
	add := func(ver, file string, at int) {
		if _, err := tx.Exec(`INSERT INTO assets(repo, path, blob, size, content_type, component, version, uploader, created_at, updated_at)
			VALUES('maven-releases', ?, ?, 1, 'x', 'com.acme:app', ?, 'admin', ?, ?)`, "com/acme/app/"+ver+"/"+file, strings.Repeat("0", 64), ver, at, at); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 150 {
		add(fmt.Sprintf("1.%d", i), "app.jar", i+1)
	}
	for i := range 130 {
		add("1.149", fmt.Sprintf("app-part%03d.jar", i), 150)
	}
	add("1.149", "app.jar.sha1", 150)
	tx.Commit()
	q := "/api/repositories/maven-releases/package"
	var p packageView
	e.json(q+"?component=com.acme:app", &p)
	if p.Latest != "1.149" || p.NVersions != 150 || len(p.Versions) != maxVersions || p.NFiles != 131 || len(p.Files) != maxFiles || p.UpdatedAt != 150 {
		t.Fatalf("latest %s versions %d/%d files %d/%d updated %d", p.Latest, len(p.Versions), p.NVersions, len(p.Files), p.NFiles, p.UpdatedAt)
	}
	var files []packageFile
	if h := e.json(q+"/files?component=com.acme:app&version=1.149&offset=100&limit=50", &files); len(files) != 31 || h.Get("X-Total-Count") != "131" {
		t.Fatalf("files page: %d of %s", len(files), h.Get("X-Total-Count"))
	}
	if h := e.json(q+"/files?component=com.acme:app&version=1.149&q=part01", &files); len(files) != 10 || h.Get("X-Total-Count") != "10" {
		t.Fatalf("filtered files: %d", len(files))
	}
	var vers []versionView
	if h := e.json(q+"/versions?component=com.acme:app&offset=140&limit=50", &vers); len(vers) != 10 || vers[9].Version != "1.0" || h.Get("X-Total-Count") != "150" {
		t.Fatalf("versions page: %d", len(vers))
	}
	var comps []componentView
	e.json("/api/repositories/maven-releases/components?q=acme", &comps)
	if len(comps) != 1 || comps[0].NVersions != 150 || len(comps[0].Versions) != maxVersions || comps[0].Assets != 281 {
		t.Fatalf("components: %+v", comps)
	}
	e.must("unknown package", 404, "GET", q+"?component=com.acme:none", nil, adm)
}

func TestChecksumsAreKept(t *testing.T) {
	e := newEnv(t)
	e.put("raw-hosted", "a.txt", "hello")
	var s fileSums
	e.json("/api/repositories/raw-hosted/checksums?path=a.txt", &s)
	if s.MD5 != "5d41402abc4b2a76b9719d911017c592" {
		t.Fatalf("%+v", s)
	}
	x, _ := e.a.findAsset("raw-hosted", "a.txt")
	os.Remove(e.a.blobs.path(x.Blob)) // answered without reading the file again
	var again fileSums
	if e.json("/api/repositories/raw-hosted/checksums?path=a.txt", &again); again != s {
		t.Fatalf("%+v != %+v", again, s)
	}
	big, err := e.a.putAsset("raw-hosted", "big.bin", bytes.NewReader(make([]byte, inlineSums+1)), assetMeta{Uploader: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if s := e.a.sumsOf(big); !s.Pending || s.MD5 != "" {
		t.Fatalf("a large file must not be hashed while the caller waits: %+v", s)
	}
	for deadline := time.Now().Add(20 * time.Second); e.a.sumsOf(big).Pending; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("checksums of the large file never arrived")
		}
	}
}

func TestUsersArePaged(t *testing.T) {
	e := newEnv(t)
	for i := range 5 {
		if err := e.a.createUser(fmt.Sprintf("dev%d", i), "password1", fmt.Sprintf("dev%d@example.com", i), roleDeveloper); err != nil {
			t.Fatal(err)
		}
	}
	e.must("override", 204, "PUT", "/api/repositories/raw-hosted/permissions", strings.NewReader(`[{"username":"dev3","level":"none"}]`), adm)
	for query, want := range map[string]string{
		"?limit=2": "2 of 6", "?limit=4&offset=4": "2 of 6", "?q=DEV1": "1 of 1", "?q=example.com&role=developer": "5 of 5",
		"?role=admin": "1 of 1", "?q=%25": "0 of 0", "?override=raw-hosted": "1 of 1",
	} {
		var list []User
		h := e.json("/api/users"+query, &list)
		if got := fmt.Sprint(len(list), " of ", h.Get("X-Total-Count")); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
	var s map[string]int
	if e.json("/api/users/stats", &s); s["total"] != 6 || s[roleDeveloper] != 5 || s[roleAdmin] != 1 {
		t.Fatalf("%v", s)
	}
	e.must("viewers may not list users", 401, "GET", "/api/users", nil, "")
}

func TestDockerPaging(t *testing.T) {
	e := newEnv(t)
	for _, tag := range []string{"c", "a", "b"} {
		e.must("push", 201, "PUT", "/v2/docker-hosted/app/manifests/"+tag, strings.NewReader(`{"tag":"`+tag+`"}`), adm, "Content-Type", "application/vnd.oci.image.manifest.v1+json")
	}
	_, b, h := e.req("GET", "/v2/docker-hosted/app/tags/list?n=2", nil, adm)
	if !strings.Contains(b, `["a","b"]`) || h.Get("Link") != `</v2/docker-hosted/app/tags/list?last=b&n=2>; rel="next"` {
		t.Fatalf("%s %q", b, h.Get("Link"))
	}
	if _, b, h = e.req("GET", "/v2/docker-hosted/app/tags/list?last=b&n=2", nil, adm); !strings.Contains(b, `["c"]`) || h.Get("Link") != "" {
		t.Fatalf("%s %q", b, h.Get("Link"))
	}
	if _, b, _ = e.req("GET", "/v2/_catalog?n=5", nil, adm); !strings.Contains(b, `["docker-hosted/app"]`) {
		t.Fatal(b)
	}
}

func TestSearchFiltersAgree(t *testing.T) {
	e := newEnv(t)
	mkRepo(e, "other", "raw", "hosted", nil)
	mkRepo(e, "raws", "raw", "group", map[string]any{"members": []string{"raw-hosted", "other"}})
	if _, err := e.a.db.Exec(`WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM s WHERE i<?)
		INSERT INTO assets(repo, path, blob, size, content_type, component, version, uploader, created_at, updated_at)
		SELECT CASE i%3 WHEN 0 THEN 'other' ELSE 'raw-hosted' END, 'lib/common-'||i||'.bin', printf('%064x', i), i, 'x', 'common', 'v'||(i%2), CASE WHEN i%1000=7 THEN 'rare' ELSE 'ci' END, i, i FROM s`, sparseMatches*2+500); err != nil {
		t.Fatal(err)
	}
	n := sparseMatches*2 + 500
	for query, want := range map[string]int{
		"q=common": n, "q=": n, "q=version:v1": n / 2, "q=version:v9": 0, "q=uploader:rare": 5, "q=uploader:rare+version:v0": 0,
		"q=common+uploader:rare&repo=raws": 5, "q=common&repo=other": n / 3, "q=common&format=npm": 0, "q=uploader:ci+version:v0": n / 2,
		"q=co&repo=other": n / 3, "q=zz": 0, "q=repo:raws+common": n, "q=common-1.bin": 1,
	} {
		for _, sort := range []string{"updated", "name", "size", "downloads"} {
			var list []*Asset
			h := e.json("/api/search?limit=1000&sort="+sort+"&"+query, &list)
			if h.Get("X-Total-Count") != fmt.Sprint(want) || len(list) != min(want, 1000) {
				t.Errorf("%s sort=%s: %d listed of %s, want %d", query, sort, len(list), h.Get("X-Total-Count"), want)
			}
		}
	}
}

func TestBrowseLargeAndGrouped(t *testing.T) {
	e := newEnv(t)
	mkRepo(e, "other", "raw", "hosted", nil)
	mkRepo(e, "raws", "raw", "group", map[string]any{"members": []string{"raw-hosted", "other"}})
	for _, p := range []string{"top.txt", "a/1.txt", "a/b/2.txt", "a/b/c/3.txt", "ab/4.txt", "ü/5.txt"} {
		e.put("raw-hosted", p, "one "+p)
	}
	e.put("other", "a/1.txt", "shadowed")
	e.put("other", "z/9.txt", "z")
	list := func(q string) string {
		var out []browseEntry
		h := e.json("/api/repositories/"+q, &out)
		var s []string
		for _, x := range out {
			if x.Folder {
				s = append(s, fmt.Sprintf("%s/%d", x.Name, x.Count))
			} else {
				s = append(s, x.Name+"@"+x.Asset.Repo)
			}
		}
		return strings.Join(s, " ") + " =" + h.Get("X-Total-Count")
	}
	for q, want := range map[string]string{
		"raw-hosted/browse":                  "a/3 ab/1 ü/1 top.txt@raw-hosted =4",
		"raw-hosted/browse?path=a":           "b/2 1.txt@raw-hosted =2",
		"raw-hosted/browse?path=a/b/c":       "3.txt@raw-hosted =1",
		"raw-hosted/browse?path=%C3%BC":      "5.txt@raw-hosted =1",
		"raw-hosted/browse?path=a&q=1":       "1.txt@raw-hosted =1",
		"raws/browse?path=a":                 "b/2 1.txt@raw-hosted =2",
		"raws/browse":                        "a/4 ab/1 z/1 ü/1 top.txt@raw-hosted =5",
		"raw-hosted/browse?path=nothing":     " =0",
		"raw-hosted/browse?limit=1&offset=3": "top.txt@raw-hosted =4",
	} {
		if got := list(q); got != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
}

// A private member stays readable through a group that is not private.
func TestPrivateMemberIsReadableThroughPublicGroup(t *testing.T) {
	e := newEnv(t)
	mkRepo(e, "secret", "raw", "hosted", map[string]any{"private": true})
	mkRepo(e, "open", "raw", "group", map[string]any{"members": []string{"secret"}})
	e.put("secret", "a.txt", "shared on purpose")
	e.must("directly", 401, "GET", "/repository/secret/a.txt", nil, "")
	if b := e.must("through the group", 200, "GET", "/repository/open/a.txt", nil, ""); b != "shared on purpose" {
		t.Fatal(b)
	}
}

func TestOutageHelpers(t *testing.T) {
	down := errors.New("connection refused")
	if !isMissing(upstreamStatus{code: 401}) || isMissing(upstreamStatus{code: 429}) || isMissing(upstreamStatus{code: 500}) || isMissing(context.DeadlineExceeded) {
		t.Fatal("isMissing")
	}
	if err := orNotFound(outage(outage(nil, errNotFound), down)); err != down {
		t.Fatal(err)
	}
}
