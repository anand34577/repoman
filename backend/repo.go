package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ensureIndexes creates the signed index of APT and YUM repositories that have none yet, such as the ones of a new
// installation, so that clients can be set up before the first upload.
func (a *App) ensureIndexes() {
	repos, err := a.listRepos()
	if err != nil {
		log.Printf("checking repository indexes: %v", err)
		return
	}
	for _, r := range repos {
		index := "repodata/repomd.xml"
		if r.Format == "apt" {
			index = "dists/" + r.Distribution + "/Release"
		}
		if r.Type != "hosted" || (r.Format != "apt" && r.Format != "yum") {
			continue
		}
		if _, err := a.findAsset(r.Name, index); errors.Is(err, errNotFound) {
			if err := a.reindex(r.Name); err != nil {
				log.Printf("creating the index of %s: %v", r.Name, err)
			}
		}
	}
}

// resolve finds an asset in a repository: locally for hosted, fetching and caching
// upstream for proxy, and trying members in order for group.
func (a *App) resolve(ctx context.Context, repo *Repo, p string, hdr http.Header, depth int) (*Asset, error) {
	switch repo.Type {
	case "hosted":
		x, err := a.findAsset(repo.Name, p)
		if errors.Is(err, errNotFound) && repo.Format == "docker" {
			return a.dockerLinkBlob(repo, p)
		}
		return x, err
	case "proxy":
		return a.proxyGet(ctx, repo, p, hdr)
	case "group":
		if depth > 5 { // nested groups loop guard
			return nil, errNotFound
		}
		var failed error
		for _, m := range a.members(repo) {
			x, err := a.resolve(ctx, m, p, hdr, depth+1)
			if err == nil {
				return x, nil
			}
			failed = outage(failed, err)
			if sink, _ := ctx.Value(streamKey{}).(*streamSink); sink != nil && sink.started {
				return nil, err // this member's download broke off halfway: another member's copy cannot complete it
			}
		}
		return nil, orNotFound(failed)
	}
	return nil, errNotFound
}

// A group (or a list merged from several repositories) that finds nothing must not say "not found" when it could
// not ask everyone: build tools remember that answer and stop looking. outage keeps the first error that means
// "could not ask"; orNotFound turns it, or its absence, into the group's answer.
func outage(first, err error) error {
	if first != nil || isMissing(err) {
		return first
	}
	return err
}

func orNotFound(err error) error {
	if err == nil {
		return errNotFound
	}
	return err
}

// isMissing reports whether an error means the item is not there. An upstream refusing one item (401 and 403
// are how registries answer for images that do not exist) counts as missing; failing or limiting requests does not.
func isMissing(err error) bool {
	var st upstreamStatus
	return err == nil || errors.Is(err, errNotFound) || (errors.As(err, &st) && st.code < 500 && st.code != http.StatusTooManyRequests)
}

const negativeCacheTTL = 5 * time.Minute

// proxyGet serves from cache; metadata is re-fetched after MetadataTTL, falling back to stale cache if upstream fails.
func (a *App) proxyGet(ctx context.Context, repo *Repo, p string, hdr http.Header) (*Asset, error) {
	cached, err := a.findAsset(repo.Name, p)
	if err == nil && !(isMetadata(repo.Format, p) && (cached.UpdatedAt < repo.InvalidatedAt ||
		time.Since(time.Unix(cached.UpdatedAt, 0)) > time.Duration(repo.MetadataTTL)*time.Minute)) {
		return cached, nil
	}
	negKey := repo.Name + "\x00" + p
	if cached == nil {
		if exp, ok := a.negCache.Load(negKey); ok && time.Now().Before(exp.(time.Time)) {
			return nil, errNotFound
		}
	}
	// circuit breaker: while the upstream is known to be down, don't make every client wait for a timeout
	if wait := a.upstreamBackoff(repo.Name); wait > 0 {
		if cached != nil {
			return cached, nil
		}
		return nil, httpErr{http.StatusBadGateway, fmt.Sprintf("the upstream of %s is unreachable and this file is not cached yet; next attempt in %d s", repo.Name, int(wait.Seconds())+1)}
	}
	// concurrent misses for the same path share one upstream download, and every client is served as it arrives
	var cachedAt int64
	if cached != nil {
		cachedAt = cached.UpdatedAt
	}
	d := a.joinLive(repo, p, hdr, cachedAt)
	var x *Asset
	var ferr error
	sink, _ := ctx.Value(streamKey{}).(*streamSink)
	if sink != nil && !sink.started {
		x, ferr = a.serveLive(sink, d)
	} else {
		x, ferr = d.wait(ctx)
	}
	if ferr != nil {
		if sink != nil && sink.started {
			return nil, ferr // bytes are out: a stale copy cannot replace the response
		}
		if errors.Is(ferr, errNotFound) {
			a.negCache.Store(negKey, time.Now().Add(negativeCacheTTL))
		}
		if cached != nil {
			log.Printf("proxy %s/%s: serving stale cache: %v", repo.Name, p, ferr)
			return cached, nil
		}
		return nil, ferr
	}
	return x, nil
}

