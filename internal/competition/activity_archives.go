package competition

import (
	"context"
	"database/sql"
	"strings"
	"time"
	"unicode/utf8"

	"guanlan/internal/auth"
)

type ActivityArchive struct {
	ID        string `json:"id"`
	SetID     string `json:"set_id"`
	Title     string `json:"title"`
	Kind      string `json:"kind"`
	StartsAt  int64  `json:"starts_at"`
	EndsAt    int64  `json:"ends_at"`
	Organizer string `json:"organizer"`
	Notes     string `json:"notes"`
	CreatedAt int64  `json:"created_at"`
}

type ActivityArchiveQuestion struct {
	Position             int    `json:"position"`
	Title                string `json:"title"`
	Points               *int64 `json:"points"`
	InstanceID           string `json:"instance_id"`
	ResourceID           string `json:"resource_id"`
	ResourceNumber       string `json:"resource_number"`
	ResourceVersion      int    `json:"resource_version"`
	ResourceVersionLabel string `json:"resource_version_label"`
}

type ArchiveQuestionInput struct {
	Title  string `json:"title"`
	Points *int64 `json:"points"`
}

type ActivityArchiveInput struct {
	SetID     string                 `json:"set_id"`
	Title     string                 `json:"title"`
	Kind      string                 `json:"kind"`
	StartsAt  int64                  `json:"starts_at"`
	EndsAt    int64                  `json:"ends_at"`
	Organizer string                 `json:"organizer"`
	Notes     string                 `json:"notes"`
	Questions []ArchiveQuestionInput `json:"questions"`
}

type ActivityResourceUsage struct {
	ArchiveID            string `json:"archive_id"`
	ArchiveTitle         string `json:"archive_title"`
	Kind                 string `json:"kind"`
	StartsAt             int64  `json:"starts_at"`
	Position             int    `json:"position"`
	QuestionTitle        string `json:"question_title"`
	ResourceVersion      int    `json:"resource_version"`
	ResourceVersionLabel string `json:"resource_version_label"`
}

const archiveColumns = "id,COALESCE(set_id,''),title,kind,starts_at,ends_at,organizer,notes,created_at"

func scanArchive(row resourceScanner) (ActivityArchive, error) {
	var a ActivityArchive
	err := row.Scan(&a.ID, &a.SetID, &a.Title, &a.Kind, &a.StartsAt, &a.EndsAt, &a.Organizer, &a.Notes, &a.CreatedAt)
	return a, err
}

func (s *Service) ActivityArchives(ctx context.Context) ([]ActivityArchive, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT "+archiveColumns+" FROM activity_archives ORDER BY starts_at DESC,id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ActivityArchive{}
	for rows.Next() {
		a, err := scanArchive(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, a)
	}
	return items, rows.Err()
}

