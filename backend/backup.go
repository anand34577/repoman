package main

import (
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Everything that keeps the data directory in one piece: one server at a time, no start with a lost
// database, a copy of the database before an upgrade, and backups while the server runs.

const dbName = "repoman.db"

// lockDataDir keeps a second server away from a data directory: each would delete content files the other
// is just storing. The lock disappears with the process, so a crash leaves nothing to clean up.
func lockDataDir(dir string) (release func(), err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "repoman.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	ok, err := tryLock(f)
	if err != nil { // a file system without locks
		log.Printf("cannot lock the data directory, make sure only one server uses it: %v", err)
	} else if !ok {
		f.Close()
		return nil, errors.New("another RepoMan server is already using it; stop that one first, or choose another data directory")
	}
	return func() { f.Close() }, nil
}

// checkDatabasePresent refuses to create an empty database next to stored content: the volume with the
// database is not mounted, or only part of a backup was restored.
func checkDatabasePresent(dir string) error {
	if st, err := os.Stat(filepath.Join(dir, dbName)); err == nil && st.Size() > 0 {
		return nil
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	blobs := filepath.Join(dir, "blobs")
	err := filepath.WalkDir(blobs, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && shaName.MatchString(d.Name()) {
			return fs.ErrExist
		}
		return nil
	})
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s is missing or empty, but %s holds artifact files. Restore the database from a backup (see backups/ in the data directory), "+
			"or move the blobs directory away to start with an empty server", dbName, blobs)
	}
	return nil
}

var backupDirName = regexp.MustCompile(`^\d{8}-\d{6}-v`)

const keepBackups = 3

// backupBeforeUpgrade copies the database to backups/<time>-v<old version>/ when another version wrote it last,
// because this version may change its layout. The Linux and macOS installers have done so already.
func backupBeforeUpgrade(dir string) error {
	file, all := filepath.Join(dir, dbName), filepath.Join(dir, "backups")
	st, err := os.Stat(file)
	if version == "dev" || err != nil || st.Size() == 0 {
		return nil
	}
	if made, err := os.Stat(filepath.Join(all, "latest")); err == nil && time.Since(made.ModTime()) < 15*time.Minute {
		return nil
	}
	db, err := openExisting(file)
	if err != nil {
		return err
	}
	defer db.Close()
	old := "unknown"
	if db.QueryRow(`SELECT json_extract(value, '$') FROM settings WHERE key='version'`).Scan(&old) != nil {
		db.QueryRow(`SELECT detail FROM events WHERE action='system.start' ORDER BY id DESC LIMIT 1`).Scan(&old)
	}
	if old == version {
		return nil
	}
	if free, err := diskFree(dir); err == nil && free < st.Size()+st.Size()/4 {
		return fmt.Errorf("not enough free space (%s needed)", humanBytes(st.Size()+st.Size()/4))
	}
	to := filepath.Join(all, time.Now().Format("20060102-150405")+"-v"+regexp.MustCompile(`[^\w.-]`).ReplaceAllString(old, "_"))
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	if err := copyDatabase(db, filepath.Join(to, dbName)); err != nil {
		os.RemoveAll(to)
		return err
	}
	log.Printf("upgrading from %s to %s; the database was copied to %s", old, version, to)
	entries, _ := os.ReadDir(all) // sorted by name, so by time
	entries = slices.DeleteFunc(entries, func(e fs.DirEntry) bool { return !e.IsDir() || !backupDirName.MatchString(e.Name()) })
	for _, e := range entries[:max(0, len(entries)-keepBackups)] {
		os.RemoveAll(filepath.Join(all, e.Name()))
	}
	return nil
}

// openExisting opens a database as it is, without upgrading it.
func openExisting(file string) (*sql.DB, error) {
	if _, err := os.Stat(file); err != nil {
		return nil, err
	}
	return sql.Open("sqlite", "file:"+filepath.ToSlash(file)+"?mode=rw&_pragma=busy_timeout(10000)")
}

// copyDatabase writes a consistent copy of a database that may be in use, and checks it.
func copyDatabase(db *sql.DB, to string) error {
	if _, err := db.Exec(`VACUUM INTO ?`, to); err != nil {
		return err
	}
	f, err := os.OpenFile(to, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	os.Chmod(to, 0o600)
	cp, err := openExisting(to)
	if err != nil {
		return err
	}
	defer cp.Close()
	return checkDatabase(cp)
}

func checkDatabase(db *sql.DB) error {
	var res string
	if err := db.QueryRow(`PRAGMA quick_check(1)`).Scan(&res); err != nil {
		return fmt.Errorf("checking the database: %w", err)
	}
	if res != "ok" {
		return fmt.Errorf("the database is damaged, restore it from a backup: %s", res)
	}
	return nil
}

// cmdBackup copies database and content files to another directory, also while the server runs. Repeating it
// with the same directory copies only what is new.
func cmdBackup(args []string) error {
	cfg, rest, err := loadConfig("backup", args, func(*flag.FlagSet) {})
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return errors.New("name the directory to back up to, for example: repoman backup /backup/repoman")
	}
	src, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return err
	}
	dst, err := filepath.Abs(rest[0])
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(src, dst); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("choose a directory outside the data directory, best on another disk")
	}
	if _, err := os.Stat(filepath.Join(src, dbName)); err != nil {
		return fmt.Errorf("no RepoMan database in %s (set --data-dir or RM_DATA_DIR to the server's data directory)", src)
	}
	return backupTo(src, dst)
}