// streamSink lets the request that reaches a proxy cache miss be answered from the running download,
// instead of after it: see liveDL.
type streamSink struct {
	w          http.ResponseWriter
	r          *http.Request
	hdr        http.Header // extra response headers (e.g. Docker-Content-Digest); a Content-Type here wins over upstream's
	needCommit bool        // add X-Repo-Commit from the upstream's answer (Hugging Face), unless hdr already has it
	started    bool        // response headers are out: an error can no longer be reported as a status
}

type streamKey struct{}

// streamTo returns a context that lets a proxy cache miss for this request stream into w.
// After resolve, call sink.handled(err): true means the response is complete (or was aborted) and the handler must return.
func streamTo(w http.ResponseWriter, r *http.Request) (context.Context, *streamSink) {
	s := &streamSink{w: w, r: r, hdr: http.Header{}}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return r.Context(), s
	}
	return context.WithValue(r.Context(), streamKey{}, s), s
}

func (s *streamSink) handled(err error) bool {
	if !s.started {
		return false
	}
	if err != nil {
		panic(http.ErrAbortHandler) // cut the connection so the client sees a truncated download rather than a short "complete" one
	}
	return true
}

// idleBody aborts a download whose upstream goes silent: without it a stalled connection would hold the
// shared download (and every client waiting on it) forever, as the upstream client has no body timeout.
type idleBody struct {
	io.ReadCloser
	t *time.Timer
	d time.Duration
}

func newIdleBody(rc io.ReadCloser, d time.Duration, cancel context.CancelFunc) io.ReadCloser {
	if d <= 0 {
		return rc
	}
	return &idleBody{rc, time.AfterFunc(d, cancel), d}
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.t.Reset(b.d)
	return n, err
}

func (b *idleBody) Close() error {
	b.t.Stop()
	return b.ReadCloser.Close()
}

