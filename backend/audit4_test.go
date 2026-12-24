package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// An imported webhook with an unparsable URL used to panic the delivery goroutine, which ends the whole
// process. system.start is an event too, so the server could not even be started again.
func TestImportedWebhookCannotCrashServer(t *testing.T) {
	e := newEnv(t)
	doc := map[string]any{"webhooks": []map[string]any{
		{"name": "broken", "url": "http://bad host/%zz", "enabled": true},
		{"name": "relative", "url": "/hook", "enabled": true},
		{"name": "fine", "url": "http://127.0.0.1:1/hook", "enabled": false},
	}}
	b := e.must("import", 200, "POST", "/api/system/import", jsonBody(doc), admin)
	if !strings.Contains(b, "webhook broken: ") || !strings.Contains(b, "webhook relative: ") || !strings.Contains(b, `"webhook fine"`) {
		t.Fatalf("invalid webhooks were not reported: %s", b)
	}
	if hooks, _ := e.a.webhooks(""); len(hooks) != 1 {
		t.Fatalf("%d webhooks imported, want 1", len(hooks))
	}
	// a database that already holds such a row must not take the server down either
	if s := e.a.deliver(&Webhook{ID: 1, URL: "http://bad host/%zz"}, Event{Event: "x"}, true); !strings.HasPrefix(s, "error: ") {
		t.Fatalf("status %q", s)
	}
}

// A malformed object id used to panic the batch handler, dropping the connection without an answer.
func TestLFSBatchInvalidOid(t *testing.T) {
	e := newEnv(t)
	e.must("create", 200, "POST", "/api/repositories", jsonBody(map[string]any{"name": "lfs", "format": "lfs", "type": "hosted"}), admin)
	b := e.must("batch", 200, "POST", "/repository/lfs/objects/batch",
		strings.NewReader(`{"operation":"download","objects":[{"oid":"","size":1},{"oid":"abc","size":1}]}`), admin)
	if strings.Count(b, "invalid object id") != 2 {
		t.Fatalf("batch answer: %s", b)
	}
}

// A rejected user update must change nothing: the role used to be saved before the password was checked.
func TestUserUpdateIsAllOrNothing(t *testing.T) {
	e := newEnv(t)
	e.must("create", 204, "POST", "/api/users", jsonBody(map[string]string{"username": "vic", "password": "password1", "role": "viewer"}), admin)
	e.must("short password", 400, "PUT", "/api/users/vic", jsonBody(map[string]any{"role": "admin", "password": "short"}), admin)
	if b := e.must("me", 200, "GET", "/api/auth/me", nil, "vic:password1"); !strings.Contains(b, `"role":"viewer"`) {
		t.Fatalf("the rejected update was applied: %s", b)
	}
}

// Testing a URL that is not saved says nothing about the upstream in use: it used to mark the live
// repository as down, so clients got 502s and administrators an outage alert.
func TestTestingAnotherURLKeepsRepositoryHealth(t *testing.T) {
	e := newEnv(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer up.Close()
	e.must("create", 200, "POST", "/api/repositories", jsonBody(map[string]any{"name": "px", "format": "raw", "type": "proxy", "remoteUrl": up.URL}), admin)
	test := func(url string) string {
		return e.must("test", 200, "POST", "/api/repositories/test-remote", jsonBody(map[string]any{"name": "px", "format": "raw", "type": "proxy", "remoteUrl": url}), admin)
	}
	if b := test("http://127.0.0.1:1"); !strings.Contains(b, `"ok":false`) {
		t.Fatalf("test: %s", b)
	}
	e.must("client download", 200, "GET", "/repository/px/file.txt", nil, admin)
	up.Close()
	test(up.URL) // the saved URL does count
	if b := e.must("repo", 200, "GET", "/api/repositories/px", nil, admin); !strings.Contains(b, `"status":"degraded"`) {
		t.Fatalf("a failing test of the saved URL must be recorded: %s", b)
	}
}

// Registries may answer the token request with "access_token" (OAuth 2, e.g. Azure) instead of "token".
func TestRegistryAccessToken(t *testing.T) {
	e := newEnv(t)
	var up *httptest.Server
	up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			w.Write([]byte(`{"access_token":"s3cret"}`))
		case r.Header.Get("Authorization") != "Bearer s3cret":
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+up.URL+`/token",service="reg"`)
			w.WriteHeader(401)
		default:
			w.Write([]byte(`{"schemaVersion":2}`))
		}
	}))
	defer up.Close()
	e.must("create", 200, "POST", "/api/repositories", jsonBody(map[string]any{"name": "acr", "format": "docker", "type": "proxy", "remoteUrl": up.URL}), admin)
	e.must("manifest", 200, "GET", "/v2/acr/team/app/manifests/v1", nil, admin)
}

