package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Docker Registry HTTP API v2. Image names are "<repository>/<image>", e.g.
//   docker pull localhost:8081/docker-hub/library/nginx
// Asset layout: "<image>/blobs/<digest>", "<image>/manifests/<tag|digest>".

var (
	reUpload   = regexp.MustCompile(`^(.+)/blobs/uploads/([0-9a-f]*)$`)
	reBlob     = regexp.MustCompile(`^(.+)/blobs/(sha256:[0-9a-f]{64})$`)
	reManifest = regexp.MustCompile(`^(.+)/manifests/([A-Za-z0-9_.:-]{1,128})$`)
	reTags     = regexp.MustCompile(`^(.+)/tags/list$`)
	reDigest   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

func dockerErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"errors": []map[string]string{{"code": code, "message": msg}}})
}

func (a *App) handleDocker(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	p := r.PathValue("path")
	u := a.authenticate(r)

	if p == "" { // version check; challenge so clients send credentials afterwards
		if u == nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="RepoMan"`)
			dockerErr(w, 401, "UNAUTHORIZED", "authentication required")
			return
		}
		writeJSON(w, 200, map[string]any{})
		return
	}
	if p == "_catalog" {
		a.dockerCatalog(w, r, a.readableRepos(u))
		return
	}

	var kind, name, ref string
	if m := reUpload.FindStringSubmatch(p); m != nil {
		kind, name, ref = "upload", m[1], m[2]
	} else if m := reBlob.FindStringSubmatch(p); m != nil {
		kind, name, ref = "blob", m[1], m[2]
	} else if m := reManifest.FindStringSubmatch(p); m != nil {
		kind, name, ref = "manifest", m[1], m[2]
	} else if m := reTags.FindStringSubmatch(p); m != nil {
		kind, name = "tags", m[1]
	} else {
		dockerErr(w, 404, "UNSUPPORTED", "unknown endpoint")
		return
	}
	repoName, image, ok := strings.Cut(name, "/")
	repo, err := a.getRepo(repoName)
	if !ok || err != nil || repo.Format != "docker" {
		dockerErr(w, 404, "NAME_UNKNOWN", "image names must be <docker-repository>/<image>")
		return
	}
	if repo.Offline {
		dockerErr(w, 503, "UNAVAILABLE", "repository "+repo.Name+" is offline")
		return
	}
	write := r.Method != http.MethodGet && r.Method != http.MethodHead
	if !a.can(u, repo, write) {
		if u == nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="RepoMan"`)
			dockerErr(w, 401, "UNAUTHORIZED", "authentication required")
		} else {
			dockerErr(w, 403, "DENIED", "insufficient permissions")
		}
		return
	}
	if write && repo.Type != "hosted" {
		dockerErr(w, 405, "UNSUPPORTED", "cannot push to a "+repo.Type+" repository")
		return
	}
	if write && r.Method != http.MethodDelete {
		if err := a.checkWritable(repo); err != nil {
			dockerErr(w, err.(httpErr).code, "DENIED", err.Error())
			return
		}
	}

	switch kind {
	case "upload":
		a.dockerUpload(w, r, repo, name, image, ref, u)
	case "blob":
		a.dockerBlob(w, r, repo, image, ref)
	case "manifest":
		a.dockerManifest(w, r, repo, name, image, ref, u)
	case "tags":
		tags := a.dockerTags(r.Context(), repo, image, 0)
		if tags == nil {
			dockerErr(w, 404, "NAME_UNKNOWN", "repository name not known")
			return
		}
		writeJSON(w, 200, map[string]any{"name": name, "tags": dockerPage(w, r, tags)})
	}
}

// dockerMissing answers a pull that found nothing: 404, or a gateway error when an upstream could not be asked.
func dockerMissing(w http.ResponseWriter, err error, code, msg string) {
	if isMissing(err) {
		dockerErr(w, 404, code, msg)
		return
	}
	status := http.StatusBadGateway
	var he httpErr
	if errors.As(err, &he) {
		status = he.code
	}
	dockerErr(w, status, "UNAVAILABLE", clientError(err))
}

