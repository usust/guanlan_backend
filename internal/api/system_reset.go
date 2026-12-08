package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gin-gonic/gin"
	"guanlan/internal/auth"
)

func (s *Server) resetSystem(c *gin.Context) {
	var input struct {
		Confirmation string   `json:"confirmation"`
		Groups       []string `json:"groups"`
	}
	if c.ShouldBindJSON(&input) != nil || input.Confirmation != "重置系统" {
		fail(c, 400, "RESET_CONFIRMATION_REQUIRED", "请输入“重置系统”确认永久删除")
		return
	}
	selected := map[string]bool{}
	allowed := map[string]bool{"question": true, "competition": true, "staged_packages": true, "results": true, "users": true, "runtime": true, "branding": true, "logs": true, "backups": true}
	for _, group := range input.Groups {
		if !allowed[group] {
			fail(c, 400, "INVALID_RESET_GROUP", "无效的重置数据分组")
			return
		}
		selected[group] = true
	}
	if len(selected) == 0 {
		fail(c, 400, "RESET_GROUP_REQUIRED", "请至少选择一组需要删除的数据")
		return
	}
	// Dependencies must be explicitly selected and shown before confirmation.
	if selected["users"] && (!selected["results"] || !selected["runtime"]) {
		fail(c, 400, "RESET_DEPENDENCY_REQUIRED", "删除其他用户时，须同时选择提交成绩和运行环境")
		return
	}

	// Finish cleanup even if the browser disconnects.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// Background package validation outlives its HTTP request.
	select {
	case s.packageSlots <- struct{}{}:
		defer func() { <-s.packageSlots }()
	default:
		fail(c, 409, "RESET_BUSY", "环境包正在校验，请等待完成后再重置")
		return
	}
	kind := ""
	switch {
	case selected["question"] && selected["competition"]:
		kind = "both"
	case selected["question"]:
		kind = "question"
	case selected["competition"]:
		kind = "competition"
	}
	cleanFiles := kind != "" || selected["staged_packages"]
	if cleanFiles {
		if err := s.finishInstanceFileCleanup(); err != nil {
			fail(c, 500, "INSTANCE_CLEANUP_BLOCKED", "请检查存储权限后重试文件清理")
			return
		}
	}
	actor := c.MustGet("user").(auth.User).ID
	clear := func() error {
		var dirs []string
		if selected["runtime"] {
			dirs = append(dirs, "instances/runtime")
		}
		if selected["logs"] {
			dirs = append(dirs, "logs")
		}
		if selected["backups"] {
			dirs = append(dirs, "backups")
		}
		// Validate every parent before any deletion; never follow managed symlinks.
		for _, dir := range dirs {
			for p := filepath.Join(s.root.Path, dir); p != s.root.Path; p = filepath.Dir(p) {
				info, err := os.Lstat(p)
				if err != nil {
					return err
				}
				if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("invalid reset directory: %s", p)
				}
			}
		}
		tx, err := s.auth.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if kind != "" {
			if _, err = deleteInstanceRecords(ctx, tx, kind, nil); err != nil {
				return err
			}
		}
		var queries []string
		if selected["staged_packages"] {
			const unbound = `SELECT package_path FROM staged_packages EXCEPT SELECT package_path FROM challenges`
			queries = append(queries, `INSERT OR IGNORE INTO instance_file_cleanup(kind,name) SELECT 'package',package_path FROM (`+unbound+`)`,
				`DELETE FROM package_uploads WHERE state='done' AND id || '.tar' IN (`+unbound+`)`,
				`DELETE FROM staged_packages WHERE package_path IN (`+unbound+`)`)
		}
		if selected["results"] {
			queries = append(queries, "DELETE FROM solves", "DELETE FROM submissions")
		}
		if selected["runtime"] {
			queries = append(queries, "DELETE FROM runtime_bindings", "DELETE FROM runtime_instances", "DELETE FROM runtime_verifications")
		}
		if selected["logs"] {
			queries = append(queries, "DELETE FROM audit_logs")
		}
		if selected["users"] {
			queries = append(queries, "DELETE FROM sessions")
		}
		for _, query := range queries {
			if _, err = tx.ExecContext(ctx, query); err != nil {
				return err
			}
		}
		if selected["users"] {
			// Retained audit history no longer identifies deleted users.
			if _, err = tx.ExecContext(ctx, "UPDATE audit_logs SET actor_id=NULL WHERE actor_id<>?", actor); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "DELETE FROM users WHERE id<>?", actor); err != nil {
				return err
			}
		}

		for _, dir := range dirs {
			entries, err := os.ReadDir(filepath.Join(s.root.Path, dir))
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if err = os.RemoveAll(filepath.Join(s.root.Path, dir, entry.Name())); err != nil {
					return err
				}
			}
		}
		if selected["branding"] {
			if err = os.Remove(filepath.Join(s.root.Path, "config", "platform.json")); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return tx.Commit()
	}
	var err error
	if selected["runtime"] && s.runtime != nil {
		err = s.runtime.Reset(ctx, clear)
	} else if kind != "" {
		err = s.resetInstanceRuntime(ctx, kind, nil, clear)
	} else {
		err = clear()
	}
	if err != nil {
		fail(c, 500, "RESET_FAILED", "重置未完成，部分文件或运行环境可能已清理，请重试；若仍失败请检查服务器日志及存储权限")
		return
	}
	if selected["users"] {
		s.cookie(c, "", -1)
	}
	if cleanFiles {
		if err := s.finishInstanceFileCleanup(); err != nil {
			fail(c, 500, "INSTANCE_FILE_CLEANUP_PENDING", "所选记录已删除，部分文件仍待清理。请检查存储权限后重试。")
			return
		}
	}
	ok(c, 200, gin.H{"reset": true, "logged_out": selected["users"]})
}
