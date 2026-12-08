package competition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"guanlan/internal/auth"
)

var ErrResourceConflict = errors.New("赛题资源版本或状态已变化，请刷新后重试")

type QuestionResourceContent struct {
	Title        string                  `json:"title"`
	VersionLabel string                  `json:"version_label"`
	Description  string                  `json:"description"`
	Location     string                  `json:"location,omitempty"` // Legacy snapshots and clients use a single path.
	Locations    []string                `json:"locations"`
	Category     string                  `json:"category"`
	Difficulty   string                  `json:"difficulty"`
	Config       *QuestionResourceConfig `json:"config,omitempty"`
}

type QuestionResourceInput struct {
	QuestionResourceContent
	Version       int    `json:"version"`
	ChangeNote    string `json:"change_note"`
	UpdateVersion bool   `json:"update_version"`
}

type QuestionResource struct {
	QuestionResourceContent
	Knowledge []string `json:"knowledge_points"`
	ID        string   `json:"id"`
	Number    string   `json:"number"`
	Version   int      `json:"version"`
	Deleted   bool     `json:"deleted"`
	CreatedAt int64    `json:"created_at"`
	UpdatedAt int64    `json:"updated_at"`
}

type QuestionResourceVersion struct {
	VersionLabel string `json:"version_label"`
	Version      int    `json:"version"`
	Action       string `json:"action"`
	ChangeNote   string `json:"change_note"`
	Deleted      bool   `json:"deleted"`
	Actor        string `json:"actor"`
	CreatedAt    int64  `json:"created_at"`
}

const resourceColumns = "number,id,created_at,version,snapshot_json,deleted,updated_at"

type resourceScanner interface {
	Scan(...any) error
}

func resourceNumber(number int64) string { return fmt.Sprintf("Q-%06d", number) }

func scanResource(row resourceScanner) (QuestionResource, error) {
	var x QuestionResource
	var number int64
	var snapshot string
	if err := row.Scan(&number, &x.ID, &x.CreatedAt, &x.Version, &snapshot, &x.Deleted, &x.UpdatedAt); err != nil {
		return x, err
	}
	x.Number = resourceNumber(number)
	if err := x.QuestionResourceContent.readSnapshot(snapshot); err != nil {
		return x, err
	}
	x.Knowledge = x.Config.knowledgeSummary()
	return x, nil
}

func (c *QuestionResourceConfig) knowledgeSummary() []string {
	points := []string{}
	if c == nil {
		return points
	}
	seen := map[string]bool{}
	for _, problem := range c.Problems {
		for _, name := range problem.Knowledge {
			if !seen[name] {
				points = append(points, name)
				seen[name] = true
			}
		}
	}
	return points
}

func (x *QuestionResourceContent) readSnapshot(snapshot string) error {
	if err := json.Unmarshal([]byte(snapshot), x); err != nil {
		return err
	}
	if x.Locations == nil && x.Location != "" {
		x.Locations = []string{x.Location}
	}
	if len(x.Locations) != 0 {
		x.Location = x.Locations[0]
	}
	return nil
}

func (s *Service) QuestionResources(ctx context.Context) ([]QuestionResource, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT "+resourceColumns+" FROM current_question_resources ORDER BY number DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []QuestionResource{}
	for rows.Next() {
		x, err := scanResource(rows)
		if err != nil {
			return nil, err
		}
		if x.Config != nil {
			x.Config = &QuestionResourceConfig{Tags: x.Config.Tags}
		}
		items = append(items, x)
	}
	return items, rows.Err()
}