func (a *App) dockerBlob(w http.ResponseWriter, r *http.Request, repo *Repo, image, digest string) {
	p := image + "/blobs/" + digest
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		sctx, sink := streamTo(w, r)
		sink.hdr = http.Header{"Docker-Content-Digest": {digest}, "Content-Type": {"application/octet-stream"}}
		x, err := a.resolve(sctx, repo, p, r.Header, 0)
		if sink.handled(err) {
			return
		}
		if err != nil {
			dockerMissing(w, err, "BLOB_UNKNOWN", "blob unknown")
			return
		}
		w.Header().Set("Docker-Content-Digest", digest)
		x.ContentType = "application/octet-stream"
		a.serveAsset(w, r, x)
	case http.MethodDelete:
		if _, err := a.deleteAssets("repo=? AND path=?", repo.Name, p); err != nil {
			dockerErr(w, 500, "UNKNOWN", clientError(err))
			return
		}
		w.WriteHeader(http.StatusAccepted)
	default:
		dockerErr(w, 405, "UNSUPPORTED", "method not allowed")
	}
}

// dockerLinkBlob lets a hosted repo serve a layer already pushed under another image (dedupe across images).
func (a *App) dockerLinkBlob(repo *Repo, p string) (*Asset, error) {
	image, digest, ok := strings.Cut(p, "/blobs/")
	if !ok || !strings.HasPrefix(digest, "sha256:") {
		return nil, errNotFound
	}
	list, err := a.queryAssets(`WHERE repo=? AND blob=? LIMIT 1`, repo.Name, strings.TrimPrefix(digest, "sha256:"))
	if err != nil || len(list) == 0 {
		return nil, errNotFound
	}
	return a.linkAsset(repo.Name, p, list[0], assetMeta{ContentType: "application/octet-stream", Component: image, Uploader: list[0].Uploader, Derived: true})
}

func (a *App) dockerUpload(w http.ResponseWriter, r *http.Request, repo *Repo, name, image, id string, u *User) {
	q := r.URL.Query()
	location := func(id string) string { return "/v2/" + name + "/blobs/uploads/" + id }
	uploadFailed := func(err error, code int, kind string) {
		var he httpErr
		if errors.As(err, &he) && he.code == http.StatusInsufficientStorage {
			code, kind = he.code, "DENIED"
		}
		dockerErr(w, code, kind, clientError(err))
	}
	finish := func(digest string, body io.Reader) {
		if !reDigest.MatchString(digest) {
			dockerErr(w, 400, "DIGEST_INVALID", "the digest parameter must be sha256:<64 hex digits>")
			return
		}
		if _, err := a.putAsset(repo.Name, image+"/blobs/"+digest, body, assetMeta{
			ContentType: "application/octet-stream", Component: image, Uploader: u.Username,
			WantSHA: strings.TrimPrefix(digest, "sha256:"),
		}); err != nil {
			uploadFailed(err, 400, "DIGEST_INVALID")
			return
		}
		w.Header().Set("Location", "/v2/"+name+"/blobs/"+digest)
		w.Header().Set("Docker-Content-Digest", digest)
		w.WriteHeader(http.StatusCreated)
	}
	progress := func(id string, status int) {
		var size int64
		if st, err := os.Stat(filepath.Join(a.uploads, id)); err == nil {
			size = st.Size()
		}
		w.Header().Set("Location", location(id))
		w.Header().Set("Docker-Upload-UUID", id)
		w.Header().Set("Range", "0-"+strconv.FormatInt(max(size-1, 0), 10))
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(status)
	}
	file := filepath.Join(a.uploads, id)
	chunk := func() io.Reader { // the parts of an upload together must fit the quota
		var sofar int64
		if st, err := os.Stat(file); err == nil {
			sofar = st.Size()
		}
		return a.withinQuota(repo.Name, sofar, r.Body)
	}

	switch {
	case r.Method == http.MethodPost && id == "":
		if mount := q.Get("mount"); reDigest.MatchString(mount) {
			if _, err := a.dockerLinkBlob(repo, image+"/blobs/"+mount); err == nil {
				w.Header().Set("Location", "/v2/"+name+"/blobs/"+mount)
				w.Header().Set("Docker-Content-Digest", mount)
				w.WriteHeader(http.StatusCreated)
				return
			}
		}
		if d := q.Get("digest"); d != "" { // monolithic upload
			finish(d, r.Body)
			return
		}
		id = randomHex(16)
		if err := os.WriteFile(filepath.Join(a.uploads, id), nil, 0o644); err != nil {
			dockerErr(w, 500, "UNKNOWN", clientError(err))
			return
		}
		progress(id, http.StatusAccepted)
	case id == "":
		dockerErr(w, 404, "BLOB_UPLOAD_UNKNOWN", "upload unknown")
	case r.Method == http.MethodPatch:
		if err := appendFile(file, chunk()); err != nil {
			uploadFailed(err, 404, "BLOB_UPLOAD_UNKNOWN")
			return
		}
		progress(id, http.StatusAccepted)
	case r.Method == http.MethodPut:
		if err := appendFile(file, chunk()); err != nil {
			uploadFailed(err, 404, "BLOB_UPLOAD_UNKNOWN")
			return
		}
		f, err := os.Open(file)
		if err != nil {
			dockerErr(w, 404, "BLOB_UPLOAD_UNKNOWN", clientError(err))
			return
		}
		finish(q.Get("digest"), f)
		f.Close()
		os.Remove(file)
	case r.Method == http.MethodGet:
		if _, err := os.Stat(file); err != nil {
			dockerErr(w, 404, "BLOB_UPLOAD_UNKNOWN", "upload unknown")
			return
		}
		progress(id, http.StatusNoContent)
	case r.Method == http.MethodDelete:
		os.Remove(file)
		w.WriteHeader(http.StatusNoContent)
	default:
		dockerErr(w, 405, "UNSUPPORTED", "method not allowed")
	}
}

