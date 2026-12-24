package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The real Git LFS client: the server's answers looked right for years of curl, and no push ever worked.
func TestGitLFSClient(t *testing.T) {
	if err := exec.Command("git", "lfs", "version").Run(); err != nil {
		t.Skip("git-lfs is not installed")
	}
	e := newEnv(t)
	mkRepo(e, "lfs", "lfs", "hosted", map[string]any{"private": true}) // downloads need credentials too
	dir := filepath.ToSlash(t.TempDir())
	cred := strings.Replace(e.srv.URL, "://", "://admin:admin123@", 1)
	if err := os.WriteFile(dir+"/credentials", []byte(cred+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "HOME="+dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+dir+"/gitconfig", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=")
	git := func(in string, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, "git", args...)
		c.Dir, c.Env, c.WaitDelay = in, env, time.Second
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	git(dir, "config", "--global", "credential.helper", "store --file '"+dir+"/credentials'")
	git(dir, "config", "--global", "user.name", "t")
	git(dir, "config", "--global", "user.email", "t@example.com")
	git(dir, "lfs", "install", "--skip-repo")
	git(dir, "init", "-q", "--bare", "origin.git")
	git(dir, "init", "-q", "work")
	work, content := dir+"/work", bytes.Repeat([]byte("large file "), 5000)
	os.WriteFile(work+"/a.bin", content, 0o644)
	git(work, "config", "-f", ".lfsconfig", "lfs.url", e.srv.URL+"/repository/lfs") // as the documentation says
	git(work, "lfs", "track", "*.bin")
	git(work, "add", ".")
	git(work, "commit", "-qm", "x")
	git(work, "remote", "add", "origin", dir+"/origin.git")
	git(work, "push", "-q", "origin", "HEAD:refs/heads/main")
	git(dir, "clone", "-q", "-b", "main", "origin.git", "copy")
	if got, err := os.ReadFile(dir + "/copy/a.bin"); err != nil || !bytes.Equal(got, content) {
		t.Errorf("cloned file: %d bytes, want %d (%v)", len(got), len(content), err)
	}
}

func TestQuotaIsNeverExceeded(t *testing.T) {
	e := newEnv(t)
	quota := map[string]any{"quotaMb": 1, "allowRedeploy": true}
	mb := func(n float64) []byte { return make([]byte, int(n*(1<<20))) }
	size := func(repo string) int64 { return e.a.repoSize(repo) }

	mkRepo(e, "q", "raw", "hosted", quota)
	e.must("too large for the whole quota", 507, "PUT", "/repository/q/a", bytes.NewReader(mb(3)), adm)
	if left, _ := os.ReadDir(e.a.blobs.dir); len(left) != 0 {
		t.Errorf("a refused upload left %d entries in the blob store", len(left))
	}
	e.must("fits exactly", 201, "PUT", "/repository/q/a", bytes.NewReader(mb(1)), adm)

	mkRepo(e, "race", "raw", "hosted", quota)
	var wg sync.WaitGroup
	var stored atomic.Int32
	for i := range 10 {
		wg.Go(func() {
			if c, _, _ := e.req("PUT", fmt.Sprintf("/repository/race/%d", i), bytes.NewReader(append(mb(0.4), byte(i))), adm); c == 201 {
				stored.Add(1)
			}
		})
	}
	wg.Wait()
	if stored.Load() != 2 || size("race") > 1<<20 {
		t.Errorf("simultaneous uploads: %d accepted, %d bytes stored, want 2 within 1 MB", stored.Load(), size("race"))
	}

	mkRepo(e, "again", "raw", "hosted", quota)
	e.must("first", 201, "PUT", "/repository/again/a", bytes.NewReader(mb(0.7)), adm)
	e.must("replacing a file needs room for the difference only", 201, "PUT", "/repository/again/a", bytes.NewReader(append(mb(0.8), 1)), adm)
	e.must("second file", 507, "PUT", "/repository/again/b", bytes.NewReader(mb(0.7)), adm)

	mkRepo(e, "from", "raw", "hosted", nil)
	e.put("from", "x/1", string(mb(0.6)))
	e.put("from", "x/2", string(append(mb(0.6), 1)))
	mkRepo(e, "to", "raw", "hosted", quota)
	_, _ = e.a.db.Exec(`UPDATE assets SET component='c', version='1' WHERE repo='from'`)
	e.must("promotion is all or nothing", 507, "POST", "/api/repositories/from/promote", strings.NewReader(`{"target":"to","items":[{"component":"c","version":"1"}]}`), adm)
	if size("to") != 0 {
		t.Errorf("a refused promotion copied %d bytes", size("to"))
	}

	mkRepo(e, "img", "docker", "hosted", quota)
	_, _, h := e.req("POST", "/v2/img/app/blobs/uploads/", nil, adm)
	e.must("first part", 202, "PATCH", h.Get("Location"), bytes.NewReader(mb(0.7)), adm)
	e.must("second part", 507, "PATCH", h.Get("Location"), bytes.NewReader(mb(0.7)), adm)

	mkRepo(e, "npm", "npm", "hosted", quota)
	pkg := func(data []byte) io.Reader {
		return strings.NewReader(fmt.Sprintf(`{"name":"p","versions":{"1.0.0":{"name":"p","version":"1.0.0","dist":{"tarball":"http://x/p/-/p-1.0.0.tgz"}}},"dist-tags":{"latest":"1.0.0"},"_attachments":{"p-1.0.0.tgz":{"data":%q}}}`,
			base64.StdEncoding.EncodeToString(data)))
	}
	e.must("npm publish too large", 507, "PUT", "/repository/npm/p", pkg(mb(1.5)), adm)
	e.must("nothing published", 404, "GET", "/repository/npm/p", nil, adm)
	e.must("npm publish that just fits is complete", 201, "PUT", "/repository/npm/p", pkg(mb(1)), adm)
	e.must("with its metadata", 200, "GET", "/repository/npm/p", nil, adm)
}

func TestReservedUsernames(t *testing.T) {
	e := newEnv(t)
	for _, n := range []string{"system", "Proxy"} { // files stored under these names are exempt from quotas
		e.must(n, 400, "POST", "/api/users", strings.NewReader(`{"username":"`+n+`","password":"password1","role":"developer"}`), adm)
	}
}

func TestNpmAudit(t *testing.T) {
	var asked atomic.Value
	var status atomic.Int32
	status.Store(200)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/"+npmAuditPath {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		asked.Store(string(b))
		w.WriteHeader(int(status.Load()))
		w.Write([]byte(`{"lodash":[{"id":1,"title":"Prototype pollution","severity":"high","vulnerable_versions":"<4.17.21"}]}`))
	}))
	defer up.Close()
	e := newEnv(t)
	mkRepo(e, "own", "npm", "hosted", nil)
	mkRepo(e, "up", "npm", "proxy", map[string]any{"remoteUrl": up.URL})
	mkRepo(e, "all", "npm", "group", map[string]any{"members": []string{"own", "up"}})
	if _, err := e.a.putAsset("own", "@corp/secret-project/package.json", strings.NewReader("{}"), assetMeta{}); err != nil {
		t.Fatal(err)
	}
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	zw.Write([]byte(`{"lodash":["4.17.20"],"@corp/secret-project":["1.0.0"]}`))
	zw.Close()
	c, b, _ := e.req("POST", "/repository/all/"+npmAuditPath, &zipped, "", "Content-Encoding", "gzip") // reading needs no account
	if c != 200 || !strings.Contains(b, "Prototype pollution") {
		t.Errorf("audit: %d %s", c, b)
	}
	if got, _ := asked.Load().(string); got != `{"lodash":["4.17.20"]}` {
		t.Errorf("the upstream was asked about %s", got)
	}
	if b := e.must("hosted only", 200, "POST", "/repository/own/"+npmAuditPath, strings.NewReader(`{"lodash":["1.0.0"]}`), ""); strings.TrimSpace(b) != "{}" {
		t.Errorf("hosted only: %s", b)
	}
	e.must("not an audit", 400, "POST", "/repository/all/"+npmAuditPath, strings.NewReader("x"), "")
	status.Store(503)
	e.must("an outage is not a clean bill of health", 502, "POST", "/repository/all/"+npmAuditPath, strings.NewReader(`{"lodash":["4.17.20"]}`), "")
}

