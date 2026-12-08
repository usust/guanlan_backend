package auth

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrCredentials = errors.New("invalid credentials")
var ErrConflict = errors.New("operation conflicts with existing state")
var ErrValidation = errors.New("invalid user fields")
var ErrRegistrationProfile = errors.New("请填写姓名（最多 64 个字符）和所属单位（最多 128 个字符）")
var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_]{3,64}$`)

type User struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	Status      string `json:"status"`
}

type RegistrationProfile struct {
	RealName     string `json:"real_name"`
	Organization string `json:"organization"`
}

type RegistrationInput struct {
	RegistrationProfile
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
}

type ListedUser struct {
	User
	RegistrationProfile
}
type Service struct {
	DB    *sql.DB
	dummy string
}

func New(db *sql.DB) *Service    { h, _ := HashPassword(RandomToken()); return &Service{DB: db, dummy: h} }
func validRole(role string) bool { return role == "ADMIN" || role == "TESTER" || role == "PLAYER" }

func (s *Service) CreateUser(ctx context.Context, actor, username, display, password, role string, bootstrap bool) (User, error) {
	if len(password) < 12 || len(password) > maxPasswordBytes {
		return User{}, ErrValidation
	}
	u := User{Username: strings.TrimSpace(username), DisplayName: strings.TrimSpace(display), Role: role}
	return s.createUser(ctx, actor, u, password, nil, bootstrap)
}

func (s *Service) Register(ctx context.Context, input RegistrationInput) (User, error) {
	input.RealName = strings.TrimSpace(input.RealName)
	input.Organization = strings.TrimSpace(input.Organization)
	if input.RealName == "" || utf8.RuneCountInString(input.RealName) > 64 || input.Organization == "" || utf8.RuneCountInString(input.Organization) > 128 {
		return User{}, ErrRegistrationProfile
	}
	username := strings.TrimSpace(input.Username)
	display := strings.TrimSpace(input.DisplayName)
	if display == "" {
		display = strings.ToLower(username)
	}
	return s.createUser(ctx, "", User{Username: username, DisplayName: display, Role: "PLAYER"}, input.Password, &input.RegistrationProfile, false)
}

func (s *Service) createUser(ctx context.Context, actor string, u User, password string, profile *RegistrationProfile, bootstrap bool) (User, error) {
	if !usernamePattern.MatchString(u.Username) || len(u.DisplayName) == 0 || len(u.DisplayName) > 128 || !validRole(u.Role) {
		return User{}, ErrValidation
	}
	u.Username = strings.ToLower(u.Username)
	if profile != nil {
		if err := checkRegistrationPassword(password, []string{u.Username, u.DisplayName, profile.RealName, profile.Organization, "观澜", "guanlan"}); err != nil {
			return User{}, err
		}
	}
	hash, err := HashPassword(password)
	if err != nil {
		return User{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	if bootstrap {
		var n int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&n); err != nil {
			return User{}, err
		}
		if n != 0 {
			return User{}, ErrConflict
		}
	}
	var n int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE username=?", u.Username).Scan(&n); err != nil {
		return User{}, err
	}
	if n > 0 {
		return User{}, ErrConflict
	}
	u.ID, u.Status = RandomToken(), "ACTIVE"
	_, err = tx.ExecContext(ctx, "INSERT INTO users(id,username,display_name,password_hash,role,status,created_at) VALUES(?,?,?,?,?,?,?)", u.ID, u.Username, u.DisplayName, hash, u.Role, u.Status, time.Now().UnixMilli())
	if err != nil {
		return User{}, err
	}
	if profile != nil {
		if _, err = tx.ExecContext(ctx, "INSERT INTO registration_profiles(user_id,real_name,organization) VALUES(?,?,?)", u.ID, profile.RealName, profile.Organization); err != nil {
			return User{}, err
		}
	}
	var actorID any
	if actor != "" {
		actorID = actor
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO audit_logs(id,actor_id,action,target_id,created_at) VALUES(?,?,?,?,?)", RandomToken(), actorID, "user.create", u.ID, time.Now().UnixMilli())
	if err != nil {
		return User{}, err
	}
	return u, tx.Commit()
}
func (s *Service) Login(ctx context.Context, username, password string) (User, string, string, error) {
	var u User
	var hash string
	err := s.DB.QueryRowContext(ctx, "SELECT id,username,display_name,role,status,password_hash FROM users WHERE username=?", strings.ToLower(strings.TrimSpace(username))).Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.Status, &hash)
	if err != nil {
		if err != sql.ErrNoRows {
			return u, "", "", err
		}
		_ = VerifyPassword(s.dummy, password)
		return u, "", "", ErrCredentials
	}
	if !VerifyPassword(hash, password) || u.Status != "ACTIVE" {
		return User{}, "", "", ErrCredentials
	}
	token, csrf := RandomToken(), RandomToken()
	// Conditional insert closes the disabled-user/login race.
	result, err := s.DB.ExecContext(ctx, "INSERT INTO sessions(token_hash,user_id,csrf_token,expires_at) SELECT ?,id,?,? FROM users WHERE id=? AND status='ACTIVE'", TokenHash(token), csrf, time.Now().Add(12*time.Hour).UnixMilli(), u.ID)
	if err != nil {
		return u, "", "", err
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		return User{}, "", "", ErrCredentials
	}
	return u, token, csrf, nil
}
func (s *Service) Session(ctx context.Context, token string) (User, string, error) {
	var u User
	var csrf string
	if len(token) != 64 {
		return u, csrf, ErrCredentials
	}
	err := s.DB.QueryRowContext(ctx, `SELECT u.id,u.username,u.display_name,u.role,u.status,s.csrf_token FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.token_hash=? AND s.expires_at>? AND u.status='ACTIVE'`, TokenHash(token), time.Now().UnixMilli()).Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.Status, &csrf)
	if err == sql.ErrNoRows {
		err = ErrCredentials
	}
	return u, csrf, err
}
func (s *Service) Logout(ctx context.Context, token string) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash=?", TokenHash(token))
	return err
}
func (s *Service) Users(ctx context.Context) ([]ListedUser, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT u.id,u.username,u.display_name,u.role,u.status,COALESCE(p.real_name,''),COALESCE(p.organization,'')
		FROM users u LEFT JOIN registration_profiles p ON p.user_id=u.id ORDER BY u.created_at,u.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ListedUser{}
	for rows.Next() {
		var u ListedUser
		if err = rows.Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.Status, &u.RealName, &u.Organization); err != nil {
			return nil, err
		}
		items = append(items, u)
	}
	return items, rows.Err()
}
func (s *Service) SetStatus(ctx context.Context, actor, id, status string) error {
	if status != "ACTIVE" && status != "DISABLED" {
		return ErrValidation
	}
	if actor == id && status == "DISABLED" {
		return ErrConflict
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var role, current string
	if err = tx.QueryRowContext(ctx, "SELECT role,status FROM users WHERE id=?", id).Scan(&role, &current); err != nil {
		return err
	}
	if role == "ADMIN" && current == "ACTIVE" && status == "DISABLED" {
		var n int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE role='ADMIN' AND status='ACTIVE'").Scan(&n); err != nil {
			return err
		}
		if n <= 1 {
			return ErrConflict
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE users SET status=? WHERE id=?", status, id); err != nil {
		return err
	}
	if status == "DISABLED" {
		if _, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id=?", id); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO audit_logs(id,actor_id,action,target_id,created_at) VALUES(?,?,?,?,?)", RandomToken(), actor, "user.status."+status, id, time.Now().UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) SetRole(ctx context.Context, actor, id, role string) error {
	if !validRole(role) {
		return ErrValidation
	}
	if actor == id && role != "ADMIN" {
		return ErrConflict
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Recheck the actor in the write transaction in case another admin changed their role.
	var authorized bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=? AND role='ADMIN' AND status='ACTIVE')", actor).Scan(&authorized); err != nil {
		return err
	}
	if !authorized {
		return ErrConflict
	}
	result, err := tx.ExecContext(ctx, "UPDATE users SET role=? WHERE id=?", role, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO audit_logs(id,actor_id,action,target_id,created_at) VALUES(?,?,?,?,?)", RandomToken(), actor, "user.role."+role, id, time.Now().UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}