func appendFile(file string, r io.Reader) error {
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func (a *App) dockerManifest(w http.ResponseWriter, r *http.Request, repo *Repo, name, image, ref string, u *User) {
	prefix := image + "/manifests/"
	isDigest := strings.HasPrefix(ref, "sha256:")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		x, err := a.resolve(r.Context(), repo, prefix+ref, r.Header, 0)
		if err != nil {
			dockerMissing(w, err, "MANIFEST_UNKNOWN", "manifest unknown")
			return
		}
		w.Header().Set("Docker-Content-Digest", "sha256:"+x.Blob)
		a.serveAsset(w, r, x)
	case http.MethodPut:
		data, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		if err != nil {
			dockerErr(w, 400, "MANIFEST_INVALID", clientError(err))
			return
		}
		sum := sha256.Sum256(data)
		digest := "sha256:" + hex.EncodeToString(sum[:])
		if isDigest && ref != digest {
			dockerErr(w, 400, "DIGEST_INVALID", "manifest digest mismatch")
			return
		}
		if !isDigest {
			if err := a.checkRedeploy(repo, prefix+ref); err != nil {
				dockerErr(w, 400, "DENIED", clientError(err))
				return
			}
		}
		if missing, err := a.dockerUseBlobs(repo, image, data); err != nil {
			dockerErr(w, 500, "UNKNOWN", clientError(err))
			return
		} else if missing != "" {
			dockerErr(w, 400, "MANIFEST_BLOB_UNKNOWN", "push "+missing+" first: this image needs it")
			return
		}
		meta := assetMeta{ContentType: r.Header.Get("Content-Type"), Component: image, Uploader: u.Username}
		if _, err := a.putAsset(repo.Name, prefix+digest, bytes.NewReader(data), meta); err != nil {
			var he httpErr
			if errors.As(err, &he) {
				dockerErr(w, he.code, "DENIED", he.msg)
				return
			}
			dockerErr(w, 500, "UNKNOWN", clientError(err))
			return
		}
		if !isDigest {
			meta.Version, meta.Guard, meta.Derived = ref, repo, true
			if _, err := a.putAsset(repo.Name, prefix+ref, bytes.NewReader(data), meta); err != nil {
				var he httpErr
				if errors.As(err, &he) { // someone else pushed this tag a moment earlier
					dockerErr(w, he.code, "DENIED", he.msg)
					return
				}
				dockerErr(w, 500, "UNKNOWN", clientError(err))
				return
			}
			a.audit(u, "docker.push", repo.Name+"/"+image+":"+ref)
		}
		w.Header().Set("Location", "/v2/"+name+"/manifests/"+digest)
		w.Header().Set("Docker-Content-Digest", digest)
		w.WriteHeader(http.StatusCreated)
	case http.MethodDelete:
		var list []*Asset
		var err error
		if isDigest { // deleting by digest removes every tag pointing at it
			list, err = a.deleteAssets(`repo=? AND substr(path, 1, ?)=? AND blob=?`, repo.Name, len(prefix), prefix, strings.TrimPrefix(ref, "sha256:"))
		} else {
			list, err = a.deleteAssets(`repo=? AND path=?`, repo.Name, prefix+ref)
		}
		if err != nil {
			dockerErr(w, 500, "UNKNOWN", clientError(err))
			return
		}
		if len(list) == 0 {
			dockerErr(w, 404, "MANIFEST_UNKNOWN", "manifest unknown")
			return
		}
		a.audit(u, "docker.delete", repo.Name+"/"+image+"@"+ref)
		w.WriteHeader(http.StatusAccepted)
	default:
		dockerErr(w, 405, "UNSUPPORTED", "method not allowed")
	}
}

