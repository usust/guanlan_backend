package competition

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
)

type QuestionManifestDifficulty struct {
	Number int64  `json:"number"`
	Name   string `json:"name"`
	rank   int64
	code   string
}

type manifestDifficulties []QuestionManifestDifficulty

func queryManifestDifficulties(ctx context.Context, query func(context.Context, string, ...any) (*sql.Rows, error)) (manifestDifficulties, error) {
	rows, err := query(ctx, `SELECT n.number,d.name,d.code,COALESCE(d.position+1,0)
		FROM difficulty_catalog d JOIN manifest_difficulty_numbers n ON n.code=d.code
		ORDER BY n.number`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	levels := manifestDifficulties{}
	for rows.Next() {
		var level QuestionManifestDifficulty
		if err := rows.Scan(&level.Number, &level.Name, &level.code, &level.rank); err != nil {
			return nil, err
		}
		levels = append(levels, level)
	}
	return levels, rows.Err()
}

func (s *Service) QuestionManifestDifficulties(ctx context.Context) ([]QuestionManifestDifficulty, error) {
	levels, err := queryManifestDifficulties(ctx, s.DB.QueryContext)
	return levels.forSchema(questionManifestSchemaVersion), err
}

// Version 1 used immutable per-installation identifiers. Version 2 uses ranks.
func (levels manifestDifficulties) forSchema(version int) manifestDifficulties {
	if version == 1 {
		return levels
	}
	ranked := manifestDifficulties{}
	for _, level := range levels {
		if level.rank > 0 {
			level.Number = level.rank
			ranked = append(ranked, level)
		}
	}
	slices.SortFunc(ranked, func(a, b QuestionManifestDifficulty) int { return cmp.Compare(a.Number, b.Number) })
	return ranked
}

func (levels manifestDifficulties) code(field string, number *int64) (string, error) {
	if number == nil {
		return "", nil
	}
	for _, level := range levels {
		if level.Number == *number {
			return level.code, nil
		}
	}
	return "", invalid(fmt.Sprintf("%s 的难度编号 %d 不存在，请查看导入面板中的难度编号", field, *number))
}

func (levels manifestDifficulties) number(field, code string) (*int64, error) {
	if code == "" {
		return nil, nil
	}
	for _, level := range levels {
		if level.code == code {
			return &level.Number, nil
		}
	}
	return nil, invalid(field + " 的难度不存在，请重新选择")
}
