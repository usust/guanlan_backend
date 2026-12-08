package catalogfiles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var catalogOrder = []string{"question-attributes", "question-resources", "activity-archives"}

// Store keeps the relational tables used by the editors in sync with their YAML files.
// File metadata avoids decoding large, unchanged resource catalogs on page reads.
type Store struct {
	db    *sql.DB
	dir   string
	mu    sync.Mutex
	files map[string]os.FileInfo
}

func NewStore(db *sql.DB, dir string) *Store { return &Store{db: db, dir: dir} }

func (s *Store) Refresh(ctx context.Context) error { return s.sync(ctx, false) }
func (s *Store) Flush(ctx context.Context) error   { return s.sync(ctx, true) }

func (s *Store) sync(ctx context.Context, flush bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	files, changed, err := s.inspect()
	if err != nil {
		return err
	}
	if !flush && len(changed) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "PRAGMA defer_foreign_keys=ON"); err != nil {
		return err
	}
	// Installations predating YAML catalogs get a one-time export of their saved data.
	var firstCatalogs bool
	if s.files == nil {
		if err = tx.QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM sqlite_master WHERE name='catalog_yaml_dirty')").Scan(&firstCatalogs); err != nil {
			return err
		}
		if err = initialize(ctx, tx); err != nil {
			return err
		}
	}
	applied := map[string]bool{}
	for _, kind := range changed {
		applied[kind], err = s.loadFile(ctx, tx, kind, files[kind] != nil, firstCatalogs)
		if err != nil {
			return fmt.Errorf("%s.yaml: %w", kind, err)
		}
	}
	for _, kind := range catalogOrder {
		if applied[kind] || (kind == "question-resources" && applied["question-attributes"]) {
			if err = validateCatalog(ctx, tx, kind); err != nil {
				return fmt.Errorf("%s.yaml: %w", kind, err)
			}
		}
	}
	if len(changed) != 0 {
		if err = checkReferences(ctx, tx); err != nil {
			return err
		}
	}
	for _, kind := range catalogOrder {
		var dirty bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM catalog_yaml_dirty WHERE kind=?)", kind).Scan(&dirty); err != nil {
			return err
		}
		if !dirty {
			continue
		}
		data, err := encode(ctx, tx, kind)
		if err != nil {
			return err
		}
		info, err := writeFile(s.dir, kind, data)
		if err != nil {
			return err
		}
		files[kind] = info
		if err = synced(ctx, tx, kind, fmt.Sprintf("%x", sha256.Sum256(data))); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.files = files
	return nil
}

func (s *Store) inspect() (map[string]os.FileInfo, []string, error) {
	files := make(map[string]os.FileInfo)
	var changed []string
	for _, kind := range catalogOrder {
		path := filepath.Join(s.dir, kind+".yaml")
		info, err := os.Lstat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		if info != nil && !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("%s 须为普通文件", path)
		}
		files[kind] = info
		if old := s.files[kind]; old != nil && info != nil && os.SameFile(old, info) && old.Size() == info.Size() && old.ModTime().Equal(info.ModTime()) {
			continue
		}
		changed = append(changed, kind)
	}
	return files, changed, nil
}

// The persisted digest distinguishes an external edit from our own last write,
// including when a database change was committed just before a restart.
func (s *Store) loadFile(ctx context.Context, tx *sql.Tx, kind string, exists, firstCatalogs bool) (bool, error) {
	var dirty bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM catalog_yaml_dirty WHERE kind=?)", kind).Scan(&dirty); err != nil {
		return false, err
	}
	if !exists {
		if !firstCatalogs && !dirty {
			doc := document{Kind: kind, Data: map[string][]map[string]any{}}
			for _, section := range catalogs[kind] {
				doc.Data[section.table] = []map[string]any{}
			}
			if err := replace(ctx, tx, doc); err != nil {
				return false, err
			}
		}
		_, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO catalog_yaml_dirty VALUES(?)", kind)
		return !firstCatalogs && !dirty, err
	}
	data, err := os.ReadFile(filepath.Join(s.dir, kind+".yaml"))
	if err != nil {
		return false, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	var saved string
	err = tx.QueryRowContext(ctx, "SELECT digest FROM catalog_yaml_state WHERE kind=?", kind).Scan(&saved)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if digest == saved {
		return false, nil
	}
	if saved == "" || dirty {
		// Old installations already have YAML mirrors but no recorded digests.
		current, err := encode(ctx, tx, kind)
		if err != nil {
			return false, err
		}
		if bytes.Equal(current, data) {
			return false, synced(ctx, tx, kind, digest)
		}
		if saved != "" && dirty {
			return false, invalid("文件和待同步的页面修改存在冲突，请恢复修改前的文件后重试")
		}
	}
	doc, err := decode(kind, bytes.NewReader(data))
	if err != nil {
		return false, err
	}
	if err = replace(ctx, tx, doc); err != nil {
		return false, err
	}
	return true, synced(ctx, tx, kind, digest)
}

func initialize(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS catalog_yaml_dirty(kind TEXT PRIMARY KEY);
		CREATE TABLE IF NOT EXISTS catalog_yaml_state(kind TEXT PRIMARY KEY,digest TEXT NOT NULL)`); err != nil {
		return err
	}
	for kind, sections := range catalogs {
		for _, section := range sections {
			for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
				q := fmt.Sprintf("CREATE TRIGGER IF NOT EXISTS yaml_%s_%s AFTER %s ON %s BEGIN INSERT INTO catalog_yaml_dirty(kind) VALUES('%s') ON CONFLICT DO NOTHING; END", section.table, op, op, section.table, kind)
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func synced(ctx context.Context, tx *sql.Tx, kind, digest string) error {
	if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO catalog_yaml_state(kind,digest) VALUES(?,?)", kind, digest); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM catalog_yaml_dirty WHERE kind=?", kind)
	return err
}

func writeFile(dir, kind string, data []byte) (os.FileInfo, error) {
	f, err := os.CreateTemp(dir, ".catalog-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	info, statErr := f.Stat()
	closeErr := f.Close()
	if err != nil {
		return nil, err
	}
	if statErr != nil {
		return nil, statErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return info, os.Rename(f.Name(), filepath.Join(dir, kind+".yaml"))
}
