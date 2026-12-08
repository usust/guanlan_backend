package database

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

func DockerAutoStart(ctx context.Context, db *sql.DB, iniDefault bool) (bool, error) {
	var enabled bool
	err := db.QueryRowContext(ctx, "SELECT value FROM metadata WHERE key='docker_auto_start'").Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return iniDefault, nil
	}
	return enabled, err
}

func SetDockerAutoStart(ctx context.Context, db *sql.DB, enabled bool) error {
	_, err := db.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES('docker_auto_start',?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, strconv.FormatBool(enabled))
	return err
}