func guessType(p string) string {
	if ct := mime.TypeByExtension(path.Ext(p)); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

// ---------- proxy health ----------

// upstreamStatus is an HTTP error answer from an upstream (as opposed to not reaching it at all).
type upstreamStatus struct {
	url    string
	code   int
	status string
}

func (e upstreamStatus) Error() string { return "upstream " + e.url + ": " + e.status }

// upstreamFailed decides whether a failed fetch says something about the upstream as a whole.
// Not reaching it, a server error or rate limiting does. A refusal of one item (401/403 for a
// private or non-existent image, 400…) does not: it would be wrong to flag the whole repository
// as down, and to alert people, because someone mistyped an image name.
func (a *App) upstreamFailed(repo string, err error) {
	var st upstreamStatus
	if errors.As(err, &st) && st.code < 500 && st.code != http.StatusTooManyRequests {
		return
	}
	a.recordHealth(repo, err)
}

// upstreamBackoff returns how long to wait before contacting a failing upstream again (0 = go ahead).
func (a *App) upstreamBackoff(repo string) time.Duration {
	v, ok := a.health.Load(repo)
	if !ok {
		return 0
	}
	h := v.(*proxyHealth)
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	if !h.Down {
		return 0
	}
	return max(a.upstreamRetry-time.Since(h.downSince), 0)
}

type proxyHealth struct {
	LastOK      int64  `json:"lastOk"`
	LastError   string `json:"lastError,omitempty"`
	LastErrorAt int64  `json:"lastErrorAt,omitempty"`
	Down        bool   `json:"-"` // the most recent upstream request failed
	downSince   time.Time
}

// recordHealth notes the outcome of an upstream request and emits repository.degraded /
// repository.recovered when the state flips, so webhooks and notifications fire once per outage.
func (a *App) recordHealth(repo string, err error) {
	v, _ := a.health.LoadOrStore(repo, &proxyHealth{})
	h := v.(*proxyHealth)
	a.healthMu.Lock()
	was := h.Down
	if err != nil {
		h.LastError, h.LastErrorAt, h.Down, h.downSince = err.Error(), time.Now().Unix(), true, time.Now()
	} else {
		h.LastOK, h.Down = time.Now().Unix(), false
	}
	a.healthMu.Unlock()
	switch {
	case err != nil && !was:
		a.audit(nil, "repository.degraded", repo, "upstream request failed; cached content is still served:", err.Error())
	case err == nil && was:
		a.audit(nil, "repository.recovered", repo, "upstream answers again")
	}
}

// status summarizes a repository for the UI: online, offline, or degraded (proxy upstream failing).
func (a *App) status(r *Repo) (string, *proxyHealth) {
	if r.Offline {
		return "offline", nil
	}
	if v, ok := a.health.Load(r.Name); ok {
		a.healthMu.Lock()
		h := *v.(*proxyHealth)
		a.healthMu.Unlock()
		if h.Down {
			return "degraded", &h
		}
		return "online", &h
	}
	return "online", nil
}

// probePath is a cheap upstream URL used by "test connection" per format.
func probePath(format string) string {
	switch format {
	case "npm":
		return "/-/ping"
	case "pypi":
		return "/simple/pip/"
	case "docker":
		return "/v2/"
	case "go":
		return "/golang.org/x/mod/@v/list"
	case "yum":
		return "/repodata/repomd.xml"
	case "conda":
		return "/noarch/repodata.json" // every channel has it; only the response headers are read
	case "apt":
		return "/dists/"
	case "cargo":
		return "/config.json"
	case "pub":
		return "/api/packages/path"
	case "huggingface":
		return "/api/models?limit=1"
	}
	return "/"
}

type remoteTest struct {
	OK        bool   `json:"ok"`
	Status    string `json:"status"`
	LatencyMs int64  `json:"latencyMs"`
	Message   string `json:"message"`
}

func (a *App) testRemote(ctx context.Context, r *Repo) remoteTest {
	u := strings.TrimSuffix(r.RemoteURL, "/") + probePath(r.Format)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	start := time.Now()
	resp, err := a.fetchRemote(ctx, r, u, http.Header{})
	if err == nil && r.Format == "pypi" && resp.StatusCode >= 400 { // flat indexes (download.pytorch.org/whl/…) have no /simple/; their root answers instead
		resp.Body.Close()
		resp, err = a.fetchRemote(ctx, r, strings.TrimSuffix(r.RemoteURL, "/")+"/", http.Header{})
	}
	res := remoteTest{LatencyMs: time.Since(start).Milliseconds()}
	if err != nil {
		res.Message = err.Error()
		return res
	}
	resp.Body.Close()
	res.Status = resp.Status
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		res.Message = "Remote reachable but rejected the credentials (" + resp.Status + "). Check username and password."
	case resp.StatusCode >= 500:
		res.Message = "Remote reachable but returned a server error."
	default:
		res.OK = true
		res.Message = "Remote is reachable."
	}
	return res
}

// upstreamURL maps a cache path to the remote URL for that format's layout.
func (a *App) upstreamURL(ctx context.Context, repo *Repo, p string) (string, error) {
	base := strings.TrimSuffix(repo.RemoteURL, "/")
	switch repo.Format {
	case "npm":
		if name, ok := strings.CutSuffix(p, "/package.json"); ok && !strings.Contains(name, "/-/") {
			return base + "/" + strings.Replace(name, "/", "%2f", 1), nil
		}
	case "pypi":
		sub, q := pypiSplit(p)
		if rest, ok := strings.CutPrefix(q, "simple/"); ok {
			return a.pypiPageURL(ctx, repo, sub, strings.Trim(strings.TrimSuffix(rest, "index.html"), "/")), nil
		}
		if rest, ok := strings.CutPrefix(q, "packages/"); ok {
			name, file, _ := strings.Cut(rest, "/")
			return a.pypiFileURL(ctx, repo, sub, name, file)
		}
	case "docker":
		// Docker Hub keeps official images under library/
		if strings.Contains(base, "docker.io") && strings.Count(p, "/") == 2 {
			p = "library/" + p
		}
		return base + "/v2/" + p, nil
	case "cargo":
		return a.cargoUpstreamURL(ctx, repo, p)
	}
	return base + "/" + p, nil
}

