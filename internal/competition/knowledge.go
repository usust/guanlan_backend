package competition

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

type KnowledgePoint struct {
	Name          string `json:"name"`
	Parent        string `json:"parent_name"`
	QuestionCount int    `json:"question_count"`
	UsageCount    int    `json:"usage_count"`
}

func (s *Service) KnowledgePoints(ctx context.Context) ([]KnowledgePoint, error) {
	rows, err := s.DB.QueryContext(ctx, `WITH counts AS (
 SELECT j.value COLLATE NOCASE AS name,count(DISTINCT c.id) AS usage_count,
 count(DISTINCT CASE WHEN l.set_id IS NOT NULL THEN c.id END) AS question_count
 FROM resolved_questions c LEFT JOIN question_library l ON l.set_id=c.set_id
 JOIN json_each(c.tags_json) j GROUP BY j.value COLLATE NOCASE
 ), resource_counts AS (
 SELECT j.value COLLATE NOCASE AS name,count(DISTINCT r.id) AS usage_count
 FROM current_question_resources r
 JOIN json_each(r.snapshot_json,'$.config.problems') p
 JOIN json_each(p.value,'$.knowledge_points') j
 GROUP BY j.value COLLATE NOCASE
 ) SELECT k.name,COALESCE(k.parent_name,''),COALESCE(n.question_count,0),COALESCE(n.usage_count,0)+COALESCE(r.usage_count,0)
 FROM knowledge_points k LEFT JOIN counts n ON n.name=k.name COLLATE NOCASE
 LEFT JOIN resource_counts r ON r.name=k.name COLLATE NOCASE ORDER BY k.position,k.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []KnowledgePoint{}
	for rows.Next() {
		var p KnowledgePoint
		if err = rows.Scan(&p.Name, &p.Parent, &p.QuestionCount, &p.UsageCount); err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	return items, rows.Err()
}

func checkKnowledgeParent(ctx context.Context, tx *sql.Tx, source, parent string) error {
	seen := map[string]bool{}
	for parent != "" {
		if strings.EqualFold(source, parent) || seen[parent] {
			return invalid("不能选择自身或下级知识点")
		}
		seen[parent] = true
		var next sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT parent_name FROM knowledge_points WHERE name=?", parent).Scan(&next); err != nil {
			return invalid("上级知识点不存在")
		}
		parent = next.String
	}
	return nil
}

// SetKnowledge changes the knowledge hierarchy without modifying questions.
func (s *Service) SetKnowledge(ctx context.Context, actor, name, parent string, create bool) error {
	name = strings.TrimSpace(name)
	parent = strings.TrimSpace(parent)
	if !ValidTaxonomyName(name, false) {
		return invalid("知识点名称须为 1 至 32 个字符")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = checkKnowledgeParent(ctx, tx, name, parent); err != nil {
		return err
	}
	var parentValue any
	if parent != "" {
		if err = tx.QueryRowContext(ctx, "SELECT name FROM knowledge_points WHERE name=?", parent).Scan(&parent); err != nil {
			return err
		}
		parentValue = parent
	}
	if create {
		r, e := tx.ExecContext(ctx, "INSERT OR IGNORE INTO knowledge_points(name,parent_name) VALUES(?,?)", name, parentValue)
		if e != nil {
			return e
		}
		n, _ := r.RowsAffected()
		if n == 0 {
			return invalid("该知识点已存在，请使用已有节点")
		}
	} else {
		r, e := tx.ExecContext(ctx, "UPDATE knowledge_points SET parent_name=? WHERE name=?", parentValue, name)
		if e != nil {
			return e
		}
		n, _ := r.RowsAffected()
		if n == 0 {
			return sql.ErrNoRows
		}
	}
	if err = audit(ctx, tx, actor, "knowledge.structure", name+" -> "+parent); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdateLibraryKnowledge edits only metadata and preserves flags, packages and tasks.
func (s *Service) UpdateLibraryKnowledge(ctx context.Context, actor, id string, version int, tags []string) (int, error) {
	if len(tags) > 20 {
		return 0, invalid("每道题最多选择 20 个知识点")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var current int
	var status string
	if err = tx.QueryRowContext(ctx, "SELECT version,status FROM challenge_sets s JOIN question_library l ON l.set_id=s.id WHERE s.id=?", id).Scan(&current, &status); err != nil {
		return 0, err
	}
	if current != version || status != "DRAFT" {
		return 0, ErrConflict
	}
	canonical := []string{}
	seen := map[string]bool{}
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if err = tx.QueryRowContext(ctx, "SELECT name FROM knowledge_points WHERE name=?", tag).Scan(&tag); err != nil {
			return 0, invalid("所选知识点不存在，请刷新后重试")
		}
		if !seen[tag] {
			canonical = append(canonical, tag)
			seen[tag] = true
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE challenges SET tags_json=? WHERE set_id=?", tagsJSON(canonical), id); err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE challenge_sets SET version=version+1,updated_at=? WHERE id=?", time.Now().UnixMilli(), id); err != nil {
		return 0, err
	}
	if err = audit(ctx, tx, actor, "question.knowledge", id); err != nil {
		return 0, err
	}
	return current + 1, tx.Commit()
}
