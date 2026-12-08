package api

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"guanlan/internal/auth"
	"guanlan/internal/database"
)

func (s *Server) resetInstances(c *gin.Context) {
	var input struct {
		Confirmation string `json:"confirmation"`
		Kind         string `json:"kind"`
	}
	if !bindCompetition(c, &input) {
		return
	}
	if input.Confirmation != "重置系统" || (input.Kind != "question" && input.Kind != "competition") {
		fail(c, 400, "INVALID_RESET_SELECTION", "请指定要清空的实例类别并输入“重置系统”确认")
		return
	}
	s.removeInstances(c, input.Kind, nil)
}

func (s *Server) removeInstances(c *gin.Context, kind string, setID *string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// HTTP writers are excluded by resetMu. A background package validator may still be running.
	select {
	case s.packageSlots <- struct{}{}:
		defer func() { <-s.packageSlots }()
	default:
		fail(c, 409, "RESET_BUSY", "环境包正在校验，请等待完成后再重试")
		return
	}
	if err := s.finishInstanceFileCleanup(); err != nil {
		fail(c, 500, "INSTANCE_CLEANUP_BLOCKED", "上次删除的文件仍待清理，请检查存储权限后重试")
		return
	}
	var deleted int64
	err := s.resetInstanceRuntime(ctx, kind, setID, func() error {
		tx, err := s.auth.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		deleted, err = deleteInstanceRecords(ctx, tx, kind, setID)
		if err != nil {
			return err
		}
		if setID != nil {
			if deleted != 1 {
				return fmt.Errorf("expected to delete one activity, deleted %d", deleted)
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO audit_logs VALUES(?,?,?,?,?)", auth.RandomToken(), actor(c), "set.delete", *setID, time.Now().UnixMilli()); err != nil {
				return err
			}
		}
		return tx.Commit()
	})
	if err != nil {
		fail(c, 500, "INSTANCE_RESET_FAILED", "实例删除未完成，请检查运行环境后重试")
		return
	}
	if err = s.finishInstanceFileCleanup(); err != nil {
		fail(c, 500, "INSTANCE_FILE_CLEANUP_PENDING", "实例记录已删除，文件清理待完成。请检查存储权限后重启服务以继续清理")
		return
	}
	if setID != nil {
		ok(c, 200, gin.H{"deleted": true})
		return
	}
	ok(c, 200, gin.H{"deleted": deleted})
}

func (s *Server) resetInstanceRuntime(ctx context.Context, kind string, setID *string, clear func() error) error {
	if s.runtime != nil {
		return s.runtime.ResetInstanceKind(ctx, kind, setID, clear)
	}
	var count int
	if err := s.auth.DB.QueryRowContext(ctx, `SELECT count(*) FROM (`+database.ResetRuntimeIDs+`)`, kind, setID).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return fmt.Errorf("运行环境管理器不可用")
	}
	return clear()
}