// A download that breaks off halfway through a group's first member must not be reported as complete
// because a later member has the file: the client would keep a truncated artifact.
func TestGroupDoesNotHideTruncatedDownload(t *testing.T) {
	e := newEnv(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("first half")) // no Content-Length: only the end of the body tells the client it is complete
		w.(http.Flusher).Flush()
		time.Sleep(200 * time.Millisecond)
		panic(http.ErrAbortHandler)
	}))
	defer up.Close()
	e.must("proxy", 200, "POST", "/api/repositories", jsonBody(map[string]any{"name": "px", "format": "raw", "type": "proxy", "remoteUrl": up.URL}), admin)
	e.must("group", 200, "POST", "/api/repositories", jsonBody(map[string]any{"name": "grp", "format": "raw", "type": "group", "members": []string{"px", "raw-hosted"}}), admin)
	e.must("upload", 201, "PUT", "/repository/raw-hosted/f.bin", strings.NewReader("the whole file"), admin)
	r, _ := http.NewRequest("GET", e.srv.URL+"/repository/grp/f.bin", nil)
	r.SetBasicAuth("admin", "admin123")
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, err := io.ReadAll(resp.Body); err == nil && string(b) != "the whole file" {
		t.Fatalf("the client was told %q is the complete file", b)
	}
}

// The metadata document of a hosted npm package is what makes it installable. Reading it is not counted as
// a download, so "delete if unused" used to remove it while the package was installed every day.
func TestCleanupKeepsNpmMetadata(t *testing.T) {
	e := newEnv(t)
	tgz := base64.StdEncoding.EncodeToString([]byte("tarball"))
	e.must("publish", 201, "PUT", "/repository/npm-hosted/lib", strings.NewReader(`{"name":"lib","dist-tags":{"latest":"1.0.0"},
		"versions":{"1.0.0":{"name":"lib","version":"1.0.0","dist":{"tarball":"http://x/lib/-/lib-1.0.0.tgz"}}},
		"_attachments":{"lib-1.0.0.tgz":{"data":"`+tgz+`"}}}`), admin)
	repo, _ := e.a.getRepo("npm-hosted")
	repo.CleanupDays = 30
	e.a.saveRepo(repo)
	e.a.db.Exec(`UPDATE assets SET updated_at=1 WHERE repo='npm-hosted'`)
	e.must("metadata", 200, "GET", "/repository/npm-hosted/lib", nil, admin)
	e.must("install", 200, "GET", "/repository/npm-hosted/lib/-/lib-1.0.0.tgz", nil, admin)
	e.must("cleanup", 200, "POST", "/api/repositories/npm-hosted/cleanup", nil, admin)
	e.must("still installable", 200, "GET", "/repository/npm-hosted/lib", nil, admin)

	// once every version is unused the package goes completely, metadata included
	e.a.db.Exec(`UPDATE assets SET updated_at=1, last_downloaded=1 WHERE repo='npm-hosted'`)
	e.must("cleanup", 200, "POST", "/api/repositories/npm-hosted/cleanup", nil, admin)
	e.must("gone", 404, "GET", "/repository/npm-hosted/lib", nil, admin)
}

