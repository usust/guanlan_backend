package competition

import (
	"context"
	"database/sql"
	"strings"
)

func changeResourceTaxonomy(ctx context.Context, tx *sql.Tx, actor, kind string, change TaxonomyChange) (int, error) {
	return reviseResourceClassifications(ctx, tx, actor, func(x *QuestionResourceContent) bool {
		if kind == "type" {
			if !strings.EqualFold(x.Category, change.Source) {
				return false
			}
			x.Category = change.Target
			return true
		}
		changed := false
		if x.Config != nil {
			for i := range x.Config.Problems {
				if changeResourceKnowledge(&x.Config.Problems[i].Knowledge, change) {
					changed = true
				}
			}
		}
		return changed
	})
}

func changeResourceKnowledge(values *[]string, change TaxonomyChange) bool {
	changed := false
	points := []string{}
	seen := map[string]bool{}
	for _, point := range *values {
		if strings.EqualFold(point, change.Source) {
			changed = true
			if change.Mode == "delete" {
				continue
			}
			point = change.Target
		}
		if key := strings.ToLower(point); !seen[key] {
			points = append(points, point)
			seen[key] = true
		}
	}
	if changed {
		*values = points
	}
	return changed
}

func reviseResourceClassifications(ctx context.Context, tx *sql.Tx, actor string, revise func(*QuestionResourceContent) bool) (int, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+resourceColumns+" FROM current_question_resources")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var changed []QuestionResource
	for rows.Next() {
		x, err := scanResource(rows)
		if err != nil {
			return 0, err
		}
		if revise(&x.QuestionResourceContent) {
			changed = append(changed, x)
		}
	}
	if err = rows.Err(); err != nil {
		return 0, err
	}
	rows.Close()
	for _, x := range changed {
		if err = appendResourceVersion(ctx, tx, &x, actor, "UPDATE", "", false); err != nil {
			return 0, err
		}
	}
	return len(changed), nil
}
