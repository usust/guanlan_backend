package runtime

import (
	"context"
	"guanlan/internal/database"
)

// Reset holds the runtime lock through data cleanup, excluding reconciliation.
func (m *Manager) Reset(ctx context.Context, clear func() error) error {
	return m.reset(ctx, "SELECT id FROM runtime_instances", nil, clear)
}

// ResetInstanceKind holds the runtime lock while stopping all environments in the deletion scope.
func (m *Manager) ResetInstanceKind(ctx context.Context, kind string, setID *string, clear func() error) error {
	return m.reset(ctx, database.ResetRuntimeIDs, []any{kind, setID}, clear)
}

func (m *Manager) reset(ctx context.Context, query string, args []any, clear func() error) error {
	if err := m.lock(); err != nil {
		return err
	}
	defer m.unlock()
	rows, err := m.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err = m.cleanup(ctx, id); err != nil {
			return err
		}
	}
	return clear()
}