func deleteInstanceRecords(ctx context.Context, tx *sql.Tx, kind string, setID *string) (int64, error) {
	for _, q := range []string{
		`WITH refs(removed,name) AS (
    SELECT q.id IN (` + database.ResetQuestionIDs + `),a.value ->> 'file_id' FROM challenges q,json_each(q.attachments_json) a
    UNION ALL SELECT q.id IN (` + database.ResetQuestionIDs + `),a.value ->> 'file_id' FROM subtask_resources r JOIN subtasks t ON t.id=r.subtask_id JOIN challenges q ON q.id=t.challenge_id,json_each(r.attachments_json) a
    UNION ALL SELECT set_id IN (` + database.ResetSetIDs + `),archive_file FROM question_instance_origins
  ) INSERT OR IGNORE INTO instance_file_cleanup SELECT 'attachment',name FROM (
   SELECT name FROM refs WHERE removed AND coalesce(name,'')!=''
   EXCEPT SELECT name FROM refs WHERE NOT removed)`,
		`INSERT OR IGNORE INTO instance_file_cleanup SELECT 'package',package_path FROM (
   SELECT package_path FROM challenges WHERE id IN (` + database.ResetQuestionIDs + `) AND package_path!=''
   EXCEPT SELECT package_path FROM challenges WHERE id NOT IN (` + database.ResetQuestionIDs + `)
   EXCEPT SELECT package_path FROM staged_packages)`,
		`DELETE FROM solves WHERE subtask_id IN (` + database.ResetSubtaskIDs + `)`,
		`DELETE FROM submissions WHERE subtask_id IN (` + database.ResetSubtaskIDs + `)`,
		`DELETE FROM runtime_bindings WHERE target_id IN (` + database.ResetQuestionIDs + ` UNION ALL ` + database.ResetSubtaskIDs + `)`,
		`UPDATE challenge_sets SET version=version+1 WHERE ?1='question' AND id IN (
 SELECT set_id FROM challenges WHERE source_id IN (` + database.ResetOwnedQuestions + `))`,
		`DELETE FROM challenges WHERE ?1='question' AND source_id IN (` + database.ResetOwnedQuestions + `)`,
	} {
		if _, err := tx.ExecContext(ctx, q, kind, setID); err != nil {
			return 0, err
		}
	}
	// Forget completed upload sessions together with their last reference so that a
	// resumed upload cannot hand out a file ID whose backing file has been removed.
	// Jobs from older resets are drained before starting a new reset.
	if _, err := tx.ExecContext(ctx, `DELETE FROM attachment_uploads WHERE id IN (SELECT name FROM instance_file_cleanup WHERE kind='attachment')`); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM package_uploads WHERE state='done' AND id || '.tar' IN (SELECT name FROM instance_file_cleanup WHERE kind='package')`); err != nil {
		return 0, err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM challenge_sets WHERE id IN (`+database.ResetSetIDs+`)`, kind, setID)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// Called during startup and under the exclusive reset lock. The transaction records
// pending files before unlinking, so a crash can resume at the next startup.
func (s *Server) finishInstanceFileCleanup() error {
	rows, err := s.auth.DB.Query(`SELECT kind,name FROM instance_file_cleanup`)
	if err != nil {
		return err
	}
	type file struct{ kind, name string }
	var files []file
	for rows.Next() {
		var f file
		if err = rows.Scan(&f.kind, &f.name); err != nil {
			rows.Close()
			return err
		}
		files = append(files, f)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, f := range files {
		dir, token := "attachments", f.name
		query := `SELECT EXISTS(SELECT 1 FROM attachment_uploads WHERE id=?)`
		if f.kind == "package" {
			dir = "packages"
			token = strings.TrimSuffix(f.name, ".tar")
			if token == f.name {
				return fmt.Errorf("invalid package filename")
			}
			query = `SELECT EXISTS(SELECT 1 FROM challenges WHERE package_path=?1 UNION ALL SELECT 1 FROM staged_packages WHERE package_path=?1)`
		}
		if _, err := hex.DecodeString(token); err != nil || len(token) != 64 {
			return fmt.Errorf("invalid generated filename")
		}
		var reused bool
		if err = s.auth.DB.QueryRow(query, f.name).Scan(&reused); err != nil {
			return err
		}
		if !reused {
			parent := filepath.Join(s.root.Path, "uploads", dir)
			for p := parent; p != s.root.Path; p = filepath.Dir(p) {
				info, err := os.Lstat(p)
				if err != nil {
					return err
				}
				if !info.IsDir() {
					return fmt.Errorf("invalid upload directory: %s", p)
				}
			}
			if err = os.Remove(filepath.Join(parent, f.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if _, err = s.auth.DB.Exec(`DELETE FROM instance_file_cleanup WHERE kind=? AND name=?`, f.kind, f.name); err != nil {
			return err
		}
	}
	return nil
}