func TestFreshIndexes(t *testing.T) {
	e := newEnv(t)
	e.a.ensureIndexes()
	for _, p := range []string{"apt-hosted/dists/stable/InRelease", "yum-hosted/repodata/repomd.xml"} {
		e.must("before the first upload", 200, "GET", "/repository/"+p, nil, "")
	}
	x, _ := e.a.findAsset("apt-hosted", "dists/stable/InRelease")
	e.a.ensureIndexes()
	if y, _ := e.a.findAsset("apt-hosted", "dists/stable/InRelease"); y.Blob != x.Blob {
		t.Error("an existing index was rebuilt")
	}
}

func TestGroupsCannotContainEachOther(t *testing.T) {
	e := newEnv(t)
	mkRepo(e, "a", "raw", "group", map[string]any{"members": []string{"raw-hosted"}})
	mkRepo(e, "b", "raw", "group", map[string]any{"members": []string{"a"}})
	mkRepo(e, "c", "raw", "group", map[string]any{"members": []string{"b"}})
	b := e.must("loop", 400, "PUT", "/api/repositories/a", strings.NewReader(`{"format":"raw","type":"group","members":["raw-hosted","c"]}`), adm)
	if !strings.Contains(b, "can't contain each other") {
		t.Errorf("message: %s", b)
	}
	e.must("no loop", 200, "PUT", "/api/repositories/c", strings.NewReader(`{"format":"raw","type":"group","members":["a","b"]}`), adm)
}