// Docker clients that already have a layer never ask for it again, so an image pulled every day still has
// layers without recent downloads. "Delete if unused" used to remove them and break the image.
func TestCleanupKeepsLayersOfUsedImages(t *testing.T) {
	e := newEnv(t)
	push := func(image, tag string) (blob string) {
		layer := "layer of " + image + tag
		sum := sha256.Sum256([]byte(layer))
		digest := "sha256:" + hex.EncodeToString(sum[:])
		blob = "/v2/docker-hosted/" + image + "/blobs/" + digest
		e.must("layer", 201, "POST", "/v2/docker-hosted/"+image+"/blobs/uploads/?digest="+digest, strings.NewReader(layer), admin)
		e.must("manifest", 201, "PUT", "/v2/docker-hosted/"+image+"/manifests/"+tag, strings.NewReader(fmt.Sprintf(`{"schemaVersion":2,"layers":[{"digest":%q}]}`, digest)), admin)
		return blob
	}
	used, oldTag, unused := push("team/used", "v1"), push("team/used", "v0"), push("team/unused", "v1")
	// a multi-platform tag: its index names the v1 manifest only by digest
	_, _, h := e.req("HEAD", "/v2/docker-hosted/team/used/manifests/v1", nil, admin)
	e.must("index", 201, "PUT", "/v2/docker-hosted/team/used/manifests/multi", strings.NewReader(fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"digest":%q}]}`, h.Get("Docker-Content-Digest"))), admin)
	repo, _ := e.a.getRepo("docker-hosted")
	repo.CleanupDays = 30
	e.a.saveRepo(repo)
	e.a.db.Exec(`UPDATE assets SET updated_at=1 WHERE repo='docker-hosted'`)
	e.must("pull with cached layers", 200, "GET", "/v2/docker-hosted/team/used/manifests/multi", nil, admin)
	e.must("cleanup", 200, "POST", "/api/repositories/docker-hosted/cleanup", nil, admin)
	e.must("layer of the used image", 200, "GET", used, nil, admin)
	e.must("manifest of the used image", 200, "GET", "/v2/docker-hosted/team/used/manifests/v1", nil, admin)
	e.must("layer only an unused tag has", 404, "GET", oldTag, nil, admin)
	e.must("unused tag", 404, "GET", "/v2/docker-hosted/team/used/manifests/v0", nil, admin)
	e.must("unused image", 404, "GET", unused, nil, admin)
}

// A publish names its attachments itself: one carrying the tarball name of an existing version used to
// overwrite that version in a repository that does not allow redeploys.
func TestNpmAttachmentCannotReplaceVersion(t *testing.T) {
	e := newEnv(t)
	publish := func(want int, ver, file, data string) {
		e.must("publish "+ver, want, "PUT", "/repository/npm-hosted/lib", strings.NewReader(fmt.Sprintf(`{"name":"lib","versions":{%q:{"dist":{"tarball":"http://x/%s"}}},"_attachments":{%q:{"data":%q}}}`,
			ver, file, file, base64.StdEncoding.EncodeToString([]byte(data)))), admin)
	}
	publish(201, "1.0.0", "lib-1.0.0.tgz", "original")
	publish(403, "2.0.0", "lib-1.0.0.tgz", "replaced")
	if b := e.must("tarball", 200, "GET", "/repository/npm-hosted/lib/-/lib-1.0.0.tgz", nil, admin); b != "original" {
		t.Fatalf("version 1.0.0 now contains %q", b)
	}
	publish(201, "2.0.0", "lib-2.0.0.tgz", "second")
}

// Counters that could not be written (the database is locked during a long VACUUM) are kept for the next
// attempt; the cleanup policy relies on them.
func TestDownloadCountersSurviveFailedWrite(t *testing.T) {
	e := newEnv(t)
	x, err := e.a.putAsset("raw-hosted", "tool.bin", strings.NewReader("data"), assetMeta{})
	if err != nil {
		t.Fatal(err)
	}
	e.a.db.Exec(`CREATE TRIGGER deny BEFORE UPDATE OF downloads ON assets BEGIN SELECT RAISE(ABORT, 'busy'); END`)
	e.a.markDownloaded(x.ID)
	e.a.flushDownloads()
	e.a.markDownloaded(x.ID)
	e.a.db.Exec(`DROP TRIGGER deny`)
	e.a.flushDownloads()
	if x, _ = e.a.findAsset("raw-hosted", "tool.bin"); x.Downloads != 2 {
		t.Fatalf("%d downloads recorded, want 2", x.Downloads)
	}
}

// Promoting (or mounting a Docker layer) looks the source up first and links it later. If the source is
// deleted in between, its content is gone: the link must fail instead of creating an unreadable artifact.
func TestLinkToDeletedContentFails(t *testing.T) {
	e := newEnv(t)
	src, err := e.a.putAsset("raw-hosted", "a.bin", strings.NewReader("data"), assetMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.deleteAssets("id=?", src.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.linkAsset("raw-hosted", "b.bin", src, assetMeta{}); err == nil {
		t.Fatal("linked to content that no longer exists")
	}
	e.must("no broken artifact", 404, "GET", "/repository/raw-hosted/b.bin", nil, admin)
}

// Restoring a configuration must not re-enable accounts that were disabled, and deleting an artifact by id
// must not name a repository the caller cannot see.
func TestDisabledUsersStayDisabledOnImport(t *testing.T) {
	e := newEnv(t)
	e.must("import", 200, "POST", "/api/system/import", jsonBody(map[string]any{"users": []map[string]any{{"username": "gone", "role": "developer", "disabled": true}}}), admin)
	if b := e.must("users", 200, "GET", "/api/users", nil, admin); !strings.Contains(b, `"username":"gone","email":"","role":"developer","disabled":true`) {
		t.Fatalf("the disabled account was enabled: %s", b)
	}
}

func TestDeleteByIDHidesRepository(t *testing.T) {
	e := newEnv(t)
	x, err := e.a.putAsset("raw-hosted", "secret.txt", strings.NewReader("s"), assetMeta{})
	if err != nil {
		t.Fatal(err)
	}
	e.must("viewer", 204, "POST", "/api/users", jsonBody(map[string]string{"username": "vic", "password": "password1", "role": "viewer"}), admin)
	del := fmt.Sprintf("/api/assets/%d", x.ID)
	e.must("readable, not writable", 403, "DELETE", del, nil, "vic:password1")
	e.must("hide", 204, "PUT", "/api/repositories/raw-hosted/permissions", jsonBody([]permRow{{Username: "vic", Level: accessNone}}), admin)
	e.must("hidden", 404, "DELETE", del, nil, "vic:password1")
}

// Webhooks and notification channels limited to one repository also hear about promotions into or out of it.
func TestRepositoryFilterMatchesPromotions(t *testing.T) {
	ev := Event{Event: "package.promote", Target: "staging → releases"}
	for repo, want := range map[string]bool{"staging": true, "releases": true, "release": false, "other": false} {
		if got := eventMatches(nil, []string{repo}, ev); got != want {
			t.Errorf("filter %q matches a promotion: %v, want %v", repo, got, want)
		}
	}
}

// The catalog lists images that have a manifest, in Docker repositories the caller can read. It used to
// examine every stored layer to find them.
func TestDockerCatalog(t *testing.T) {
	e := newEnv(t)
	for _, image := range []string{"app", "team/app", "team/app2"} {
		e.must("manifest", 201, "PUT", "/v2/docker-hosted/"+image+"/manifests/v1", strings.NewReader(`{"schemaVersion":2,"n":"`+image+`"}`), admin)
	}
	layer := sha256.Sum256([]byte("layer"))
	e.must("image without a manifest", 201, "POST", "/v2/docker-hosted/half/blobs/uploads/?digest=sha256:"+hex.EncodeToString(layer[:]), strings.NewReader("layer"), admin)
	e.must("other format", 201, "PUT", "/repository/raw-hosted/x/manifests/v1", strings.NewReader("x"), admin)
	want := `{"repositories":["docker-hosted/app","docker-hosted/team/app","docker-hosted/team/app2"]}`
	if b := e.must("catalog", 200, "GET", "/v2/_catalog", nil, admin); strings.TrimSpace(b) != want {
		t.Fatalf("catalog %s", b)
	}
}