// dockerUseBlobs marks the config and layers of a manifest as just used and returns the first one that is not
// stored. Clients skip layers the server has, so without this a cleanup between that check and the push of the
// manifest would leave an image that cannot be pulled.
func (a *App) dockerUseBlobs(repo *Repo, image string, manifest []byte) (missing string, err error) {
	type ref struct {
		Digest string
		URLs   []string // stored elsewhere (Windows base layers): not pushed
	}
	var doc struct {
		Config ref
		Layers []ref
	}
	if json.Unmarshal(manifest, &doc) != nil {
		return "", nil
	}
	for _, d := range append([]ref{doc.Config}, doc.Layers...) {
		if !reDigest.MatchString(d.Digest) || len(d.URLs) > 0 {
			continue
		}
		p := image + "/blobs/" + d.Digest
		res, err := a.db.Exec(`UPDATE assets SET updated_at=? WHERE repo=? AND path=?`, time.Now().Unix(), repo.Name, p)
		if err != nil {
			return "", err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			continue
		}
		if _, err := a.dockerLinkBlob(repo, p); errors.Is(err, errNotFound) {
			return d.Digest, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", nil
}

// dockerTags returns nil when the image is unknown.
func (a *App) dockerTags(ctx context.Context, repo *Repo, image string, depth int) []string {
	set := map[string]bool{}
	found := false
	switch repo.Type {
	case "hosted":
		under, args := prefixWhere(image + "/manifests/")
		a.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM assets WHERE repo=?`+under+`)`, append([]any{repo.Name}, args...)...).Scan(&found)
		if rows, err := a.db.Query(`SELECT DISTINCT version FROM assets WHERE repo=? AND component=? AND version!=''`, repo.Name, image); err == nil && found {
			defer rows.Close()
			for rows.Next() {
				var t string
				rows.Scan(&t)
				set[t] = true
			}
		}
	case "proxy":
		if x, err := a.proxyGet(ctx, repo, image+"/tags/list", nil); err == nil {
			var body struct{ Tags []string }
			if data, err := a.readAsset(x); err == nil && json.Unmarshal(data, &body) == nil {
				found = true
				for _, t := range body.Tags {
					set[t] = true
				}
			}
		}
	case "group":
		if depth > 5 {
			return nil
		}
		for _, m := range a.members(repo) {
			if tags := a.dockerTags(ctx, m, image, depth+1); tags != nil {
				found = true
				for _, t := range tags {
					set[t] = true
				}
			}
		}
	}
	if !found {
		return nil
	}
	out := make([]string, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// dockerPage applies the registry API's ?n= and ?last= to a sorted list and links to the next page.
func dockerPage(w http.ResponseWriter, r *http.Request, list []string) []string {
	q := r.URL.Query()
	if last := q.Get("last"); last != "" {
		i, found := slices.BinarySearch(list, last)
		if found {
			i++
		}
		list = list[i:]
	}
	if n, err := strconv.Atoi(q.Get("n")); err == nil && n >= 0 && n < len(list) {
		list = list[:n]
		if n > 0 {
			w.Header().Set("Link", "<"+r.URL.Path+"?"+url.Values{"n": {strconv.Itoa(n)}, "last": {list[n-1]}}.Encode()+`>; rel="next"`)
		}
	}
	return list
}

func (a *App) dockerCatalog(w http.ResponseWriter, r *http.Request, readable []string) {
	names := []string{}
	if len(readable) == 0 {
		writeJSON(w, 200, map[string]any{"repositories": names})
		return
	}
	// images come from the components table and each needs one (repo, path) lookup for a manifest ('0' follows '/'):
	// searching all files for manifests reads every row, seconds on a large server
	rows, err := a.db.Query(`SELECT i.repo, i.component FROM (SELECT repo, name AS component FROM components
			WHERE repo IN (SELECT name FROM repositories WHERE format='docker') AND repo IN (`+placeholders(len(readable))+`)) i
		WHERE EXISTS (SELECT 1 FROM assets b WHERE b.repo=i.repo AND b.path>=i.component||'/manifests/' AND b.path<i.component||'/manifests0') ORDER BY 1, 2`, anySlice(readable)...)
	if err != nil {
		dockerErr(w, 500, "UNKNOWN", clientError(err))
		return
	}
	defer rows.Close()
	for rows.Next() {
		var repo, img string
		rows.Scan(&repo, &img)
		names = append(names, repo+"/"+img)
	}
	sort.Strings(names)
	writeJSON(w, 200, map[string]any{"repositories": dockerPage(w, r, names)})
}