func (s *Service) QuestionResourceDetails(ctx context.Context, id string) (QuestionResource, []QuestionResourceVersion, []ActivityResourceUsage, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return QuestionResource{}, nil, nil, err
	}
	defer tx.Rollback()
	x, err := scanResource(tx.QueryRowContext(ctx, "SELECT "+resourceColumns+" FROM current_question_resources WHERE id=?", id))
	if err != nil {
		return x, nil, nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT v.version,v.action,v.change_note,
	 COALESCE(json_extract(v.snapshot_json,'$.version_label'),''),v.deleted,
	 COALESCE(u.username,''),v.created_at FROM question_resource_versions v LEFT JOIN users u ON u.id=v.actor_id
	 WHERE v.resource_id=? AND v.listed=1 ORDER BY v.version DESC`, id)
	if err != nil {
		return x, nil, nil, err
	}
	defer rows.Close()
	versions := []QuestionResourceVersion{}
	for rows.Next() {
		var v QuestionResourceVersion
		if err = rows.Scan(&v.Version, &v.Action, &v.ChangeNote, &v.VersionLabel, &v.Deleted, &v.Actor, &v.CreatedAt); err != nil {
			return x, nil, nil, err
		}
		versions = append(versions, v)
	}
	if err = rows.Err(); err != nil {
		return x, nil, nil, err
	}
	usage, err := activityResourceUsage(ctx, tx, id)
	return x, versions, usage, err
}

func (x *QuestionResourceContent) normalize() error {
	x.Title = strings.TrimSpace(x.Title)
	x.VersionLabel = strings.TrimSpace(x.VersionLabel)
	x.Description = strings.TrimSpace(x.Description)
	x.Category = strings.TrimSpace(x.Category)
	x.Difficulty = strings.TrimSpace(x.Difficulty)
	if x.Title == "" || utf8.RuneCountInString(x.Title) > 200 || len(x.Description) > 24000 {
		return invalid("请填写题名，题名最多 200 字，说明最多 24000 字节")
	}
	if utf8.RuneCountInString(x.VersionLabel) > 120 || strings.ContainsAny(x.VersionLabel, "\r\n\t") {
		return invalid("版本最多 120 个字符，请填写单行文本")
	}
	if x.Locations == nil {
		x.Locations = []string{x.Location}
	}
	if len(x.Locations) > 20 {
		return invalid("每道题最多登记 20 个资料存放位置")
	}
	locations := make([]string, 0, len(x.Locations))
	seenLocations := map[string]bool{}
	for _, location := range x.Locations {
		location = strings.TrimSpace(location)
		if len(location) > 4096 {
			return invalid("每个资料存放位置最多 4096 字节")
		}
		if location != "" && !seenLocations[location] {
			locations = append(locations, location)
			seenLocations[location] = true
		}
	}
	x.Locations, x.Location = locations, ""
	if len(locations) > 0 {
		x.Location = locations[0]
	}
	if x.Config != nil {
		return x.Config.validate()
	}
	return nil
}

func (s *Service) SaveQuestionResource(ctx context.Context, actor, id string, input QuestionResourceInput) (QuestionResource, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return QuestionResource{}, err
	}
	defer tx.Rollback()
	var x QuestionResource
	now := time.Now().UnixMilli()
	if id != "" {
		x, err = scanResource(tx.QueryRowContext(ctx, "SELECT "+resourceColumns+" FROM current_question_resources WHERE id=?", id))
		if err != nil {
			return x, err
		}
		if x.Version != input.Version || x.Deleted {
			return x, ErrResourceConflict
		}
		if input.Config == nil {
			input.Config = x.Config
		}
		if !input.UpdateVersion {
			input.VersionLabel = x.VersionLabel
			input.ChangeNote = ""
		}
	}
	input.ChangeNote = strings.TrimSpace(input.ChangeNote)
	if len(input.ChangeNote) > 8000 {
		return x, invalid("更新说明最多 8000 字节")
	}
	if err = input.normalize(); err != nil {
		return x, err
	}
	if err = input.resolveTaxonomy(ctx, tx, nil); err != nil {
		return x, err
	}
	if input.Config != nil {
		difficulties, e := queryManifestDifficulties(ctx, tx.QueryContext)
		if e != nil {
			return x, e
		}
		_, e = marshalQuestionManifest(input.QuestionResourceContent, true, difficulties)
		if e != nil {
			return x, e
		}
	}
	if id == "" {
		x = QuestionResource{ID: auth.RandomToken(), CreatedAt: now}
		var number int64
		if err = tx.QueryRowContext(ctx, "INSERT INTO question_resources(id,created_at) VALUES(?,?) RETURNING number", x.ID, now).Scan(&number); err != nil {
			return x, err
		}
		x.Number = resourceNumber(number)
	}
	action := "CREATE"
	listed := true
	if id != "" {
		action = "UPDATE"
		listed = input.UpdateVersion
	}
	x.QuestionResourceContent = input.QuestionResourceContent
	x.Knowledge = x.Config.knowledgeSummary()
	if err = appendResourceVersion(ctx, tx, &x, actor, action, input.ChangeNote, listed); err != nil {
		return x, err
	}
	return x, tx.Commit()
}

func (s *Service) SetQuestionResourceDeleted(ctx context.Context, actor, id string, version int, deleted bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	x, err := scanResource(tx.QueryRowContext(ctx, "SELECT "+resourceColumns+" FROM current_question_resources WHERE id=?", id))
	if err != nil {
		return err
	}
	if x.Version != version || x.Deleted == deleted {
		return ErrResourceConflict
	}
	action, note := "RESTORE", "恢复资源"
	if deleted {
		action, note = "DELETE", "删除资源并保留编号"
	}
	x.Deleted = deleted
	if err = appendResourceVersion(ctx, tx, &x, actor, action, note, true); err != nil {
		return err
	}
	return tx.Commit()
}

func appendResourceVersion(ctx context.Context, tx *sql.Tx, x *QuestionResource, actor, action, note string, listed bool) error {
	content := x.QuestionResourceContent
	content.Location = ""
	snapshot, err := json.Marshal(content)
	if err != nil {
		return err
	}
	x.Version++
	x.UpdatedAt = time.Now().UnixMilli()
	if _, err = tx.ExecContext(ctx, `INSERT INTO question_resource_versions
	 (resource_id,version,action,change_note,snapshot_json,deleted,actor_id,created_at,listed)
	 VALUES(?,?,?,?,?,?,?,?,?)`, x.ID, x.Version, action, note, string(snapshot), x.Deleted, actor, x.UpdatedAt, listed); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE question_resources SET version=? WHERE id=?", x.Version, x.ID); err != nil {
		return err
	}
	// Only the current revision stores resource attributes. Older revisions keep their version label for archive links.
	if _, err = tx.ExecContext(ctx, `UPDATE question_resource_versions
	 SET snapshot_json=json_object('version_label',COALESCE(json_extract(snapshot_json,'$.version_label'),''))
	 WHERE resource_id=? AND version=? AND listed=1`, x.ID, x.Version-1); err != nil {
		return err
	}
	// Unlisted revisions cannot be linked from an archive.
	_, err = tx.ExecContext(ctx, "DELETE FROM question_resource_versions WHERE resource_id=? AND version=? AND listed=0", x.ID, x.Version-1)
	return err
}

// ValidateResourceSnapshot applies the editor's content rules to a restored current revision.
func ValidateResourceSnapshot(ctx context.Context, tx *sql.Tx, data []byte) error {
	var content QuestionResourceContent
	if err := json.Unmarshal(data, &content); err != nil {
		return err
	}
	if err := content.normalize(); err != nil {
		return err
	}
	return content.resolveTaxonomy(ctx, tx, nil)
}
