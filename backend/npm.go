package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"path"
	"strings"
	"time"
)

// npm layout: packument at "<name>/package.json", tarballs at "<name>/-/<file>.tgz".
func (a *App) npmHandler(w http.ResponseWriter, r *http.Request, repo *Repo, p string, u *User) {
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case p == "-/whoami":
		if u == nil {
			deny(w, u)
			return
		}
		writeJSON(w, 200, map[string]string{"username": u.Username})
	case p == "-/ping":
		writeJSON(w, 200, map[string]any{})
	case p == npmAuditPath && r.Method == http.MethodPost:
		a.npmAudit(w, r, repo)
	case strings.HasPrefix(p, "-/"):
		http.NotFound(w, r) // ponytail: no npm search / dist-tag API; the UI search covers browsing
	case strings.Contains(p, "/-/") && read:
		sctx, sink := streamTo(w, r)
		x, err := a.resolve(sctx, repo, p, nil, 0)
		if sink.handled(err) {
			return
		}
		if err != nil {
			resolveError(w, err)
			return
		}
		a.serveAsset(w, r, x)
	case r.Method == http.MethodPut && !strings.Contains(p, "/-"):
		a.npmPublish(w, r, repo, p, u)
	case read && p != "":
		a.npmPackument(w, r, repo, p)
	default:
		// ponytail: npm unpublish/deprecate not supported; delete versions from the UI
		http.Error(w, "unsupported npm operation", http.StatusMethodNotAllowed)
	}
}

// npmPackument serves package metadata with tarball URLs rewritten to point at this repository.
func (a *App) npmPackument(w http.ResponseWriter, r *http.Request, repo *Repo, name string) {
	x, err := a.resolve(r.Context(), repo, name+"/package.json", nil, 0)
	if err != nil {
		var he httpErr
		switch {
		case isMissing(err):
			writeJSON(w, http.StatusNotFound, errBody("not found"))
		case errors.As(err, &he):
			writeJSON(w, he.code, errBody(he.msg))
		default: // npm retries a 5xx, but takes a 404 for "no such package"
			writeJSON(w, http.StatusBadGateway, errBody(err.Error()))
		}
		return
	}
	data, err := a.readAsset(x)
	var doc map[string]any
	if err == nil {
		err = json.Unmarshal(data, &doc)
	}
	if err != nil {
		http.Error(w, "corrupt package metadata", http.StatusInternalServerError)
		return
	}
	prefix := a.baseURL(r) + "/repository/" + repo.Name + "/" + name + "/-/"
	versions, _ := doc["versions"].(map[string]any)
	for _, v := range versions {
		if dist := npmDist(v); dist != nil {
			if tb, ok := dist["tarball"].(string); ok {
				dist["tarball"] = prefix + path.Base(tb)
			}
		}
	}
	writeJSON(w, http.StatusOK, doc)
}

