// Package catalogfiles maintains the three portable YAML catalogs alongside the relational data.
package catalogfiles

import (
	"context"
	"database/sql"
	"encoding/json"
	"gopkg.in/yaml.v3"
	"strings"
)

// Only these server-defined tables and columns participate in a catalog transfer.
// The first columns form the stable key. A '?' denotes a nullable column.
type section struct{ table, fields, key string }

var catalogs = map[string][]section{
	"question-attributes": {
		{"question_types", "name parent_name? position", "name"},
		{"knowledge_points", "name parent_name? position", "name"},
		{"manifest_difficulty_numbers", "number code", "number"},
		{"difficulties", "code name position", "code"},
		{"legacy_difficulties", "code name", "code"},
	},
	"question-resources": {
		{"question_resources", "number id created_at version manifest_code", "number"},
		{"question_resource_versions", "resource_id version action change_note snapshot_json deleted actor_id? created_at listed", "resource_id,version"},
	},
	"activity-archives": {
		{"activity_archives", "id set_id? title kind starts_at ends_at organizer notes created_at", "id"},
		{"activity_archive_questions", "archive_id position title points? instance_id? resource_id? resource_version?", "archive_id,position"},
	},
}

func Known(kind string) bool { _, ok := catalogs[kind]; return ok }

type document struct {
	Schema int                         `yaml:"schema_version"`
	Kind   string                      `yaml:"kind"`
	Data   map[string][]map[string]any `yaml:"data"`
}

func columns(s section) []string { return strings.Fields(strings.ReplaceAll(s.fields, "?", "")) }

func encode(ctx context.Context, tx *sql.Tx, kind string) ([]byte, error) {
	doc := document{1, kind, make(map[string][]map[string]any)}
	for _, s := range catalogs[kind] {
		cols := columns(s)
		rows, err := tx.QueryContext(ctx, "SELECT "+strings.Join(cols, ",")+" FROM "+s.table+" ORDER BY "+s.key)
		if err != nil {
			return nil, err
		}
		items := []map[string]any{}
		for rows.Next() {
			values := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err = rows.Scan(ptrs...); err != nil {
				rows.Close()
				return nil, err
			}
			item := map[string]any{}
			for i, col := range cols {
				if col == "snapshot_json" {
					var snapshot map[string]any
					if err = json.Unmarshal([]byte(values[i].(string)), &snapshot); err != nil {
						rows.Close()
						return nil, err
					}
					item["snapshot"] = snapshot
				} else {
					item[col] = values[i]
				}
			}
			items = append(items, item)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		doc.Data[s.table] = items
	}
	return yaml.Marshal(doc)
}

// Export reads a consistent catalog without requiring write access to the database.
func Export(ctx context.Context, db *sql.DB, kind string) ([]byte, error) {
	if !Known(kind) {
		return nil, invalid("未知数据类别")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return encode(ctx, tx, kind)
}
