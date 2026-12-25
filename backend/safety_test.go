package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestHelperServer is not a test: TestCrashKeepsConfirmedUploads runs it as a separate server process to kill.
func TestHelperServer(t *testing.T) {
	addr := os.Getenv("RM_TEST_SERVE")
	if addr == "" {
		t.Skip("helper of TestCrashKeepsConfirmedUploads")
	}
	if err := serve(context.Background(), Config{Addr: addr, DataDir: os.Getenv("RM_TEST_DATA"), AdminPassword: "admin123"}); err != nil {
		t.Fatal(err)
	}
}

func startHelper(t *testing.T, dir string) (string, *exec.Cmd) {
	addr := freeAddr(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperServer$")
	cmd.Env = append(os.Environ(), "RM_TEST_SERVE="+addr, "RM_TEST_DATA="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for i := 0; i < 300; i++ {
		if resp, err := http.Get("http://" + addr + "/healthz"); err == nil {
			resp.Body.Close()
			return "http://" + addr, cmd
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("server did not start")
	return "", nil
}

// The server is killed three times in the middle of uploads, replacements and deletions. Whatever it had
// confirmed must be there afterwards, bit for bit, and nothing half-written may be served.
func TestCrashKeepsConfirmedUploads(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	call := func(method, url string, body []byte) (int, []byte, error) {
		req, _ := http.NewRequest(method, url, bytes.NewReader(body))
		req.SetBasicAuth("admin", "admin123")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return resp.StatusCode, b, err
	}
	var mu sync.Mutex
	stored := map[string][]byte{} // confirmed
	unsure := map[string]bool{}   // the answer never arrived: either outcome is right
	for round := range 3 {
		base, cmd := startHelper(t, dir)
		if round == 0 {
			if c, b, err := call("POST", base+"/api/repositories", []byte(`{"name":"crash","format":"raw","type":"hosted","allowRedeploy":true}`)); err != nil || c >= 300 {
				t.Fatal(c, string(b), err)
			}
		}
		var wg sync.WaitGroup
		for w := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; ; i++ {
					p := fmt.Sprintf("w%d/r%d/%d.bin", w, round, i%40)
					body := bytes.Repeat([]byte(fmt.Sprintf("%s#%d;", p, i)), 1+i%3000)
					del := i%7 == 6
					mu.Lock()
					unsure[p] = true
					mu.Unlock()
					method := "PUT"
					if del {
						method = "DELETE"
					}
					c, b, err := call(method, base+"/repository/crash/"+p, body)
					if err != nil {
						return
					}
					mu.Lock()
					delete(unsure, p)
					switch {
					case del && (c < 300 || c == 404):
						delete(stored, p)
					case !del && c < 300:
						stored[p] = body
					default:
						t.Errorf("%s %s: %d %s", method, p, c, b)
					}
					mu.Unlock()
				}
			}()
		}
		time.Sleep(time.Second)
		for range 300 { // on a busy machine, until something has happened
			mu.Lock()
			n := len(stored)
			mu.Unlock()
			if n >= 30*(round+1) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		cmd.Process.Kill()
		cmd.Wait()
		wg.Wait()
	}
	base, _ := startHelper(t, dir)
	if len(stored) < 50 {
		t.Fatalf("only %d uploads were confirmed, too few to mean anything", len(stored))
	}
	for p, want := range stored {
		if unsure[p] {
			continue
		}
		if c, got, err := call("GET", base+"/repository/crash/"+p, nil); err != nil || c != 200 || !bytes.Equal(got, want) {
			t.Errorf("confirmed upload %s: status %d, %d bytes, want %d (%v)", p, c, len(got), len(want), err)
		}
	}
	for p := range unsure {
		if c, got, _ := call("GET", base+"/repository/crash/"+p, nil); c != 404 && (c != 200 || !bytes.HasPrefix(got, []byte(p+"#"))) {
			t.Errorf("interrupted upload %s: status %d", p, c)
		}
	}
	t.Logf("%d confirmed uploads intact, %d interrupted", len(stored), len(unsure))
}

func TestOneServerPerDataDirectory(t *testing.T) {
	dir := t.TempDir()
	release, err := lockDataDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := serve(context.Background(), Config{Addr: freeAddr(t), DataDir: dir}); err == nil || !strings.Contains(err.Error(), "another RepoMan server") {
		t.Fatalf("second server: %v", err)
	}
	release()
	if release, err = lockDataDir(dir); err != nil {
		t.Fatal("after the first server stopped:", err)
	}
	release()
}

func TestLostDatabaseIsNoticed(t *testing.T) {
	e := newEnv(t)
	e.must("repo", 200, "POST", "/api/repositories", strings.NewReader(`{"name":"r","format":"raw","type":"hosted"}`), "admin:admin123")
	for i := range 20 {
		e.must("upload", 201, "PUT", fmt.Sprintf("/repository/r/%d.txt", i), strings.NewReader(fmt.Sprint("content ", i)), "admin:admin123")
	}
	// content without its database: refuse to start instead of starting empty
	other := t.TempDir()
	if err := os.CopyFS(filepath.Join(other, "blobs"), os.DirFS(e.a.blobs.dir)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := newApp(other); err == nil || !strings.Contains(err.Error(), "Restore the database") {
			t.Fatalf("start without a database: %v", err)
		}
		os.WriteFile(filepath.Join(other, dbName), nil, 0o600) // empty is as bad as missing
	}
	// a database that knows none of the content: the daily task must not delete it, a person may
	e.a.db.Exec(`DELETE FROM assets`)
	count := func() (n int) {
		filepath.WalkDir(e.a.blobs.dir, func(_ string, d os.DirEntry, _ error) error {
			if !d.IsDir() && shaName.MatchString(d.Name()) {
				n++
			}
			return nil
		})
		return
	}
	if err := e.a.startTask("blob-compact", true); err == nil || !strings.Contains(err.Error(), "nothing was deleted") || count() < 20 {
		t.Fatalf("daily compaction: %v, %d files left", err, count())
	}
	if err := e.a.runTask("blob-compact"); err != nil || count() != 0 {
		t.Fatalf("compaction by hand: %v, %d files left", err, count())
	}
}

func TestDailyCompactionSparesRecentFiles(t *testing.T) {
	e := newEnv(t)
	write := func(s string, age time.Duration) string {
		tmp, sha, n, err := e.a.blobs.Write(strings.NewReader(s))
		if err != nil {
			t.Fatal(err)
		}
		if err := e.a.blobs.Commit(tmp, sha, n); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		os.Chtimes(e.a.blobs.path(sha), when, when)
		return sha
	}
	young, old := write("young", time.Hour), write("old", 8*24*time.Hour)
	if err := e.a.startTask("blob-compact", true); err != nil {
		t.Fatal(err)
	}
	if !e.a.blobs.Has(young, 5) || e.a.blobs.Has(old, 3) {
		t.Fatal("the daily run must delete old leftovers only")
	}
}

func TestBackupWhileRunning(t *testing.T) {
	e := newEnv(t)
	put := func(p, s string) {
		e.must("upload", 201, "PUT", "/repository/r/"+p, strings.NewReader(s), "admin:admin123")
	}
	e.must("repo", 200, "POST", "/api/repositories", strings.NewReader(`{"name":"r","format":"raw","type":"hosted"}`), "admin:admin123")
	put("a.txt", "one")
	put("b.txt", "two")
	dst := filepath.Join(t.TempDir(), "backup")
	if err := backupTo(e.a.dataDir, dst); err != nil {
		t.Fatal(err)
	}
	put("c.txt", "three") // the second run adds only this
	stop, done := make(chan bool), make(chan bool)
	go func() { // uploads and deletions go on meanwhile
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				p := fmt.Sprintf("/repository/r/busy/%d", i)
				e.req("PUT", p, strings.NewReader(p), "admin:admin123")
				if i%2 == 0 {
					e.req("DELETE", p, nil, "admin:admin123")
				}
			}
		}
	}()
	err := backupTo(e.a.dataDir, dst)
	close(stop)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	// restore: start on the backup
	b, err := newApp(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer b.db.Close()
	for p, want := range map[string]string{"a.txt": "one", "b.txt": "two", "c.txt": "three"} {
		x, err := b.findAsset("r", p)
		if err != nil {
			t.Fatal(p, err)
		}
		if got, err := b.readAsset(x); err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", p, got, err)
		}
	}
	if b.verifyPassword("admin", "admin123") == nil {
		t.Fatal("the restored server does not know the administrator")
	}
	// damage on the server is reported and does not get into the backup
	sum := sha256.Sum256([]byte("four"))
	put("d.txt", "four")
	os.WriteFile(e.a.blobs.path(hex.EncodeToString(sum[:])), []byte("f0ur"), 0o600)
	b.db.Close()
	if err := backupTo(e.a.dataDir, dst); err == nil || !strings.Contains(err.Error(), "r/d.txt") {
		t.Fatalf("backup of a damaged file: %v", err)
	}
	if err := cmdBackup([]string{"--data-dir", e.a.dataDir, filepath.Join(e.a.dataDir, "x")}); err == nil {
		t.Fatal("a backup inside the data directory was accepted")
	}
}

func TestDatabaseIsCopiedBeforeUpgrade(t *testing.T) {
	defer func(v string) { version = v }(version)
	dir := t.TempDir()
	a, err := newApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.bootstrap("admin123"); err != nil {
		t.Fatal(err)
	}
	a.audit(nil, "system.start", "repoman", "1.10.3") // versions before 1.11 left only this
	a.db.Close()
	backups := func() []string {
		l, _ := filepath.Glob(filepath.Join(dir, "backups", "*", dbName))
		return l
	}
	version = "1.11.0"
	if err := backupBeforeUpgrade(dir); err != nil {
		t.Fatal(err)
	}
	if l := backups(); len(l) != 1 || !strings.Contains(l[0], "-v1.10.3") {
		t.Fatal("after an upgrade:", l)
	}
	for i := range 5 { // only the newest three stay
		os.MkdirAll(filepath.Join(dir, "backups", fmt.Sprintf("2020010%d-000000-v1.0.0", i)), 0o700)
	}
	a, _ = newApp(dir)
	a.setJSON("version", "1.10.9")
	a.db.Close()
	if err := backupBeforeUpgrade(dir); err != nil {
		t.Fatal(err)
	}
	if e, _ := os.ReadDir(filepath.Join(dir, "backups")); len(e) != 3 || len(backups()) < 1 {
		t.Fatal("kept", e)
	}
	a, _ = newApp(dir)
	a.setJSON("version", version)
	a.db.Close()
	n := len(backups())
	if err := backupBeforeUpgrade(dir); err != nil || len(backups()) != n {
		t.Fatal("a normal restart must not copy the database", err)
	}
}

func TestCleanupSparesFilesUsedMeanwhile(t *testing.T) {
	e := newEnv(t)
	e.must("repo", 200, "POST", "/api/repositories", strings.NewReader(`{"name":"r","format":"raw","type":"hosted","allowRedeploy":true,"cleanupDays":10}`), "admin:admin123")
	for _, p := range []string{"unused", "downloaded", "replaced"} {
		e.must("upload", 201, "PUT", "/repository/r/"+p, strings.NewReader(p), "admin:admin123")
	}
	e.a.db.Exec(`UPDATE assets SET updated_at=updated_at-?, last_downloaded=0`, 20*86400)
	r, _ := e.a.getRepo("r")
	list, err := e.a.cleanupCandidates(r)
	if err != nil || len(list) != 3 {
		t.Fatal(len(list), err)
	}
	e.must("download", 200, "GET", "/repository/r/downloaded", nil, "admin:admin123")
	e.must("replace", 201, "PUT", "/repository/r/replaced", strings.NewReader("new"), "admin:admin123")
	gone, err := e.a.deleteListed(list, true)
	if err != nil || len(gone) != 1 || gone[0].Path != "unused" {
		t.Fatalf("deleted %d: %v", len(gone), err)
	}
}

func TestRetentionOrderWithinOneSecond(t *testing.T) {
	e := newEnv(t)
	now := time.Now().Unix()
	for i := range 6 {
		x, err := e.a.putAsset("maven-releases", fmt.Sprintf("g/a/%d/a-%d.jar", i, i), strings.NewReader(fmt.Sprint(i)), assetMeta{Component: "g:a", Version: fmt.Sprint(9 - i), Uploader: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		e.a.db.Exec(`UPDATE assets SET created_at=? WHERE id=?`, now, x.ID)
	}
	list, err := e.a.cleanupCandidates(&Repo{Name: "maven-releases", Format: "maven", Type: "hosted", RetainVersions: 2})
	if err != nil || len(list) != 4 {
		t.Fatal(len(list), err)
	}
	for _, x := range list {
		if x.Version == "4" || x.Version == "5" { // the two uploaded last
			t.Fatal("the newest version would be deleted:", x.Version)
		}
	}
}

// A push skips layers the server has. If one was cleaned up meanwhile, the manifest is refused, and
// layers it uses count as used.
func TestDockerManifestNeedsItsLayers(t *testing.T) {
	e := newEnv(t)
	repo := "docker-hosted"
	digest := func(s string) string { h := sha256.Sum256([]byte(s)); return "sha256:" + hex.EncodeToString(h[:]) }
	push := func(s string) {
		e.must("layer", 201, "POST", "/v2/"+repo+"/app/blobs/uploads/?digest="+digest(s), strings.NewReader(s), "admin:admin123")
	}
	push("{}")
	push("layer")
	manifest := func(l string) string {
		return fmt.Sprintf(`{"schemaVersion":2,"config":{"digest":%q},"layers":[{"digest":%q},{"digest":%q,"urls":["https://example.com/base"]}]}`, digest("{}"), digest(l), digest("base"))
	}
	const typ = "application/vnd.docker.distribution.manifest.v2+json"
	if b := e.must("missing layer", 400, "PUT", "/v2/"+repo+"/app/manifests/1", strings.NewReader(manifest("gone")), "admin:admin123", "Content-Type", typ); !strings.Contains(b, "MANIFEST_BLOB_UNKNOWN") {
		t.Fatal(b)
	}
	e.a.db.Exec(`UPDATE assets SET updated_at=1, last_downloaded=1 WHERE repo=?`, repo)
	list, err := e.a.queryAssets(`WHERE repo=?`, repo)
	if err != nil || len(list) != 2 {
		t.Fatal(len(list), err)
	}
	e.must("push", 201, "PUT", "/v2/"+repo+"/app/manifests/1", strings.NewReader(manifest("layer")), "admin:admin123", "Content-Type", typ)
	if gone, err := e.a.deleteListed(list, true); err != nil || len(gone) != 0 {
		t.Fatalf("cleanup deleted %d parts of an image just pushed: %v", len(gone), err)
	}
	// from another image of the repository
	e.must("second image", 201, "PUT", "/v2/"+repo+"/other/manifests/1", strings.NewReader(manifest("layer")), "admin:admin123", "Content-Type", typ)
	e.must("its layer", 200, "GET", "/v2/"+repo+"/other/blobs/"+digest("layer"), nil, "admin:admin123")
}

// Current huggingface_hub versions list a repository's files with these two calls.
func TestHuggingFaceHostedFileList(t *testing.T) {
	e := newEnv(t)
	e.must("repo", 200, "POST", "/api/repositories", strings.NewReader(`{"name":"hf","format":"huggingface","type":"hosted"}`), "admin:admin123")
	for _, p := range []string{"config.json", "onnx/model.bin", "onnx/deep/a.txt"} {
		e.must("upload", 201, "PUT", "/repository/hf/org/m/resolve/main/"+p, strings.NewReader(p), "admin:admin123")
	}
	names := func(body string) string {
		var l []hfEntry
		if err := json.Unmarshal([]byte(body), &l); err != nil {
			t.Fatal(body)
		}
		var out []string
		for _, x := range l {
			out = append(out, x.Type[:1]+":"+x.Path)
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	for p, want := range map[string]string{
		"tree/main": "d:onnx f:config.json", "tree/main?recursive=false": "d:onnx f:config.json",
		"tree/" + strings.Repeat("a", 40) + "?recursive=True&expand=False": "d:onnx d:onnx/deep f:config.json f:onnx/deep/a.txt f:onnx/model.bin",
		"tree/main/onnx": "d:onnx/deep f:onnx/model.bin",
	} {
		if got := names(e.must(p, 200, "GET", "/repository/hf/api/models/org/m/"+p, nil, "admin:admin123")); got != want {
			t.Errorf("%s: %s, want %s", p, got, want)
		}
	}
	b := e.must("paths-info", 200, "POST", "/repository/hf/api/models/org/m/paths-info/main", strings.NewReader(`{"paths":["onnx","onnx/model.bin","nope"]}`), "admin:admin123", "Content-Type", "application/json")
	if names(b) != "d:onnx f:onnx/model.bin" {
		t.Error(b)
	}
	e.must("unknown model", 404, "GET", "/repository/hf/api/models/org/none/tree/main", nil, "admin:admin123")
	e.must("unknown folder", 404, "GET", "/repository/hf/api/models/org/m/tree/main/none", nil, "admin:admin123")
}

func TestCleanupPolicyCanBeTriedFirst(t *testing.T) {
	e := newEnv(t)
	for i := range 3 {
		if _, err := e.a.putAsset("maven-releases", fmt.Sprintf("g/a/%d/a-%d.jar", i, i), strings.NewReader(fmt.Sprint(i)), assetMeta{Component: "g:a", Version: fmt.Sprint(i), Uploader: "admin"}); err != nil {
			t.Fatal(err)
		}
	}
	if b := e.must("try", 200, "POST", "/api/repositories/maven-releases/cleanup?dryRun=1&cleanupDays=0&retainVersions=1", nil, "admin:admin123"); !strings.Contains(b, `"count":2`) {
		t.Fatal(b)
	}
	e.must("bad number", 400, "POST", "/api/repositories/maven-releases/cleanup?dryRun=1&retainVersions=-1", nil, "admin:admin123")
	e.must("never without dryRun", 400, "POST", "/api/repositories/maven-releases/cleanup?retainVersions=1", nil, "admin:admin123")
	if r, _ := e.a.getRepo("maven-releases"); r.RetainVersions != 0 {
		t.Fatal("trying a policy saved it")
	}
}

// The first request for a file, by branch or by commit, is answered while the proxy still downloads it.
// huggingface_hub refuses such an answer without commit, ETag or size.
func TestHuggingFaceFirstAnswerIsComplete(t *testing.T) {
	e := newEnv(t)
	commit := strings.Repeat("ab", 20)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Repo-Commit", commit)
		w.Header().Set("ETag", `"up-etag"`)
		if strings.HasSuffix(r.URL.Path, "sized.txt") {
			w.Header().Set("Content-Length", "10")
		}
		w.Write([]byte("hello"))
		w.(http.Flusher).Flush() // without a length: chunked
		time.Sleep(200 * time.Millisecond)
		w.Write([]byte("world"))
	}))
	defer hub.Close()
	e.must("proxy", 200, "POST", "/api/repositories", jsonBody(map[string]any{"name": "hfp", "format": "huggingface", "type": "proxy", "remoteUrl": hub.URL}), "admin:admin123")
	for _, rev := range []string{"main", commit} {
		for _, f := range []string{"sized.txt", "chunked.txt"} {
			for range 2 { // while downloading, then from the cache
				c, _, h := e.req("HEAD", "/repository/hfp/org/"+rev[:4]+"/resolve/"+rev+"/"+f, nil, "admin:admin123")
				if c != 200 || h.Get("ETag") != `"up-etag"` || h.Get("X-Repo-Commit") != commit || h.Get("Content-Length") != "10" {
					t.Errorf("%s %s: %d %v", rev, f, c, h)
				}
			}
		}
	}
}

// With a Xet hash in the file list, clients fetch large files from the Hub's storage servers instead of the proxy.
func TestHuggingFaceListsCarryNoXetHash(t *testing.T) {
	e := newEnv(t)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"type":"file","path":"m.bin","size":12345678901234567,"xetHash":"abc","lfs":{"oid":"def"}}]`))
	}))
	defer hub.Close()
	e.must("proxy", 200, "POST", "/api/repositories", jsonBody(map[string]any{"name": "hfp", "format": "huggingface", "type": "proxy", "remoteUrl": hub.URL}), "admin:admin123")
	for _, b := range []string{
		e.must("tree", 200, "GET", "/repository/hfp/api/models/o/m/tree/main?recursive=true", nil, "admin:admin123"),
		e.must("paths-info", 200, "POST", "/repository/hfp/api/models/o/m/paths-info/main", strings.NewReader(`{"paths":["m.bin"]}`), "admin:admin123", "Content-Type", "application/json"),
	} {
		if strings.Contains(b, "xetHash") || !strings.Contains(b, `"size":12345678901234567`) || !strings.Contains(b, `"oid":"def"`) {
			t.Error(b)
		}
	}
	e.must("no storage token", 404, "GET", "/repository/hfp/api/models/o/m/xet-read-token/main", nil, "admin:admin123")
}

// Everybody who wants to write gets a turn, however busy the others are.
func TestWritersTakeTurns(t *testing.T) {
	e := newEnv(t)
	stop := make(chan bool)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					tx, err := e.a.db.Begin()
					if err != nil {
						t.Error("busy writer:", err)
						continue
					}
					tx.Exec(`INSERT INTO settings(key, value) VALUES('noise', '1') ON CONFLICT(key) DO UPDATE SET value=value+1`)
					time.Sleep(5 * time.Millisecond) // a slow disk
					tx.Commit()
				}
			}
		}()
	}
	var longest time.Duration
	for i := range 40 {
		time.Sleep(10 * time.Millisecond) // others get in between
		start := time.Now()
		tx, err := e.a.db.Begin()
		if err != nil {
			t.Error("transaction:", err)
			continue
		}
		tx.Exec(`INSERT INTO settings(key, value) VALUES(?, '1')`, fmt.Sprint("mine", i))
		if err := tx.Commit(); err != nil {
			t.Error(err)
		}
		tx.Rollback() // as the deferred ones do: must not give up somebody else's turn
		longest = max(longest, time.Since(start))
	}
	close(stop)
	wg.Wait()
	t.Log("longest wait", longest)
	if longest > time.Second { // eight others at some 10 ms each
		t.Error("a writer waited too long")
	}
}