func (a *App) npmPublish(w http.ResponseWriter, r *http.Request, repo *Repo, name string, u *User) {
	var body struct {
		Name        string                     `json:"name"`
		Versions    map[string]json.RawMessage `json:"versions"`
		DistTags    map[string]string          `json:"dist-tags"`
		Attachments map[string]struct {
			Data string `json:"data"`
		} `json:"_attachments"`
	}
	if !validPath(name) || strings.HasPrefix(name, "-") {
		writeJSON(w, 400, errBody("invalid package name"))
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<30)).Decode(&body); err != nil || body.Name != name {
		writeJSON(w, 400, errBody("invalid publish request"))
		return
	}
	a.npmMu.Lock()
	defer a.npmMu.Unlock()

	metaPath := name + "/package.json"
	doc := map[string]any{"name": name}
	if x, err := a.findAsset(repo.Name, metaPath); err == nil {
		if data, err := a.readAsset(x); err == nil {
			json.Unmarshal(data, &doc)
		}
	}
	versions, tags, times := subMap(doc, "versions"), subMap(doc, "dist-tags"), subMap(doc, "time")
	if !repo.AllowRedeploy { // the attachment names are the client's: none may replace a published version's tarball
		for file := range body.Attachments {
			x, err := a.findAsset(repo.Name, name+"/-/"+path.Base(file))
			if err != nil {
				continue
			}
			if _, published := versions[x.Version]; published {
				writeJSON(w, http.StatusForbidden, errBody("cannot publish over existing version "+x.Version))
				return
			}
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var ver string
	for v, raw := range body.Versions {
		if _, exists := versions[v]; exists && !repo.AllowRedeploy {
			writeJSON(w, http.StatusForbidden, errBody("cannot publish over existing version "+v))
			return
		}
		var vm map[string]any
		if json.Unmarshal(raw, &vm) != nil || vm == nil {
			writeJSON(w, 400, errBody("invalid publish request: version "+v+" is not an object"))
			return
		}
		versions[v], times[v], ver = vm, now, v
	}
	for t, v := range body.DistTags {
		tags[t] = v
	}
	if _, ok := times["created"]; !ok {
		times["created"] = now
	}
	times["modified"] = now

	for file, att := range body.Attachments {
		data, err := base64.StdEncoding.DecodeString(att.Data)
		if err != nil {
			writeJSON(w, 400, errBody("invalid attachment encoding"))
			return
		}
		_, err = a.putAsset(repo.Name, name+"/-/"+path.Base(file), bytes.NewReader(data),
			assetMeta{ContentType: "application/octet-stream", Component: name, Version: ver, Uploader: u.Username})
		if err != nil {
			code := 500
			var he httpErr
			if errors.As(err, &he) {
				code = he.code
			}
			writeJSON(w, code, errBody(clientError(err)))
			return
		}
	}
	buf, _ := json.Marshal(doc)
	if _, err := a.putAsset(repo.Name, metaPath, bytes.NewReader(buf),
		assetMeta{ContentType: "application/json", Component: name, Uploader: u.Username, Derived: true}); err != nil {
		writeJSON(w, 500, errBody(clientError(err)))
		return
	}
	a.audit(u, "npm.publish", repo.Name+"/"+name, ver)
	writeJSON(w, http.StatusCreated, map[string]bool{"ok": true})
}

// npmDist returns the "dist" object of one packument version, or nil. Packuments come from publishers
// and upstream registries, so nothing about their shape is taken for granted.
func npmDist(version any) map[string]any {
	v, _ := version.(map[string]any)
	dist, _ := v["dist"].(map[string]any)
	return dist
}

func subMap(doc map[string]any, key string) map[string]any {
	m, ok := doc[key].(map[string]any)
	if !ok {
		m = map[string]any{}
		doc[key] = m
	}
	return m
}

// npmLogin handles `npm login --auth-type=legacy` by issuing an API token.
func (a *App) npmLogin(w http.ResponseWriter, r *http.Request) {
	var body struct{ Name, Password string }
	if r.Method != http.MethodPut || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body) != nil {
		writeJSON(w, 400, errBody("invalid login request"))
		return
	}
	u := a.passwordLogin(r, body.Name, body.Password)
	if u == nil {
		writeJSON(w, 401, errBody("invalid username or password"))
		return
	}
	tok, err := a.createToken(u.Username, "npm login", "api", scopeFull, 0)
	if err != nil {
		writeJSON(w, 500, errBody(err.Error()))
		return
	}
	a.audit(u, "token.create", "npm login")
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "id": "org.couchdb.user:" + u.Username, "token": tok})
}

