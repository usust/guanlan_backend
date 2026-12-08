package competition

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strings"
)

type ManifestFileCheck struct {
	Field  string `json:"field"`
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
}

type QuestionArchiveReport struct {
	Manifest string              `json:"manifest"`
	Files    []ManifestFileCheck `json:"files"`
}

type QuestionManifestPreview struct {
	Archive  *QuestionArchiveReport  `json:"archive,omitempty"`
	Content  QuestionResourceContent `json:"content"`
	Warnings []string                `json:"warnings"`
	Version  int                     `json:"version,omitempty"`
}

func (s *Service) PreviewQuestionManifest(ctx context.Context, resourceID string, data []byte) (QuestionManifestPreview, error) {
	return s.prepareQuestionResource(ctx, resourceID, data, nil, 0)
}

// A positive instanceVersion selects the saved catalog configuration. Imports
// preview the uploaded manifest, as do legacy instances with no saved config.
func (s *Service) prepareQuestionResource(ctx context.Context, resourceID string, data []byte, archive *questionArchive, instanceVersion int) (QuestionManifestPreview, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return QuestionManifestPreview{}, err
	}
	defer tx.Rollback()
	var current *QuestionResourceContent
	var version int
	if resourceID != "" {
		x, err := scanResource(tx.QueryRowContext(ctx, "SELECT "+resourceColumns+" FROM current_question_resources WHERE id=?", resourceID))
		if err != nil {
			return QuestionManifestPreview{}, err
		}
		if x.Deleted {
			return QuestionManifestPreview{}, ErrResourceConflict
		}
		current, version = &x.QuestionResourceContent, x.Version
	}
	if instanceVersion != 0 && version != instanceVersion {
		return QuestionManifestPreview{}, ErrResourceConflict
	}
	var content QuestionResourceContent
	warnings := []string{}
	if instanceVersion > 0 && current.Config != nil {
		content = *current
	} else {
		difficulties, err := queryManifestDifficulties(ctx, tx.QueryContext)
		if err != nil {
			return QuestionManifestPreview{}, err
		}
		content, err = parseQuestionManifest(data, difficulties, current)
		if err != nil {
			return QuestionManifestPreview{}, err
		}
		if err = content.resolveTaxonomy(ctx, tx, &warnings); err != nil {
			return QuestionManifestPreview{}, err
		}
	}
	cfg := content.Config
	checks := []ManifestFileCheck{}
	addFiles := func(field string, paths []string) {
		for _, name := range paths {
			checks = append(checks, ManifestFileCheck{Field: field, Path: name})
		}
	}
	addFiles("公共附件", cfg.Attachments)
	addFiles("公共容器", cfg.Containers)
	var incomplete int
	for _, p := range cfg.Problems {
		addFiles("子题 "+p.ID+" 附件", p.Attachments)
		addFiles("子题 "+p.ID+" 容器", p.Containers)
		if strings.TrimSpace(p.Answer) == "" {
			incomplete++
		}
	}
	addFiles("题解", optionalManifestPath(cfg.Writeup.File))
	addFiles("测试文件", cfg.Writeup.TestFiles)
	var report *QuestionArchiveReport
	if archive != nil {
		for i := range checks {
			checks[i].Exists = archive.files[path.Join(path.Dir(archive.manifest), checks[i].Path)] != nil
		}
		report = &QuestionArchiveReport{Manifest: archive.manifest, Files: checks}
	} else if len(checks) > 0 {
		warnings = append(warnings, fmt.Sprintf("配置引用了 %d 项文件资源。上传含这些文件的 ZIP 可检查是否齐全", len(checks)))
	}
	if incomplete != 0 {
		warnings = append(warnings, fmt.Sprintf("%d 道子题尚未填写答案，可在保存前补充", incomplete))
	}
	return QuestionManifestPreview{Content: content, Warnings: warnings, Version: version, Archive: report}, nil
}

