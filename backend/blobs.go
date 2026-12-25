package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
)

// Blobs is a content-addressed file store: identical content is stored once.
type Blobs struct{ dir string }

func (b *Blobs) path(sha string) string {
	return filepath.Join(b.dir, sha[:2], sha[2:4], sha)
}

// Write streams r to a temp file, returning its path and sha256. Call Commit or Discard after.
// Extra writers receive the bytes as they arrive (used to serve a download while it is being cached).
func (b *Blobs) Write(r io.Reader, extra ...io.Writer) (tmp, sha string, size int64, err error) {
	f, err := os.CreateTemp(b.dir, "tmp-*")
	if err != nil {
		return "", "", 0, err
	}
	h := sha256.New()
	size, err = io.Copy(io.MultiWriter(append([]io.Writer{f, h}, extra...)...), r)
	if err == nil {
		err = f.Sync() // on disk before the database says the file exists: a power cut must not leave it empty
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", "", 0, err
	}
	return f.Name(), hex.EncodeToString(h.Sum(nil)), size, nil
}

// Create opens a temp file in the store for a download that is written (and served) while it grows; finish it with storeTemp.
func (b *Blobs) Create() (*os.File, error) { return os.CreateTemp(b.dir, "tmp-*") }

// Has reports whether the content file exists with the expected size.
func (b *Blobs) Has(sha string, size int64) bool {
	st, err := os.Stat(b.path(sha))
	return err == nil && st.Size() == size
}

// Commit moves a finished temp file to its place. Content already stored is kept, unless its size is
// wrong: then the new copy repairs it.
func (b *Blobs) Commit(tmp, sha string, size int64) error {
	if b.Has(sha, size) {
		return os.Remove(tmp)
	}
	dst := b.path(sha)
	dir, parent := filepath.Dir(dst), filepath.Dir(filepath.Dir(dst))
	_, serr := os.Stat(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	// the name must survive a power cut as well, before the database refers to it
	if err := syncDir(dir); err != nil || serr == nil {
		return err
	}
	if err := syncDir(parent); err != nil {
		return err
	}
	return syncDir(b.dir)
}

// SetAside takes a damaged content file out of use without destroying it; the next upload or download of the
// same content stores a good copy.
func (b *Blobs) SetAside(sha string) error { return os.Rename(b.path(sha), b.path(sha)+damagedExt) }

const damagedExt = ".damaged"

func (b *Blobs) Discard(tmp string)                { os.Remove(tmp) }
func (b *Blobs) Open(sha string) (*os.File, error) { return os.Open(b.path(sha)) }
func (b *Blobs) Delete(sha string)                 { os.Remove(b.path(sha)) }