// npmPrune drops versions whose tarballs were deleted (from the UI or cleanup) from hosted packuments: that of one
// package, or with name "" of all.
func (a *App) npmPrune(repo *Repo, name string) error {
	a.npmMu.Lock()
	defer a.npmMu.Unlock()
	where, args := `WHERE repo=? AND path LIKE '%/package.json' AND path NOT LIKE '%/-/%'`, []any{repo.Name}
	if name != "" {
		where, args = `WHERE repo=? AND path=?`, []any{repo.Name, name + "/package.json"}
	}
	metas, err := a.queryAssets(where, args...)
	if err != nil {
		return err
	}
	for _, m := range metas {
		name := strings.TrimSuffix(m.Path, "/package.json")
		data, err := a.readAsset(m)
		var doc map[string]any
		if err != nil || json.Unmarshal(data, &doc) != nil {
			continue
		}
		versions, tags, times := subMap(doc, "versions"), subMap(doc, "dist-tags"), subMap(doc, "time")
		changed := false
		for v, raw := range versions {
			tb, _ := npmDist(raw)["tarball"].(string)
			if _, err := a.findAsset(repo.Name, name+"/-/"+path.Base(tb)); err != nil {
				delete(versions, v)
				delete(times, v)
				changed = true
			}
		}
		if !changed {
			continue
		}
		if len(versions) == 0 {
			if _, err := a.deleteAssets("id=?", m.ID); err != nil {
				return err
			}
			continue
		}
		newest, newestT := "", ""
		for v := range versions {
			if t, _ := times[v].(string); t >= newestT {
				newest, newestT = v, t
			}
		}
		for t, v := range tags {
			if name, _ := v.(string); versions[name] == nil {
				delete(tags, t)
			}
		}
		if _, ok := tags["latest"]; !ok {
			tags["latest"] = newest
		}
		buf, _ := json.Marshal(doc)
		if _, err := a.putAsset(repo.Name, m.Path, bytes.NewReader(buf),
			assetMeta{ContentType: "application/json", Component: name, Uploader: m.Uploader, Derived: true}); err != nil {
			return err
		}
	}
	return nil
}

// npmAuditPath is where `npm audit` and `npm install` ask for known vulnerabilities.
const npmAuditPath = "-/npm/v1/security/advisories/bulk"

// npmAudit forwards an audit to the upstreams of a proxy or group and merges their answers. Packages stored in a hosted
// member are left out: their names are nobody else's business, and a public package of the same name is a different one.
func (a *App) npmAudit(w http.ResponseWriter, r *http.Request, repo *Repo) {
	body := io.Reader(http.MaxBytesReader(w, r.Body, 16<<20))
	if r.Header.Get("Content-Encoding") == "gzip" { // what npm sends
		zr, err := gzip.NewReader(body)
		if err != nil {
			writeJSON(w, 400, errBody("invalid audit request"))
			return
		}
		body = io.LimitReader(zr, 64<<20)
	}
	asked := map[string]json.RawMessage{} // package -> installed versions
	if json.NewDecoder(body).Decode(&asked) != nil {
		writeJSON(w, 400, errBody("invalid audit request"))
		return
	}
	var proxies []*Repo
	for _, name := range a.holders(repo) {
		m, err := a.getRepo(name)
		if err != nil {
			continue
		}
		if m.Type == "proxy" {
			proxies = append(proxies, m)
			continue
		}
		for pkg := range asked {
			if _, err := a.findAsset(m.Name, pkg+"/package.json"); err == nil {
				delete(asked, pkg)
			}
		}
	}
	found := map[string][]json.RawMessage{}
	if len(asked) > 0 {
		req, _ := json.Marshal(asked)
		answered := false
		var failed error
		for _, m := range proxies {
			var part map[string][]json.RawMessage
			data, err := a.postRemote(r.Context(), m, strings.TrimSuffix(m.RemoteURL, "/")+"/"+npmAuditPath, req, "application/json")
			if err == nil {
				err = json.Unmarshal(data, &part)
			}
			if err != nil {
				failed = err
				continue
			}
			answered = true
			for pkg, list := range part {
				if _, ok := found[pkg]; !ok {
					found[pkg] = list
				}
			}
		}
		if failed != nil && !answered { // "no vulnerabilities" would be a lie
			log.Printf("npm audit through %s: %v", repo.Name, failed)
			writeJSON(w, http.StatusBadGateway, errBody("the upstream registry could not be asked for vulnerabilities: "+clientError(failed)))
			return
		}
	}
	writeJSON(w, http.StatusOK, found)
}