var challengeParamRe = regexp.MustCompile(`(\w+)="([^"]*)"`)

// authorize adds the credentials configured for a proxy's upstream.
func (r *Repo) authorize(req *http.Request) {
	switch {
	case r.RemotePassword != "" && (r.Format == "huggingface" || r.RemoteUsername == ""):
		req.Header.Set("Authorization", "Bearer "+r.RemotePassword) // an access token
	case r.RemoteUsername != "":
		req.SetBasicAuth(r.RemoteUsername, r.RemotePassword)
	}
}

// postRemote sends a read-only query to an upstream that takes them as POST. Answers are not cached.
func (a *App) postRemote(ctx context.Context, repo *Repo, u string, body []byte, ctype string) ([]byte, error) {
	if wait := a.upstreamBackoff(repo.Name); wait > 0 {
		return nil, httpErr{http.StatusBadGateway, "the upstream of " + repo.Name + " is unreachable"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "RepoMan/"+version)
	req.Header.Set("Content-Type", ctype)
	repo.authorize(req)
	resp, err := a.client.Do(req)
	if err != nil {
		if ctx.Err() == nil { // not when the client hung up
			a.upstreamFailed(repo.Name, err)
		}
		return nil, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	case http.StatusNotFound, http.StatusGone:
		return nil, errNotFound
	}
	err = upstreamStatus{u, resp.StatusCode, resp.Status}
	a.upstreamFailed(repo.Name, err)
	return nil, err
}

// fetchRemote GETs an upstream URL with configured credentials, handling
// registry bearer-token challenges (Docker Hub, GHCR, ...).
func (a *App) fetchRemote(ctx context.Context, repo *Repo, u string, hdr http.Header) (*http.Response, error) {
	do := func(bearer string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "RepoMan/"+version)
		if acc := hdr.Get("Accept"); acc != "" {
			req.Header.Set("Accept", acc)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		} else {
			repo.authorize(req)
		}
		return a.client.Do(req)
	}
	resp, err := do("")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	ch := resp.Header.Get("WWW-Authenticate")
	if !strings.HasPrefix(strings.ToLower(ch), "bearer ") {
		return resp, nil
	}
	resp.Body.Close()
	// ponytail: fetches a fresh registry token per upstream request; cache by scope if upstream rate-limits tokens
	tok, err := a.registryToken(ctx, repo, ch)
	if err != nil {
		return nil, err
	}
	return do(tok)
}

func (a *App) registryToken(ctx context.Context, repo *Repo, challenge string) (string, error) {
	params := map[string]string{}
	for _, m := range challengeParamRe.FindAllStringSubmatch(challenge, -1) {
		params[m[1]] = m[2]
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, params["realm"], nil)
	if err != nil {
		return "", err
	}
	q := req.URL.Query()
	for _, k := range []string{"service", "scope"} {
		if params[k] != "" {
			q.Set(k, params[k])
		}
	}
	req.URL.RawQuery = q.Encode()
	if repo.RemoteUsername != "" {
		req.SetBasicAuth(repo.RemoteUsername, repo.RemotePassword)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"` // OAuth 2 name, the only one some registries send
	}
	if resp.StatusCode != 200 {
		return "", upstreamStatus{"registry token service " + req.URL.Host, resp.StatusCode, resp.Status}
	}
	if json.NewDecoder(resp.Body).Decode(&body) != nil {
		return "", errors.New("registry token service " + req.URL.Host + " sent an unreadable answer")
	}
	if body.Token == "" {
		body.Token = body.AccessToken
	}
	return body.Token, nil
}

