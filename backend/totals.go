package main

import (
	"database/sql"
	"fmt"
	"log"
	"strings"
)

// Running totals. Counting artifacts means reading them, which takes seconds once a repository holds
// hundreds of thousands. Three small tables hold the answers instead, kept exact by triggers on the assets
// table, so they are part of the same transaction as the change itself:
//
//	repo_totals  files, bytes and downloads per repository; the row with repo '' counts the distinct
//	             content files on disk and their bytes
//	components   the same per package, with its latest change
//	folders      files and bytes directly inside each folder, which Browse adds up per subfolder

// dirOf is the SQL for the folder part of a path, with its trailing slash ("" at the root). It must be
// spelled exactly like this in queries for SQLite to use the assets_dir index.
func dirOf(col string) string { return "rtrim(" + col + ", replace(" + col + ",'/',''))" }

const totalsTables = `
CREATE TABLE IF NOT EXISTS repo_totals (
	repo TEXT PRIMARY KEY, assets INTEGER NOT NULL, size INTEGER NOT NULL, downloads INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS components (
	repo TEXT NOT NULL, name TEXT NOT NULL, assets INTEGER NOT NULL, size INTEGER NOT NULL, downloads INTEGER NOT NULL,
	updated_at INTEGER NOT NULL, PRIMARY KEY (repo, name)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS folders (
	repo TEXT NOT NULL, dir TEXT NOT NULL, assets INTEGER NOT NULL, size INTEGER NOT NULL, PRIMARY KEY (repo, dir)) WITHOUT ROWID;
`

const totalsFill = `
DELETE FROM repo_totals; DELETE FROM components; DELETE FROM folders;
INSERT INTO repo_totals SELECT repo, COUNT(*), SUM(size), SUM(downloads) FROM assets GROUP BY repo;
INSERT INTO repo_totals SELECT '', COUNT(*), COALESCE(SUM(size),0), 0 FROM (SELECT MAX(size) AS size FROM assets GROUP BY blob);
INSERT INTO components SELECT repo, component, COUNT(*), SUM(size), SUM(downloads), MAX(updated_at) FROM assets
	WHERE component!='' AND uploader!='system' GROUP BY repo, component;
INSERT INTO folders SELECT repo, rtrim(path, replace(path,'/','')) AS dir, COUNT(*), SUM(size) FROM assets GROUP BY repo, dir;
`

// totalsTriggers builds the triggers from the statements that count one row in and out.
func totalsTriggers() string {
	in := `
	INSERT INTO repo_totals VALUES(new.repo, 1, new.size, new.downloads)
		ON CONFLICT(repo) DO UPDATE SET assets=assets+1, size=size+excluded.size, downloads=downloads+excluded.downloads;
	INSERT INTO folders VALUES(new.repo, ` + dirOf("new.path") + `, 1, new.size)
		ON CONFLICT(repo, dir) DO UPDATE SET assets=assets+1, size=size+excluded.size;
	INSERT INTO components SELECT new.repo, new.component, 1, new.size, new.downloads, new.updated_at WHERE new.component!='' AND new.uploader!='system'
		ON CONFLICT(repo, name) DO UPDATE SET assets=assets+1, size=size+excluded.size, downloads=downloads+excluded.downloads,
			updated_at=MAX(updated_at, excluded.updated_at);`
	out := `
	UPDATE repo_totals SET assets=assets-1, size=size-old.size, downloads=downloads-old.downloads WHERE repo=old.repo;
	DELETE FROM repo_totals WHERE repo=old.repo AND repo!='' AND assets<=0;
	UPDATE folders SET assets=assets-1, size=size-old.size WHERE repo=old.repo AND dir=` + dirOf("old.path") + `;
	DELETE FROM folders WHERE repo=old.repo AND dir=` + dirOf("old.path") + ` AND assets<=0;
	UPDATE components SET assets=assets-1, size=size-old.size, downloads=downloads-old.downloads
		WHERE repo=old.repo AND name=old.component AND old.uploader!='system';
	DELETE FROM components WHERE repo=old.repo AND name=old.component AND assets<=0;`
	// content counts once however many artifacts share it
	contentIn := `
	INSERT INTO repo_totals SELECT '', 1, new.size, 0 WHERE %s NOT EXISTS (SELECT 1 FROM assets WHERE blob=new.blob AND id!=new.id)
		ON CONFLICT(repo) DO UPDATE SET assets=assets+1, size=size+excluded.size;`
	contentOut := `
	UPDATE repo_totals SET assets=assets-1, size=size-old.size WHERE repo='' AND %s NOT EXISTS (SELECT 1 FROM assets WHERE blob=old.blob);`
	return `
DROP TRIGGER IF EXISTS assets_totals_insert; DROP TRIGGER IF EXISTS assets_totals_delete;
DROP TRIGGER IF EXISTS assets_totals_update; DROP TRIGGER IF EXISTS assets_totals_downloads;
CREATE TRIGGER assets_totals_insert AFTER INSERT ON assets BEGIN` + in + fmt.Sprintf(contentIn, "") + `
END;
CREATE TRIGGER assets_totals_delete AFTER DELETE ON assets BEGIN` + out + fmt.Sprintf(contentOut, "") + `
END;
CREATE TRIGGER assets_totals_update AFTER UPDATE OF repo, path, blob, size, component, uploader ON assets BEGIN` +
		out + strings.ReplaceAll(in, "new.downloads", "old.downloads") + fmt.Sprintf(contentOut, "old.blob!=new.blob AND") + fmt.Sprintf(contentIn, "old.blob!=new.blob AND") + `
END;
CREATE TRIGGER assets_totals_downloads AFTER UPDATE OF downloads ON assets WHEN old.downloads!=new.downloads BEGIN
	UPDATE repo_totals SET downloads=downloads+new.downloads-old.downloads WHERE repo=new.repo;
	UPDATE components SET downloads=downloads+new.downloads-old.downloads WHERE repo=new.repo AND name=new.component AND new.uploader!='system';
END;
`
}

// announceUpgrade says why the first start with this version takes longer on a large database.
func announceUpgrade(db *sql.DB) {
	var done, n int
	db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='assets_totals_downloads'`).Scan(&done)
	db.QueryRow(`SELECT COUNT(*) FROM assets`).Scan(&n)
	if done == 0 && n > 50000 {
		log.Printf("upgrading the database for %d artifacts (once; about 15 seconds per million)", n)
	}
}

// ensureTotals creates and fills the running totals on the first start with this version.
func ensureTotals(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name='assets_totals_downloads'`).Scan(&n); err != nil || n > 0 {
		return err
	}
	return inTx(db, totalsTables+totalsTriggers()+totalsFill)
}

// recountTotals rebuilds the totals from the assets table; the weekly database optimization does it as a safety net.
func (a *App) recountTotals() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return inTx(a.db, totalsFill)
}

func inTx(db *sql.DB, statements string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(statements); err != nil {
		return err
	}
	return tx.Commit()
}