func TestUnreadableNames(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"a%00b", "a%0D%0Ab", "%FF%FE", "a%7Fb"} {
		e.must(p, 400, "PUT", "/repository/raw-hosted/"+p, strings.NewReader("x"), adm)
	}
	e.must("any language is fine", 201, "PUT", "/repository/raw-hosted/caf%C3%A9%20%E0%A4%A8%E0%A4%AE.txt", strings.NewReader("x"), adm)
	// stored by an earlier version
	if _, err := e.a.db.Exec(`UPDATE assets SET path='old'||char(10)||'name' WHERE repo='raw-hosted'`); err != nil {
		t.Fatal(err)
	}
	e.must("still served", 200, "GET", "/repository/raw-hosted/old%0Aname", nil, adm)
	e.must("still deletable", 204, "DELETE", "/repository/raw-hosted/old%0Aname", nil, adm)
}

func TestErrorsHideUpstreamAddress(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer up.Close()
	e := newEnv(t)
	mkRepo(e, "busy", "raw", "proxy", map[string]any{"remoteUrl": up.URL})
	mkRepo(e, "gone", "raw", "proxy", map[string]any{"remoteUrl": "http://127.0.0.1:1"})
	mkRepo(e, "img", "docker", "proxy", map[string]any{"remoteUrl": "http://127.0.0.1:1"})
	for _, p := range []string{"/repository/busy/x", "/repository/gone/x", "/v2/img/app/manifests/latest"} {
		if b := e.must(p, 502, "GET", p, nil, ""); strings.Contains(b, "127.0.0.1") || !strings.Contains(b, "upstream") {
			t.Errorf("%s: %s", p, b)
		}
	}
	if s := clientError(&os.PathError{Op: "open", Path: "/var/lib/repoman/x", Err: errors.New("denied")}); strings.Contains(s, "/var") {
		t.Error(s)
	}
}

func TestTempFilesNextToData(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps its own temporary directory")
	}
	dir := t.TempDir()
	t.Setenv("TMPDIR", "")
	if err := useDataDirForTemp(dir); err != nil || os.TempDir() != filepath.Join(dir, "tmp") {
		t.Errorf("temporary files go to %s (%v)", os.TempDir(), err)
	}
	t.Setenv("TMPDIR", "/custom")
	if useDataDirForTemp(dir); os.TempDir() != "/custom" {
		t.Error("an explicit TMPDIR was replaced")
	}
}

// A line break in a request's path must not start a new line in the log, where it could pass for another request.
func TestLogLinesCannotBeForged(t *testing.T) {
	e := newEnv(t)
	forged := watchLog(t, "\n2026/01/01 200 GET /forged")
	written := watchLog(t, "%0A2026/01/01%20200%20GET%20/forged")
	log.SetOutput(io.MultiWriter(forged, written))
	e.req("GET", "/repository/raw-hosted/x%0A2026/01/01%20200%20GET%20/forged", nil, "")
	select {
	case <-written.seen:
	case <-time.After(5 * time.Second):
		t.Error("the request was not logged")
	}
	select {
	case <-forged.seen:
		t.Error("the log contains a forged line")
	default:
	}
}