func (s *Service) ActivityArchiveDetails(ctx context.Context, id string) (ActivityArchive, []ActivityArchiveQuestion, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ActivityArchive{}, nil, err
	}
	defer tx.Rollback()
	a, err := scanArchive(tx.QueryRowContext(ctx, "SELECT "+archiveColumns+" FROM activity_archives WHERE id=?", id))
	if err != nil {
		return a, nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT q.position,q.title,q.points,COALESCE(q.instance_id,''),
	 COALESCE(q.resource_id,''),COALESCE(r.number,0),COALESCE(q.resource_version,0),
	 COALESCE(json_extract(v.snapshot_json,'$.version_label'),'')
	 FROM activity_archive_questions q LEFT JOIN question_resources r ON r.id=q.resource_id
	 LEFT JOIN question_resource_versions v ON v.resource_id=q.resource_id AND v.version=q.resource_version
	 WHERE q.archive_id=? ORDER BY q.position`, id)
	if err != nil {
		return a, nil, err
	}
	defer rows.Close()
	items := []ActivityArchiveQuestion{}
	for rows.Next() {
		var q ActivityArchiveQuestion
		var number int64
		if err = rows.Scan(&q.Position, &q.Title, &q.Points, &q.InstanceID, &q.ResourceID, &number, &q.ResourceVersion, &q.ResourceVersionLabel); err != nil {
			return a, nil, err
		}
		if number != 0 {
			q.ResourceNumber = resourceNumber(number)
		}
		items = append(items, q)
	}
	return a, items, rows.Err()
}

func (s *Service) CreateActivityArchive(ctx context.Context, actor string, input ActivityArchiveInput) (string, error) {
	input.Title = strings.TrimSpace(input.Title)
	input.Organizer = strings.TrimSpace(input.Organizer)
	input.Notes = strings.TrimSpace(input.Notes)
	if utf8.RuneCountInString(input.Organizer) > 200 || len(input.Notes) > 24000 {
		return "", invalid("主办方最多 200 字，备注最多 24000 字节")
	}
	switch input.Kind {
	case "COMPETITION", "PRACTICE", "OTHER":
	default:
		return "", invalid("请选择活动类型")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	if input.SetID != "" {
		var status, description string
		err = tx.QueryRowContext(ctx, `SELECT title,description,status,starts_at,ends_at FROM challenge_sets s WHERE id=?
		 AND NOT EXISTS(SELECT 1 FROM question_library WHERE set_id=s.id)`, input.SetID).
			Scan(&input.Title, &description, &status, &input.StartsAt, &input.EndsAt)
		if err != nil {
			return "", err
		}
		if status != "CLOSED" && (status != "PUBLISHED" || input.EndsAt > now) {
			return "", invalid("只能归档已关闭或已结束的活动")
		}
		var exists bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM activity_archives WHERE set_id=?)", input.SetID).Scan(&exists); err != nil {
			return "", err
		}
		if exists {
			return "", invalid("该活动已归档")
		}
		if input.Notes == "" {
			input.Notes = description
		}
	} else {
		if input.Title == "" || utf8.RuneCountInString(input.Title) > 200 || input.StartsAt <= 0 || input.EndsAt < input.StartsAt || input.EndsAt > now {
			return "", invalid("请填写活动名称和有效的历史起止时间")
		}
		if len(input.Questions) > 500 {
			return "", invalid("最多登记 500 道用题")
		}
	}
	id := auth.RandomToken()
	if _, err = tx.ExecContext(ctx, `INSERT INTO activity_archives(id,set_id,title,kind,starts_at,ends_at,organizer,notes,created_at)
	 VALUES(?,NULLIF(?,''),?,?,?,?,?,?,?)`, id, input.SetID, input.Title, input.Kind, input.StartsAt, input.EndsAt, input.Organizer, input.Notes, now); err != nil {
		return "", err
	}
	if input.SetID != "" {
		_, err = tx.ExecContext(ctx, `INSERT INTO activity_archive_questions(archive_id,position,title,points,instance_id)
		 SELECT ?,row_number() OVER(ORDER BY q.position,q.id),q.title,
		 (SELECT sum(t.points) FROM resolved_subtasks t WHERE t.challenge_id=q.id),q.id
		 FROM resolved_questions q WHERE q.set_id=?`, id, input.SetID)
		if err != nil {
			return "", err
		}
	} else {
		for i, q := range input.Questions {
			title := strings.TrimSpace(q.Title)
			if title == "" || utf8.RuneCountInString(title) > 200 || (q.Points != nil && *q.Points < 0) {
				return "", invalid("请填写用题名称，分值须为非负整数")
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO activity_archive_questions(archive_id,position,title,points) VALUES(?,?,?,?)", id, i+1, title, q.Points); err != nil {
				return "", err
			}
		}
	}
	if err = audit(ctx, tx, actor, "activity.archive", id); err != nil {
		return "", err
	}
	return id, tx.Commit()
}

func (s *Service) LinkArchivedQuestion(ctx context.Context, actor, archive string, position int, resource string, version int) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if resource != "" {
		var exists bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM question_resource_versions
		 WHERE resource_id=? AND version=? AND deleted=0 AND listed=1)`, resource, version).Scan(&exists)
		if err != nil {
			return err
		}
		if !exists {
			return invalid("请选择有效的赛题资源及版本")
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE activity_archive_questions SET resource_id=NULLIF(?,''),resource_version=CASE WHEN ?='' THEN NULL ELSE ? END
	 WHERE archive_id=? AND position=?`, resource, resource, version, archive, position)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return sql.ErrNoRows
	}
	if err = audit(ctx, tx, actor, "activity.archive.link", archive); err != nil {
		return err
	}
	return tx.Commit()
}

func activityResourceUsage(ctx context.Context, tx *sql.Tx, id string) ([]ActivityResourceUsage, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.id,a.title,a.kind,a.starts_at,q.position,q.title,q.resource_version,
	 COALESCE(json_extract(v.snapshot_json,'$.version_label'),'')
	 FROM activity_archive_questions q JOIN activity_archives a ON a.id=q.archive_id
	 JOIN question_resource_versions v ON v.resource_id=q.resource_id AND v.version=q.resource_version
	 WHERE q.resource_id=? ORDER BY a.starts_at DESC,a.id,q.position`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ActivityResourceUsage{}
	for rows.Next() {
		var u ActivityResourceUsage
		if err = rows.Scan(&u.ArchiveID, &u.ArchiveTitle, &u.Kind, &u.StartsAt, &u.Position, &u.QuestionTitle, &u.ResourceVersion, &u.ResourceVersionLabel); err != nil {
			return nil, err
		}
		items = append(items, u)
	}
	return items, rows.Err()
}