// isMetadata reports whether a path holds mutable index data subject to MetadataTTL.
func isMetadata(format, p string) bool {
	switch format {
	case "maven":
		return strings.Contains(path.Base(p), "maven-metadata.xml")
	case "npm":
		return strings.HasSuffix(p, "/package.json") && !strings.Contains(p, "/-/")
	case "pypi":
		_, q := pypiSplit(p)
		return strings.HasPrefix(q, "simple/")
	case "docker":
		return strings.HasSuffix(p, "/tags/list") || (strings.Contains(p, "/manifests/") && !strings.Contains(p, "/manifests/sha256:"))
	case "go":
		if strings.HasPrefix(p, "sumdb/") { // only the signed tree head changes; tiles and lookups are immutable
			return strings.HasSuffix(p, "/latest")
		}
		return strings.HasSuffix(p, "/@v/list") || strings.HasSuffix(p, "/@latest")
	case "apt":
		return strings.HasPrefix(p, "dists/") && !strings.Contains(p, "/by-hash/")
	case "yum":
		return strings.HasPrefix(p, "repodata/")
	case "conda": // repodata.json(.zst/.bz2), current_repodata.json, repodata.jlap, repodata_shards index; shards/* are content-addressed
		b := path.Base(p)
		return strings.HasPrefix(b, "repodata") || strings.HasPrefix(b, "current_repodata") || b == "channeldata.json"
	case "cargo": // the index tree changes with every publish; crate downloads (api/…) never do
		return p == "config.json" || !strings.HasPrefix(p, "api/")
	case "pub":
		return strings.HasPrefix(p, "api/packages/")
	case "huggingface":
		return hfIsMetadata(p)
	case "alpine":
		return path.Base(p) == "APKINDEX.tar.gz"
	}
	return false
}

// componentOf derives a component name and version from an asset path, for search and browsing.
func componentOf(format, p string) (comp, ver string) {
	segs := strings.Split(p, "/")
	n := len(segs)
	file := segs[n-1]
	switch format {
	case "maven":
		if strings.HasPrefix(file, "maven-metadata.xml") && n >= 3 {
			return strings.Join(segs[:n-2], ".") + ":" + segs[n-2], ""
		}
		if n >= 4 {
			return strings.Join(segs[:n-3], ".") + ":" + segs[n-3], segs[n-2]
		}
	case "npm":
		if name, f, ok := strings.Cut(p, "/-/"); ok {
			return name, strings.TrimSuffix(strings.TrimPrefix(f, path.Base(name)+"-"), ".tgz")
		}
		return strings.TrimSuffix(p, "/package.json"), ""
	case "pypi":
		_, q := pypiSplit(p)
		qs := strings.Split(q, "/")
		if len(qs) == 3 && qs[0] == "packages" {
			return qs[1], pypiVersion(qs[2])
		}
		if len(qs) >= 2 && qs[0] == "simple" {
			return qs[1], ""
		}
	case "docker":
		for _, k := range []string{"/manifests/", "/blobs/", "/tags/"} {
			if img, ref, ok := strings.Cut(p, k); ok {
				if k == "/manifests/" && !strings.HasPrefix(ref, "sha256:") {
					return img, ref
				}
				return img, ""
			}
		}
	case "go":
		if strings.HasPrefix(p, "sumdb/") {
			return "", ""
		}
		return goComponent(p)
	case "apt":
		if strings.HasSuffix(file, ".deb") { // name_version_arch.deb
			if parts := strings.Split(strings.TrimSuffix(file, ".deb"), "_"); len(parts) == 3 {
				return parts[0], parts[1]
			}
		}
	case "conda":
		if m := condaFileRe.FindStringSubmatch(file); m != nil {
			return m[1], m[2]
		}
	case "cargo":
		return cargoComponent(p)
	case "pub":
		return pubComponent(p)
	case "huggingface":
		return hfComponent(p)
	case "alpine":
		return alpineComponent(file)
	case "yum":
		if strings.HasSuffix(file, ".rpm") { // name-version-release.arch.rpm
			base := strings.TrimSuffix(file, ".rpm")
			if i := strings.LastIndex(base, "."); i > 0 {
				base = base[:i]
			}
			if i := strings.LastIndex(base, "-"); i > 0 {
				if j := strings.LastIndex(base[:i], "-"); j > 0 {
					return base[:j], base[j+1:]
				}
			}
		}
	}
	return "", ""
}

// validPath rejects empty, absolute, non-canonical and traversal paths.
func validPath(p string) bool {
	return p != "" && path.Clean(p) == p && !strings.HasPrefix(p, "/") && p != ".." && !strings.HasPrefix(p, "../")
}

var errPathName = httpErr{400, "file names must be valid UTF-8 without control characters"}

