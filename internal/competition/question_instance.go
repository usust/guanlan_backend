package competition

import (
	"archive/zip"
	"context"
	"database/sql"
	"errors"
	"io"
	"path"
	"strings"
	"time"
)

type InstanceOrigin struct {
	ResourceID  string `json:"resource_id"`
	Version     int    `json:"resource_version"`
	ArchiveFile string `json:"archive_file"`
}

type InstanceBundle struct {
	Question Question
	Config   *QuestionResourceConfig
	Files    map[string]*zip.File // Checked paths relative to info.yaml.
	Note     string
	Warnings []string
}

func (s *Service) ReadInstanceBundle(ctx context.Context, resource string, version int, src io.ReaderAt, size int64) (*InstanceBundle, error) {
	if version < 1 {
		return nil, ErrResourceConflict
	}
	archive, data, err := readQuestionArchive(ctx, src, size, true)
	if err != nil {
		return nil, err
	}
	preview, err := s.prepareQuestionResource(ctx, resource, data, archive, version)
	if err != nil {
		return nil, err
	}
	x := preview.Content
	cfg := x.Config
	files := map[string]*zip.File{}
	for _, ref := range preview.Archive.Files {
		if !ref.Exists {
			return nil, invalid(ref.Field + "缺少文件：" + ref.Path)
		}
		files[ref.Path] = archive.files[path.Join(path.Dir(archive.manifest), ref.Path)]
	}
	// Only explicitly public files may be exposed to contestants.
	private := map[string]bool{path.Base(archive.manifest): true, cfg.Writeup.File: true}
	for _, name := range cfg.Writeup.TestFiles {
		private[name] = true
	}
	for _, name := range cfg.Containers {
		private[name] = true
	}
	for _, p := range cfg.Problems {
		for _, name := range p.Containers {
			private[name] = true
		}
	}
	public := [][]string{cfg.Attachments}
	for _, p := range cfg.Problems {
		public = append(public, p.Attachments)
	}
	for _, group := range public {
		for _, name := range group {
			if private[name] {
				return nil, invalid("选手附件与配置、题解、测试或容器文件重名：" + name)
			}
		}
	}
	q := Question{Title: x.Title, Category: x.Category, Difficulty: x.Difficulty, Tags: cfg.knowledgeSummary(), Description: strings.TrimSpace(strings.Join([]string{cfg.Background, cfg.Scenario}, "\n\n"))}
	if q.Difficulty == "" {
		if err = s.DB.QueryRowContext(ctx, "SELECT code FROM difficulties ORDER BY (code='MEDIUM') DESC,position LIMIT 1").Scan(&q.Difficulty); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, invalid("请先配置题目难度")
			}
			return nil, err
		}
	}
	for _, p := range cfg.Problems {
		q.Subtasks = append(q.Subtasks, Subtask{Title: p.Name, Content: p.Description, Difficulty: p.Difficulty, Flag: p.Answer, Points: 100})
	}
	return &InstanceBundle{Question: q, Config: cfg, Files: files, Note: x.Description, Warnings: preview.Warnings}, nil
}

// Commit the library question, resource revision and all file references together.
func (s *Service) SaveQuestionInstance(ctx context.Context, actor, key string, origin InstanceOrigin, bundle *InstanceBundle, files []Attachment, packagePath, packageSHA string) (id string, created bool, err error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, "SELECT set_id FROM question_instance_origins WHERE request_key=?", key).Scan(&id)
	if err == nil {
		return id, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	var current bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM current_question_resources WHERE id=? AND version=? AND deleted=0)", origin.ResourceID, origin.Version).Scan(&current); err != nil {
		return "", false, err
	}
	if !current {
		return "", false, ErrResourceConflict
	}
	for _, a := range files {
		if _, err = tx.ExecContext(ctx, `INSERT INTO attachment_uploads(id,actor_id,fingerprint,name,size,offset,state,updated_at) VALUES(?,?,?,?,?,?,'done',?)`, a.FileID, actor, a.FileID, a.Name, a.Size, a.Size, time.Now().UnixMilli()); err != nil {
			return "", false, err
		}
	}
	x := Set{Library: true, Title: bundle.Question.Title, Description: bundle.Note, EndsAt: 253402300799000, Questions: []Question{bundle.Question}}
	id, err = saveSet(ctx, tx, actor, x)
	if err != nil {
		return "", false, err
	}
	if packagePath != "" {
		if _, err = tx.ExecContext(ctx, "UPDATE challenges SET package_path=?,package_sha256=? WHERE set_id=?", packagePath, packageSHA, id); err != nil {
			return "", false, err
		}
	}
	// Ordinary edits can create transient revisions. Pin this revision in the
	// resource history before the next edit can prune it.
	if _, err = tx.ExecContext(ctx, "UPDATE question_resource_versions SET listed=1 WHERE resource_id=? AND version=?", origin.ResourceID, origin.Version); err != nil {
		return "", false, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO question_instance_origins(set_id,resource_id,resource_version,archive_file,request_key) VALUES(?,?,?,?,?)", id, origin.ResourceID, origin.Version, origin.ArchiveFile, key); err != nil {
		return "", false, err
	}
	if err = tx.Commit(); err != nil {
		return "", false, err
	}
	return id, true, nil
}
