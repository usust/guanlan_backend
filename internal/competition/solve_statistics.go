package competition

import (
	"context"
	"database/sql"
)

type PlayerScores struct {
	UserID      string         `json:"user_id"`
	DisplayName string         `json:"display_name"`
	Points      int            `json:"points"`
	ByQuestion  map[string]int `json:"by_question"`
	BySubtask   map[string]int `json:"by_subtask"`
}

func (s *Service) SolveStatistics(ctx context.Context, id string) ([]PlayerScores, error) {
	var exists bool
	if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM challenge_sets
		WHERE id=? AND NOT EXISTS (SELECT 1 FROM question_library WHERE set_id=challenge_sets.id))`, id).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, sql.ErrNoRows
	}
	rows, err := s.DB.QueryContext(ctx, `WITH scores AS (
		SELECT so.user_id, q.id AS question_id, so.subtask_id, so.points, so.solved_at
		FROM challenges q JOIN subtasks t ON t.challenge_id=q.id JOIN solves so ON so.subtask_id=t.id
		WHERE q.set_id=?
	)
	SELECT u.id, u.display_name, s.question_id, s.subtask_id, COALESCE(s.points,0),
		COALESCE(SUM(s.points) OVER (PARTITION BY u.id),0) AS total
	FROM users u LEFT JOIN scores s ON s.user_id=u.id WHERE u.role='PLAYER'
	ORDER BY total DESC, MAX(s.solved_at) OVER (PARTITION BY u.id), u.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	players := []PlayerScores{}
	for rows.Next() {
		var id, name string
		var question, subtask sql.NullString
		var points, total int
		if err := rows.Scan(&id, &name, &question, &subtask, &points, &total); err != nil {
			return nil, err
		}
		if len(players) == 0 || players[len(players)-1].UserID != id {
			players = append(players, PlayerScores{UserID: id, DisplayName: name, Points: total, ByQuestion: map[string]int{}, BySubtask: map[string]int{}})
		}
		if question.Valid {
			player := &players[len(players)-1]
			player.ByQuestion[question.String] += points
			player.BySubtask[subtask.String] = points
		}
	}
	return players, rows.Err()
}