// printablePath rejects names nobody could read or type. It is checked when something is stored, not on every request,
// so files stored before this rule can still be downloaded and deleted.
func printablePath(p string) bool {
	return utf8.ValidString(p) && !strings.ContainsFunc(p, unicode.IsControl)
}

// checkRedeploy applies the repository's redeploy rule to an upload of path p. Handlers call it early, to refuse
// before reading the body; assetMeta.Guard makes the decision that counts, under the write lock.
func (a *App) checkRedeploy(repo *Repo, p string) error { return a.checkRedeployOf(repo, p, "") }

func (a *App) checkRedeployOf(repo *Repo, p, sha string) error {
	if repo.AllowRedeploy {
		return nil
	}
	if repo.Format == "maven" && (strings.Contains(p, "SNAPSHOT") || strings.Contains(path.Base(p), "maven-metadata.xml")) {
		return nil
	}
	x, err := a.findAsset(repo.Name, p)
	if err != nil {
		return nil
	}
	if (sha == "" || sha == x.Blob) && !a.blobs.Has(x.Blob, x.Size) {
		return nil // the stored file is lost or damaged: uploading the same content again repairs it
	}
	return httpErr{400, "repository does not allow updating assets: " + p}
}

func (a *App) baseURL(r *http.Request) string {
	if b := a.settings().BaseURL; b != "" {
		return strings.TrimSuffix(b, "/")
	}
	scheme, host := "http", r.Host
	if r.TLS != nil {
		scheme = "https"
	}
	if a.fromTrustedProxy(r) { // only a known reverse proxy may tell us the public scheme and host
		if p := strings.ToLower(r.Header.Get("X-Forwarded-Proto")); p == "https" || p == "http" {
			scheme = p
		}
		if fh, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Host"), ","); strings.TrimSpace(fh) != "" {
			host = strings.TrimSpace(fh)
		}
	}
	return scheme + "://" + host
}