// Escape literal separators in names so every exported path identifies one node.
const manifestCategoryPaths = `WITH RECURSIVE categories(name, path) AS (
	SELECT name, replace(replace(name, '%', '%25'), '/', '%2F') FROM question_types WHERE parent_name IS NULL
	UNION ALL
	SELECT child.name, parent.path || '/' || replace(replace(child.name, '%', '%25'), '/', '%2F')
	FROM question_types child JOIN categories parent ON child.parent_name = parent.name
) `

// A nil warnings pointer makes unresolved values fail validation on save.
// During preview, unmatched values are identified and left for manual selection.
func (x *QuestionResourceContent) resolveTaxonomy(ctx context.Context, tx *sql.Tx, warnings *[]string) error {
	resolve := func(field, query, value string, args ...any) (string, error) {
		value = strings.TrimSpace(value)
		if value == "" {
			return "", nil
		}
		var canonical string
		err := tx.QueryRowContext(ctx, query, args...).Scan(&canonical)
		if errors.Is(err, sql.ErrNoRows) {
			if warnings == nil {
				return "", invalid(field + "不存在，请刷新后重选")
			}
			if len(*warnings) < 60 {
				*warnings = append(*warnings, fmt.Sprintf("%s未匹配到“%s”，请在表单内重新选择", field, value))
			} else if len(*warnings) == 60 {
				*warnings = append(*warnings, "还有其他分类未匹配，请逐项检查题型、难度和知识点")
			}
			return "", nil
		}
		return canonical, err
	}
	resolveDifficulty := func(field, value string) (string, error) {
		value = strings.TrimSpace(value)
		return resolve(field, `SELECT code FROM difficulty_catalog WHERE code=? COLLATE NOCASE OR (position IS NOT NULL AND name=? COLLATE NOCASE)
		 ORDER BY (code=? COLLATE NOCASE) DESC LIMIT 1`, value, value, value, value)
	}
	resolveKnowledge := func(field string, values []string) ([]string, error) {
		points := []string{}
		seen := map[string]bool{}
		for _, name := range values {
			name = strings.TrimSpace(name)
			point, err := resolve(field, "SELECT name FROM knowledge_points WHERE name=?", name, name)
			if err != nil {
				return nil, err
			}
			if point != "" && !seen[point] {
				points = append(points, point)
				seen[point] = true
			}
		}
		return points, nil
	}
	var err error
	categoryQuery := "SELECT name FROM question_types WHERE name=?1"
	if warnings != nil {
		categoryQuery = manifestCategoryPaths + `SELECT name FROM categories
			WHERE path = ?1 COLLATE NOCASE OR name = ?1 COLLATE NOCASE
			ORDER BY (path = ?1 COLLATE NOCASE) DESC LIMIT 1`
	}
	if x.Category, err = resolve("题型", categoryQuery, x.Category, x.Category); err != nil {
		return err
	}
	if x.Difficulty, err = resolveDifficulty("难度", x.Difficulty); err != nil {
		return err
	}
	if x.Config != nil {
		for i := range x.Config.Problems {
			p := &x.Config.Problems[i]
			field := fmt.Sprintf("子题 %d", i+1)
			if p.Difficulty, err = resolveDifficulty(field+"的难度", p.Difficulty); err != nil {
				return err
			}
			if p.Knowledge, err = resolveKnowledge(field+"的知识点", p.Knowledge); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) ExportQuestionManifest(ctx context.Context, id string, private bool) ([]byte, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	x, err := scanResource(tx.QueryRowContext(ctx, "SELECT "+resourceColumns+" FROM current_question_resources WHERE id=?", id))
	if err != nil {
		return nil, err
	}
	difficulties, err := queryManifestDifficulties(ctx, tx.QueryContext)
	if err != nil {
		return nil, err
	}
	if x.Category != "" {
		var categoryPath string
		err = tx.QueryRowContext(ctx, manifestCategoryPaths+"SELECT path FROM categories WHERE name=? COLLATE NOCASE", x.Category).Scan(&categoryPath)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			x.Category = categoryPath
		}
	}
	return marshalQuestionManifest(x.QuestionResourceContent, private, difficulties)
}
