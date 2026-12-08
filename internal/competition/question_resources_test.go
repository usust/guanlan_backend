package competition

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestQuestionResourceVersionsAndArchiveLinks(t *testing.T) {
	s, ctx := setup(t)
	if err := s.SetKnowledge(ctx, "admin", "SQL 注入", "", true); err != nil {
		t.Fatal(err)
	}
	input := QuestionResourceInput{QuestionResourceContent: QuestionResourceContent{
		Title: "原题名", Location: "archive/example.zip", Category: "web",
		VersionLabel: " 资格赛版 ", Difficulty: "EASY",
		Config: &QuestionResourceConfig{Problems: []ManifestProblem{
			{ID: "001", Name: "小题", Knowledge: []string{"SQL 注入", "SQL 注入"}},
		}},
	}}
	resource, err := s.SaveQuestionResource(ctx, "admin", "", input)
	if err != nil || resource.Version != 1 || resource.Number != "Q-000001" || resource.VersionLabel != "资格赛版" || resource.Category != "WEB" || len(resource.Knowledge) != 1 {
		t.Fatalf("create: %+v %v", resource, err)
	}
	// Recreate the snapshot format written before multiple paths were supported.
	if _, err = s.DB.Exec(`UPDATE question_resource_versions
	 SET snapshot_json=json_set(json_remove(snapshot_json,'$.locations'),'$.location',?,'$.knowledge_points',json('["旧总知识点"]'))
	 WHERE resource_id=? AND version=1`, input.Location, resource.ID); err != nil {
		t.Fatal(err)
	}
	legacy, _, _, err := s.QuestionResourceDetails(ctx, resource.ID)
	if err != nil || !slices.Equal(legacy.Locations, []string{input.Location}) || !slices.Equal(legacy.Knowledge, []string{"SQL 注入"}) {
		t.Fatalf("read legacy paths: %+v %v", legacy.Locations, err)
	}
	input.Title = "新题名"
	input.VersionLabel = "1.2.0-决赛"
	input.ChangeNote = "补全题名并添加镜像路径"
	input.UpdateVersion = true
	input.Version = 1
	mirror := " https://example.org/archive "
	input.Locations = []string{input.Location, mirror, "", input.Location}
	wantPaths := []string{input.Location, "https://example.org/archive"}
	updated, err := s.SaveQuestionResource(ctx, "admin", resource.ID, input)
	if err != nil || updated.Version != 2 || updated.Number != resource.Number || updated.VersionLabel != input.VersionLabel || !slices.Equal(updated.Locations, wantPaths) {
		t.Fatalf("update: %+v %v", updated, err)
	}
	if _, err = s.SaveQuestionResource(ctx, "admin", resource.ID, input); !errors.Is(err, ErrResourceConflict) {
		t.Fatalf("stale update: %v", err)
	}
	if _, err = s.ChangeTaxonomy(ctx, "admin", "tag", TaxonomyChange{Source: "SQL 注入", Target: "SQL 注入基础", Mode: "rename"}); err != nil {
		t.Fatal(err)
	}
	if err = s.SetQuestionResourceDeleted(ctx, "admin", resource.ID, 3, true); err != nil {
		t.Fatal(err)
	}
	input.Config = nil
	second, err := s.SaveQuestionResource(ctx, "admin", "", input)
	if err != nil || second.Number != "Q-000002" {
		t.Fatalf("number after deletion: %+v %v", second, err)
	}
	if got := resourceNumber(1000000); got != "Q-1000000" {
		t.Fatalf("number overflowed six digits: %s", got)
	}

	points := int64(200)
	past := time.Now().Add(-time.Hour).UnixMilli()
	archive, err := s.CreateActivityArchive(ctx, "admin", ActivityArchiveInput{
		Title: "外部练习", Kind: "PRACTICE", StartsAt: past, EndsAt: past,
		Questions: []ArchiveQuestionInput{{Title: "赛场题名", Points: &points}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.LinkArchivedQuestion(ctx, "admin", archive, 1, resource.ID, 4); err == nil {
		t.Fatal("deleted revision should not be selectable")
	}
	if err = s.LinkArchivedQuestion(ctx, "admin", archive, 1, resource.ID, 1); err != nil {
		t.Fatal(err)
	}
	current, history, usage, err := s.QuestionResourceDetails(ctx, resource.ID)
	if err != nil || !current.Deleted || len(history) != 3 || len(usage) != 1 {
		t.Fatalf("details: %+v %+v %+v %v", current, history, usage, err)
	}
	if history[1].ChangeNote != input.ChangeNote || current.Title != input.Title || !slices.Equal(current.Knowledge, []string{"SQL 注入基础"}) ||
		usage[0].ResourceVersion != 1 || usage[0].ResourceVersionLabel != "资格赛版" ||
		history[2].VersionLabel != "资格赛版" || history[1].VersionLabel != input.VersionLabel ||
		!slices.Equal(current.Locations, wantPaths) {
		t.Fatalf("current resource, revision metadata or linked version: %+v %+v %+v", current, history, usage)
	}
	var oldRevisionsWithAttributes int
	if err = s.DB.QueryRow(`SELECT count(*) FROM question_resource_versions
	 WHERE resource_id=? AND version<? AND json_remove(snapshot_json,'$.version_label')<>'{}'`,
		resource.ID, current.Version).Scan(&oldRevisionsWithAttributes); err != nil || oldRevisionsWithAttributes != 0 {
		t.Fatalf("old revisions with resource attributes: %d %v", oldRevisionsWithAttributes, err)
	}
	_, questions, err := s.ActivityArchiveDetails(ctx, archive)
	if err != nil || len(questions) != 1 || questions[0].ResourceNumber != resource.Number ||
		questions[0].ResourceVersionLabel != "资格赛版" || questions[0].Title != "赛场题名" || questions[0].Points == nil || *questions[0].Points != 200 {
		t.Fatalf("archived questions: %+v %v", questions, err)
	}
	if err = s.SetQuestionResourceDeleted(ctx, "admin", resource.ID, 4, false); err != nil {
		t.Fatal(err)
	}
	current, history, _, err = s.QuestionResourceDetails(ctx, resource.ID)
	if err != nil || current.Number != resource.Number || current.Deleted || history[0].Action != "RESTORE" {
		t.Fatalf("restore: %+v %+v %v", current, history, err)
	}
}

func TestPlatformArchiveKeepsQuestionSnapshot(t *testing.T) {
	s, ctx := setup(t)
	set := saveDraft(t, s, ctx, draft())
	if err := s.Transition(ctx, "admin", set.ID, "PUBLISHED", set.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateActivityArchive(ctx, "admin", ActivityArchiveInput{SetID: set.ID, Kind: "COMPETITION"}); err == nil {
		t.Fatal("archive should reject ongoing activities")
	}
	if err := s.Transition(ctx, "admin", set.ID, "CLOSED", set.Version+1); err != nil {
		t.Fatal(err)
	}
	id, err := s.CreateActivityArchive(ctx, "admin", ActivityArchiveInput{SetID: set.ID, Kind: "COMPETITION"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec("UPDATE challenges SET title='改名后' WHERE set_id=?", set.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec("DELETE FROM challenge_sets WHERE id=?", set.ID); err != nil {
		t.Fatal(err)
	}
	a, qs, err := s.ActivityArchiveDetails(ctx, id)
	if err != nil || a.SetID != "" || len(qs) != 1 || qs[0].Title != "Web" || qs[0].Points == nil ||
		*qs[0].Points != 300 || qs[0].InstanceID != set.Questions[0].ID {
		t.Fatalf("archived platform activity: %+v %+v %v", a, qs, err)
	}
}

func TestResourceHistoryRequiresExplicitVersionUpdates(t *testing.T) {
	s, ctx := setup(t)
	input := QuestionResourceInput{QuestionResourceContent: QuestionResourceContent{Title: "题目", VersionLabel: "初版"}}
	created, err := s.SaveQuestionResource(ctx, "admin", "", input)
	if err != nil {
		t.Fatal(err)
	}
	input.Version = created.Version
	input.Description = "普通修改"
	input.VersionLabel = "复赛版"
	input.ChangeNote = "用户主动补充说明"
	unlisted, err := s.SaveQuestionResource(ctx, "admin", created.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	current, history, _, err := s.QuestionResourceDetails(ctx, created.ID)
	if err != nil || current.Description != input.Description || current.Version != unlisted.Version ||
		current.VersionLabel != created.VersionLabel || len(history) != 1 {
		t.Fatalf("save without a history entry: %+v %+v %v", current, history, err)
	}

	input.Version = unlisted.Version
	input.UpdateVersion = true
	explicit, err := s.SaveQuestionResource(ctx, "admin", created.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	_, history, _, err = s.QuestionResourceDetails(ctx, created.ID)
	if err != nil || len(history) != 2 || history[0].Version != explicit.Version ||
		history[0].VersionLabel != input.VersionLabel || history[0].ChangeNote != input.ChangeNote {
		t.Fatalf("explicit version update: %+v %v", history, err)
	}

	input.Version = explicit.Version
	input.ChangeNote = ""
	repeated, err := s.SaveQuestionResource(ctx, "admin", created.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	_, history, _, err = s.QuestionResourceDetails(ctx, created.ID)
	if err != nil || len(history) != 3 || history[0].Version != repeated.Version ||
		history[0].VersionLabel != input.VersionLabel || history[0].ChangeNote != "" {
		t.Fatalf("explicit update with the same version label: %+v %v", history, err)
	}
}
