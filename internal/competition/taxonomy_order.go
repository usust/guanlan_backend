package competition

import (
	"context"
	"slices"
)

type TaxonomyPlacement struct {
	Source    string `json:"source"`
	Target    string `json:"target"`
	Placement string `json:"placement"`
}

// Resolve the anchor and its current siblings in one transaction. Dragging a
// branch moves only its root; descendants keep their own order and parent.
func (s *Service) PlaceTaxonomy(ctx context.Context, actor, kind string, move TaxonomyPlacement) error {
	var table, key, parentColumn string
	switch kind {
	case "type":
		table, key, parentColumn = "question_types", "name", "COALESCE(parent_name,'')"
	case "tag":
		table, key, parentColumn = "knowledge_points", "name", "COALESCE(parent_name,'')"
	case "difficulty":
		return invalid("难度为固定的 1 至 9 级")
	default:
		return invalid("未知的属性类型")
	}
	if move.Source == "" || move.Source == move.Target {
		return invalid("请选择其他目标项")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT "+key+","+parentColumn+" FROM "+table+" ORDER BY position,"+key)
	if err != nil {
		return err
	}
	parents := map[string]string{}
	var ordered []string
	for rows.Next() {
		var id, parent string
		if err := rows.Scan(&id, &parent); err != nil {
			rows.Close()
			return err
		}
		parents[id] = parent
		ordered = append(ordered, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if _, exists := parents[move.Source]; !exists {
		return ErrConflict
	}
	parent, exists := parents[move.Target]
	if move.Target != "" && !exists {
		return ErrConflict
	}
	switch move.Placement {
	case "inside":
		parent = move.Target
	case "before", "after":
		if move.Target == "" {
			return invalid("请选择相邻项")
		}
	default:
		return invalid("放置位置无效")
	}
	for ancestor := parent; ancestor != ""; ancestor = parents[ancestor] {
		if ancestor == move.Source {
			return invalid("不能移动到自身或下级")
		}
	}
	siblings := make([]string, 0)
	for _, id := range ordered {
		if parents[id] == parent && id != move.Source {
			siblings = append(siblings, id)
		}
	}
	index := len(siblings)
	if move.Placement != "inside" {
		index = slices.Index(siblings, move.Target)
		if move.Placement == "after" {
			index++
		}
	}
	siblings = slices.Insert(siblings, index, move.Source)
	if parent != parents[move.Source] {
		if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET parent_name=NULLIF(?,'') WHERE "+key+"=?", parent, move.Source); err != nil {
			return err
		}
	}
	for position, id := range siblings {
		if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET position=? WHERE "+key+"=? AND position<>?", position, id, position); err != nil {
			return err
		}
	}
	if err := audit(ctx, tx, actor, "taxonomy."+kind+".place", move.Source+" "+move.Placement+" "+move.Target); err != nil {
		return err
	}
	return tx.Commit()
}