func backupTo(src, dst string) error {
	if err := os.MkdirAll(filepath.Join(dst, "blobs"), 0o700); err != nil {
		return err
	}
	unlock, err := lockDataDir(dst) // a server started on the backup, or a second backup to the same place
	if err != nil {
		return fmt.Errorf("%s: %w", dst, err)
	}
	defer unlock()
	live, err := openExisting(filepath.Join(src, dbName))
	if err != nil {
		return err
	}
	defer live.Close()
	// Database first: everything it refers to is on disk already. It replaces the one of the last backup only
	// at the end, so an interrupted run leaves that backup usable.
	fresh := filepath.Join(dst, dbName+".new")
	os.Remove(fresh)
	if err := copyDatabase(live, fresh); err != nil {
		return fmt.Errorf("copying the database: %w", err)
	}
	from, to := &Blobs{dir: filepath.Join(src, "blobs")}, &Blobs{dir: filepath.Join(dst, "blobs")}
	copied, kept, deleted, bytes, bad, err := copyContent(live, fresh, from, to)
	if err != nil {
		return fmt.Errorf("copying artifact files: %w (the previous backup in %s is unchanged; run the command again to continue)", err, dst)
	}
	for _, ext := range []string{"-wal", "-shm"} { // of a server that ran on this backup: they do not fit the new file
		os.Remove(filepath.Join(dst, dbName+ext))
		os.Remove(fresh + ext)
	}
	if err := os.Rename(fresh, filepath.Join(dst, dbName)); err != nil {
		return err
	}
	if err := syncDir(dst); err != nil {
		return err
	}
	fmt.Printf("Backup complete in %s: %d new files (%s), %d already there.\n", dst, copied, humanBytes(bytes), kept)
	if deleted > 0 {
		fmt.Printf("%d files were deleted on the server while the backup ran and are not in it.\n", deleted)
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d files are missing or damaged on the server and are not in the backup: %s. Run the task \"Verify blob store\"",
			len(bad), strings.Join(bad[:min(5, len(bad))], ", "))
	}
	return nil
}

// copyContent copies every content file the database copy refers to, unless it is there already.
func copyContent(live *sql.DB, dbCopy string, from, to *Blobs) (copied, kept, deleted int, bytes int64, bad []string, err error) {
	db, err := openExisting(dbCopy)
	if err != nil {
		return
	}
	defer db.Close()
	type file struct {
		sha, example string
		size         int64
	}
	for last := ""; ; {
		rows, qerr := db.Query(`SELECT blob, size, MIN(repo || '/' || path) FROM assets WHERE blob>? GROUP BY blob ORDER BY blob LIMIT 1000`, last)
		if err = qerr; err != nil {
			return
		}
		var page []file
		for rows.Next() {
			var f file
			if err = rows.Scan(&f.sha, &f.size, &f.example); err != nil {
				rows.Close()
				return
			}
			page = append(page, f)
		}
		rows.Close()
		if err = rows.Err(); err != nil || len(page) == 0 {
			return
		}
		last = page[len(page)-1].sha
		for _, f := range page {
			if to.Has(f.sha, f.size) {
				kept++
				continue
			}
			r, oerr := from.Open(f.sha)
			if os.IsNotExist(oerr) {
				var used bool
				if err = live.QueryRow(`SELECT EXISTS(SELECT 1 FROM assets WHERE blob=?)`, f.sha).Scan(&used); err != nil {
					return
				}
				if used {
					bad = append(bad, f.example)
				} else {
					deleted++
				}
				continue
			}
			if err = oerr; err != nil {
				return
			}
			tmp, sha, size, werr := to.Write(r)
			r.Close()
			if err = werr; err != nil {
				return
			}
			if sha != f.sha { // never put damaged content under a good name
				to.Discard(tmp)
				bad = append(bad, f.example)
				continue
			}
			if err = to.Commit(tmp, sha, size); err != nil {
				return
			}
			copied, bytes = copied+1, bytes+size
		}
	}
}