func (a *App) serveAsset(w http.ResponseWriter, r *http.Request, x *Asset) {
	f, err := a.blobs.Open(x.Blob)
	if err != nil {
		http.Error(w, "asset content missing from blob store", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", x.ContentType)
	w.Header().Set("ETag", `"`+x.Blob+`"`)
	if et := upstreamAttr(x, "upstreamEtag"); et != "" { // same ETag as on the first (streamed) answer
		w.Header().Set("ETag", et)
	}
	if r.Method == http.MethodGet {
		a.markDownloaded(x.ID)
	}
	http.ServeContent(w, r, "", time.Unix(x.UpdatedAt, 0), f)
}

func resolveError(w http.ResponseWriter, err error) {
	var he httpErr
	switch {
	case errors.Is(err, errNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.As(err, &he):
		http.Error(w, he.msg, he.code)
	default:
		log.Printf("request failed: %v", err)
		http.Error(w, clientError(err), http.StatusBadGateway)
	}
}

// clientError is what a client may read about an error. Upstream addresses and paths on the server are for the
// administrator, who finds them in the log and on the repository's page.
func clientError(err error) string {
	var st upstreamStatus
	var ue *url.Error
	var ne net.Error
	var pe *fs.PathError
	switch {
	case errors.As(err, &st):
		return "the upstream answered " + st.status
	case errors.As(err, &ue), errors.As(err, &ne):
		return "the upstream could not be reached"
	case errors.As(err, &pe):
		return "the server could not read or write its storage; see its log"
	}
	return err.Error()
}

// handleRepo serves /repository/{repo}/{path...} for all non-docker formats.
func (a *App) handleRepo(w http.ResponseWriter, r *http.Request) {
	repo, err := a.getRepo(r.PathValue("repo"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	p := r.PathValue("path")
	if repo.Offline {
		http.Error(w, "repository "+repo.Name+" is offline", http.StatusServiceUnavailable)
		return
	}
	if repo.Format == "npm" && strings.HasPrefix(p, "-/user/") {
		a.npmLogin(w, r) // credentials are in the body
		return
	}
	u := a.authenticate(r)
	write := r.Method != http.MethodGet && r.Method != http.MethodHead
	if repo.Format == "lfs" && (p == "objects/batch" || p == "verify") {
		write = false // POSTs that also serve downloads; uploading is checked inside the handler
	}
	if repo.Format == "huggingface" && r.Method == http.MethodPost && strings.HasPrefix(p, "api/") && strings.Contains(p, "/paths-info/") {
		write = false // a read: the client posts the list of paths it wants information about
	}
	if repo.Format == "npm" && r.Method == http.MethodPost && p == npmAuditPath {
		write = false // a read: the client posts the list of packages it wants to know about
	}
	if !a.can(u, repo, write) {
		deny(w, u)
		return
	}
	if write && repo.Type != "hosted" {
		http.Error(w, "cannot deploy to a "+repo.Type+" repository", http.StatusMethodNotAllowed)
		return
	}
	if write && r.Method != http.MethodDelete {
		if err := a.checkWritable(repo); err != nil {
			resolveError(w, err)
			return
		}
	}
	if (repo.Format == "apt" || repo.Format == "yum") && p == "repository.key" && !write {
		a.publicKeyHandler(w, r)
		return
	}
	switch repo.Format {
	case "npm":
		a.npmHandler(w, r, repo, p, u)
	case "pypi":
		a.pypiHandler(w, r, repo, p, u)
	case "go":
		a.goHandler(w, r, repo, p, u)
	case "apt":
		a.aptHandler(w, r, repo, p, u)
	case "yum":
		a.yumHandler(w, r, repo, p, u)
	case "conda":
		a.condaHandler(w, r, repo, p, u)
	case "cargo":
		a.cargoHandler(w, r, repo, p, u)
	case "pub":
		a.pubHandler(w, r, repo, p, u)
	case "huggingface":
		a.hfHandler(w, r, repo, p, u)
	case "lfs":
		a.lfsHandler(w, r, repo, p, u)
	case "alpine":
		a.alpineHandler(w, r, repo, p, u)
	case "docker":
		http.Error(w, "docker repositories are served at /v2/"+repo.Name+"/<image>", http.StatusNotFound)
	default:
		a.rawHandler(w, r, repo, p, u)
	}
}

// rawHandler implements plain path-based storage, used by raw and maven.
func (a *App) rawHandler(w http.ResponseWriter, r *http.Request, repo *Repo, p string, u *User) {
	if !validPath(p) {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if repo.Format == "maven" && repo.Type == "group" && a.mavenGroupMetadata(w, r, repo, p) {
			return
		}
		sctx, sink := streamTo(w, r)
		x, err := a.resolve(sctx, repo, p, r.Header, 0)
		if sink.handled(err) {
			return
		}
		if err != nil {
			resolveError(w, err)
			return
		}
		a.serveAsset(w, r, x)
	case http.MethodPut, http.MethodPost:
		if err := a.checkRedeploy(repo, p); err != nil {
			resolveError(w, err)
			return
		}
		comp, ver := componentOf(repo.Format, p)
		if _, err := a.putAsset(repo.Name, p, r.Body, assetMeta{Component: comp, Version: ver, Uploader: u.Username, Guard: repo}); err != nil {
			resolveError(w, err)
			return
		}
		a.audit(u, "asset.upload", repo.Name+"/"+p)
		w.WriteHeader(http.StatusCreated)
	case http.MethodDelete:
		a.deletePath(w, r, repo, p, u)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// deletePath removes one asset via the client API (DELETE), keeping indexes consistent.
func (a *App) deletePath(w http.ResponseWriter, r *http.Request, repo *Repo, p string, u *User) {
	list, err := a.removeAssets("repo=? AND path=?", repo.Name, p)
	if err != nil || len(list) == 0 {
		http.NotFound(w, r)
		return
	}
	a.audit(u, "asset.delete", repo.Name+"/"+p)
	w.WriteHeader(http.StatusNoContent)
}

// reindex rebuilds generated metadata for a hosted repository after its contents change.
func (a *App) reindex(name string) error {
	repo, err := a.getRepo(name)
	if err != nil || repo.Type != "hosted" {
		return nil
	}
	switch repo.Format {
	case "apt", "yum":
		return a.rebuilds.do(name, func() error {
			repo, err := a.getRepo(name) // its settings may have changed while this waited
			switch {
			case err != nil:
				return nil // deleted meanwhile
			case repo.Format == "apt":
				return a.aptReindex(repo)
			}
			return a.yumReindex(repo)
		})
	case "npm":
		return a.npmPrune(repo, "")
	}
	return nil
}
