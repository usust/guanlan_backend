package api

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
)

type difficultySettings map[string]string

type difficultyScale struct {
	Settings difficultySettings `json:"settings"`
	Order    []string           `json:"order"`
	Legacy   difficultySettings `json:"legacy,omitempty"`
}

func readDifficultyScale(ctx context.Context, query func(context.Context, string, ...any) (*sql.Rows, error)) (difficultyScale, error) {
	scale := difficultyScale{Settings: difficultySettings{}, Order: []string{}, Legacy: difficultySettings{}}
	rows, err := query(ctx, "SELECT code,name,position FROM difficulty_catalog ORDER BY position,code")
	if err != nil {
		return scale, err
	}
	defer rows.Close()
	for rows.Next() {
		var code, name string
		var position sql.NullInt64
		if err := rows.Scan(&code, &name, &position); err != nil {
			return scale, err
		}
		if !position.Valid {
			scale.Legacy[code] = name
			continue
		}
		scale.Settings[code] = name
		scale.Order = append(scale.Order, code)
	}
	return scale, rows.Err()
}

func (s *Server) difficultySettings(c *gin.Context) {
	scale, err := readDifficultyScale(c.Request.Context(), s.auth.DB.QueryContext)
	if err != nil {
		handleError(c, err)
		return
	}
	if c.Query("ordered") == "1" {
		ok(c, 200, scale)
		return
	}
	ok(c, 200, scale.Settings)
}

func (s *Server) saveDifficultySettings(c *gin.Context) {
	var update struct {
		difficultyScale
		Previous *difficultyScale `json:"previous"`
	}
	ordered := c.Query("ordered") == "1"
	if ordered {
		if c.ShouldBindJSON(&update) != nil || update.Previous == nil {
			fail(c, 400, "INVALID_INPUT", "等级设置无效")
			return
		}
	} else if c.ShouldBindJSON(&update.Settings) != nil {
		fail(c, 400, "INVALID_INPUT", "等级设置无效")
		return
	}
	ctx := c.Request.Context()
	tx, err := s.auth.DB.BeginTx(ctx, nil)
	if err != nil {
		handleError(c, err)
		return
	}
	defer tx.Rollback()
	current, err := readDifficultyScale(ctx, tx.QueryContext)
	if err != nil {
		handleError(c, err)
		return
	}
	if ordered && (!maps.Equal(current.Settings, update.Previous.Settings) || !slices.Equal(current.Order, update.Previous.Order)) {
		fail(c, 409, "DIFFICULTY_CONFLICT", "难度名称已更新，请刷新后重试")
		return
	}
	if len(update.Settings) != len(current.Order) || (ordered && !slices.Equal(update.Order, current.Order)) {
		fail(c, 400, "FIXED_LEVELS", "难度等级固定为 1 至 9 级")
		return
	}
	seen := map[string]bool{}
	for _, code := range current.Order {
		name := strings.TrimSpace(update.Settings[code])
		key := strings.ToLower(name)
		if name == "" || seen[key] || utf8.RuneCountInString(name) > 16 || strings.ContainsAny(name, "\n\r\t") {
			fail(c, 400, "INVALID_INPUT", "难度名称须为 1 至 16 个字符且不能重复")
			return
		}
		seen[key] = true
		update.Settings[code] = name
	}
	// Replace the names atomically, including swaps, without reassigning manifest IDs.
	if _, err = tx.ExecContext(ctx, "DELETE FROM difficulties"); err != nil {
		handleError(c, err)
		return
	}
	for i, code := range current.Order {
		if _, err = tx.ExecContext(ctx, "INSERT INTO difficulties(code,name,position) VALUES(?,?,?)", code, update.Settings[code], i); err != nil {
			handleError(c, err)
			return
		}
	}
	if err = tx.Commit(); err != nil {
		handleError(c, err)
		return
	}
	current.Settings = update.Settings
	if ordered {
		ok(c, 200, current)
		return
	}
	ok(c, 200, current.Settings)
}
