package competition

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestQuestionManifestPreviewSaveAndExport(t *testing.T) {
	s, ctx := setup(t)
	for _, name := range []string{"数据归类", "日志分析"} {
		if err := s.SetKnowledge(ctx, "admin", name, "", true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO question_types(name,parent_name) VALUES ('安全',NULL),('应用安全','安全');
		UPDATE question_types SET parent_name='应用安全' WHERE name='WEB'`); err != nil {
		t.Fatal(err)
	}
	const sample = `schema_version: 1
general:
  name: 配置示例
  category: web
  difficulty: 1
  author: 示例团队
  tags: [样例]
  version: "1.0"
  version_description: 初版
  background_description: |-
    第一行
    第二行
  scenario_description: 示例场景
storage:
  locations: ["/archives/demo"]
attachments:
  - attachments/guide.txt
containers: [containers/shared.tar]
problems:
  - id: "001"
    name: 示例子题
    difficulty: 2
    knowledge_points: [数据归类, 待匹配]
    attachments: [attachments/example.txt]
    answer: "0012"
  - id: "002"
    name: 答案待补
    knowledge_points: [数据归类, 日志分析]
  - id: "003"
    name: 尚未配置
writeup:
  file: wp.docx
  test_files: [tests/example.txt]
  note: 内部验证说明
`
	preview, err := s.PreviewQuestionManifest(ctx, "", []byte(sample))
	if err != nil {
		t.Fatalf("preview failed: %v", err)
	}
	x := preview.Content
	p := x.Config.Problems[0]
	if x.VersionLabel != "1.0" || x.Category != "WEB" || x.Difficulty != "EASY" || p.Difficulty != "MEDIUM" ||
		p.ID != "001" || p.Answer != "0012" || p.Attachments[0] != "attachments/example.txt" ||
		!reflect.DeepEqual(x.Config.Attachments, []string{"attachments/guide.txt"}) ||
		x.Config.Background != "第一行\n第二行" || !reflect.DeepEqual(p.Knowledge, []string{"数据归类"}) || len(preview.Warnings) != 3 {
		t.Fatal("import discarded configuration fields or warnings")
	}
	rows, err := s.QuestionResources(ctx)
	if err != nil || len(rows) != 0 {
		t.Fatal("preview changed the resource list", err)
	}
	x.Title = "编辑后名称"
	input := QuestionResourceInput{QuestionResourceContent: x}
	created, err := s.SaveQuestionResource(ctx, "admin", "", input)
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Number != "Q-000001" {
		t.Fatal("creation did not assign a system ID and number")
	}
	expectedSummary := []string{"数据归类", "日志分析"}
	rows, err = s.QuestionResources(ctx)
	if err != nil || len(rows) != 1 || !reflect.DeepEqual(created.Knowledge, expectedSummary) ||
		!reflect.DeepEqual(rows[0].Knowledge, expectedSummary) {
		t.Fatal("resource summary did not deduplicate subtask knowledge", err)
	}
	points, err := s.KnowledgePoints(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, point := range points {
		if (point.Name == "数据归类" || point.Name == "日志分析") && point.UsageCount != 1 {
			t.Fatalf("knowledge usage counted the resource incorrectly: %+v", point)
		}
	}
	var persistedTopLevel int
	if err := s.DB.QueryRow(`SELECT count(*) FROM current_question_resources
	 WHERE id=? AND json_type(snapshot_json,'$.knowledge_points') IS NOT NULL`, created.ID).Scan(&persistedTopLevel); err != nil || persistedTopLevel != 0 {
		t.Fatal("resource summary was stored in the snapshot", err)
	}
	input.Version = created.Version
	input.Title = "再次编辑"
	updated, err := s.SaveQuestionResource(ctx, "admin", created.ID, input)
	if err != nil || updated.ID != created.ID || updated.Number != created.Number || updated.Title != input.Title {
		t.Fatal("editing changed the system identity or lost the edited title", err)
	}
	if _, err = s.ChangeTaxonomy(ctx, "admin", "tag", TaxonomyChange{Source: "数据归类", Target: "数据分类", Mode: "rename"}); err != nil {
		t.Fatal(err)
	}
	details, _, _, err := s.QuestionResourceDetails(ctx, created.ID)
	if err != nil || !reflect.DeepEqual(details.Config.Problems[0].Knowledge, []string{"数据分类"}) ||
		!reflect.DeepEqual(details.Knowledge, []string{"数据分类", "日志分析"}) {
		t.Fatal("taxonomy change missed resource problems", err)
	}
	private, err := s.ExportQuestionManifest(ctx, created.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	reimported, err := s.PreviewQuestionManifest(ctx, "", private)
	if err != nil || !reflect.DeepEqual(reimported.Content, details.QuestionResourceContent) ||
		!strings.Contains(string(private), "category: 安全/应用安全/WEB") || !strings.Contains(string(private), "schema_version: 2") || strings.Contains(string(private), "commons:") ||
		!strings.Contains(string(private), "difficulty: 5") || !strings.Contains(string(private), "difficulty: 2") {
		t.Fatal("full export did not round trip", err)
	}
	basic, err := s.ExportQuestionManifest(ctx, created.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"0012", "wp.docx", "tests/example.txt", "内部验证说明"} {
		if strings.Contains(string(basic), secret) {
			t.Fatal("basic export included protected data")
		}
	}
}

func TestQuestionManifestRejectsInvalidYAML(t *testing.T) {
	const base = "schema_version: 1\ngeneral:\n  name: Sample\n"
	for _, tt := range []struct {
		name, contents, message string
	}{
		{"missing block separator", base + "  background_description:|-\n  text\n", "第 4 行"},
		{"block indentation", base + "  background_description: |-\n  text\n", "块文本缩进"},
		{"duplicate key", base + "  name: PRIVATE-TEST-VALUE\n", "重复"},
		{"duplicate problem", base + "problems: [{id: X, name: One}, {id: x, name: Two}]", "编号缺失、重复或无效"},
		{"multiple docs", base + "---\nsecond: true", "一个 YAML 文档"},
		{"unsupported schema", strings.Replace(base, ": 1", ": 3", 1), "仅支持 schema_version: 1"},
		{"old version key", "version: 1\ngeneral: {name: Sample}", "顶层 version 已移除"},
		{"missing version", "general: {name: Sample}", "仅支持 schema_version: 1"},
		{"custom ID", base + "  id: PRIVATE-TEST-VALUE", "赛题编号由系统生成"},
		{"top-level knowledge", base + "  knowledge_points: []", "请填写各小题的 knowledge_points"},
		{"score", base + "problems: [{id: '001', name: One, score: 10}]", "创建竞赛时设置分值"},
		{"evaluation", base + "problems: [{id: '001', name: One, evaluation: {type: manual}}]", "答案填在 answer"},
		{"files alias", base + "problems: [{id: '001', name: One, files: []}]", "请使用 attachments"},
		{"unknown field", base + "future: true", "不支持字段 future"},
		{"missing name", "schema_version: 1\ngeneral: {}", "填写题名"},
		{"text difficulty code", base + "  difficulty: EASY", "general.difficulty 须填写整数难度编号或 null"},
		{"quoted difficulty number", base + "  difficulty: '1'", "general.difficulty 须填写整数难度编号或 null"},
		{"decimal subtask difficulty", base + "problems: [{id: '001', name: One, difficulty: 1.5}]", "problems[1].difficulty 须填写整数难度编号或 null"},
		{"unknown difficulty number", base + "  difficulty: 99", "难度编号 99 不存在"},
		{"absolute file", base + "attachments: [/tmp/secret]", "相对路径"},
		{"nested attachments", base + "attachments: {commons: [attachments/guide.txt]}", "顶层 attachments 须直接填写路径列表"},
		{"null attachments", base + "attachments: null", "顶层 attachments 须直接填写路径列表"},
		{"duplicate attachments", base + "attachments: []\nattachments: []", "字段名重复"},
		{"parent file", base + "writeup: {file: ../wp.docx}", "相对路径"},
		{"encoded path", base + "writeup: {file: '%2E%2E/wp.docx'}", "相对路径"},
		{"subtask container path", base + "problems: [{id: '001', name: One, containers: ['C:/tmp/example']}]", "相对路径"},
		{"anchor", base + "future: &value [a, b]", "锚点"},
		{"explicit tag", base + "future: !!str PRIVATE-TEST-VALUE", "显式标签"},
		{"wrong field type", base + "problems: [{id: '001', name: One, answer: [PRIVATE-TEST-VALUE]}]", "answer 字段类型"},
		{"unexpected null item", base + "problems: [null]", "列表项不能为空"},
		{"too deep", base + "future: " + strings.Repeat("[", 30) + "0" + strings.Repeat("]", 30), "层级过深"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseQuestionManifest([]byte(tt.contents), nil, nil)
			if err == nil || !strings.Contains(err.Error(), tt.message) || strings.Contains(err.Error(), "PRIVATE-TEST-VALUE") {
				t.Fatalf("unexpected error for %s: %v", tt.name, err)
			}
		})
	}
}

func TestQuestionManifestCustomDifficultyNumberRemainsStable(t *testing.T) {
	s, ctx := setup(t)
	if _, err := s.DB.Exec(`INSERT INTO legacy_difficulties VALUES('CUSTOM_B','原自定义'); INSERT INTO manifest_difficulty_numbers(number,code) VALUES(99,'CUSTOM_B')`); err != nil {
		t.Fatal(err)
	}
	const sample = "schema_version: 1\ngeneral: {name: Sample, difficulty: 99}"
	preview, err := s.PreviewQuestionManifest(ctx, "", []byte(sample))
	if err != nil || preview.Content.Difficulty != "CUSTOM_B" {
		t.Fatal(preview, err)
	}
	created, err := s.SaveQuestionResource(ctx, "admin", "", QuestionResourceInput{QuestionResourceContent: preview.Content})
	if err != nil {
		t.Fatal(err)
	}
	exported, err := s.ExportQuestionManifest(ctx, created.ID, false)
	if err != nil || !strings.Contains(string(exported), "difficulty: 99") || !strings.Contains(string(exported), "schema_version: 1") {
		t.Fatal(string(exported), err)
	}
	patch := "schema_version: 2\ngeneral: {name: Changed}\nproblems: [{id: '001', name: One, difficulty: 8}]"
	update, err := s.PreviewQuestionManifest(ctx, created.ID, []byte(patch))
	if err != nil || update.Content.Difficulty != "CUSTOM_B" || update.Content.Config.Problems[0].Difficulty != "HARD" {
		t.Fatal(update, err)
	}
	levels, err := s.QuestionManifestDifficulties(ctx)
	if err != nil || len(levels) != 9 {
		t.Fatal(levels, err)
	}
	for i, level := range levels {
		n := strconv.Itoa(i + 1)
		file := "schema_version: 2\ngeneral: {name: Sample, difficulty: " + n + "}\nproblems: [{id: '001', name: One, difficulty: " + n + "}]"
		p, err := s.PreviewQuestionManifest(ctx, "", []byte(file))
		if err != nil || p.Content.Difficulty != level.code || p.Content.Config.Problems[0].Difficulty != level.code || level.Number != int64(i+1) {
			t.Fatal(i, p, err)
		}
	}

}

func TestQuestionManifestUpdatePreservesOmittedFieldsAndClearsExplicitValues(t *testing.T) {
	current := QuestionResourceContent{
		Title: "Original", Description: "保留备注",
		Config: &QuestionResourceConfig{
			Attachments: []string{"docs/readme.txt"},
			Writeup:     ManifestWriteup{File: "private.docx", Note: "验证说明"},
			Problems: []ManifestProblem{
				{ID: "001", Name: "First", Answer: "old"},
				{ID: "002", Name: "Second", Answer: "delete with subtask"},
			},
		},
	}
	const update = `schema_version: 1
attachments: []
writeup: {file: null}
problems:
  - {id: '001', answer: ''}
  - {id: '003', name: 'New subtask'}
`
	got, err := parseQuestionManifest([]byte(update), nil, &current)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != current.Title || got.Description != current.Description || len(got.Config.Attachments) != 0 ||
		got.Config.Writeup.File != "" || got.Config.Writeup.Note != "验证说明" || len(got.Config.Problems) != 2 ||
		got.Config.Problems[0].Name != "First" || got.Config.Problems[0].Answer != "" || got.Config.Problems[1].ID != "003" {
		t.Fatal("update did not follow field and list replacement rules")
	}
	got, err = parseQuestionManifest([]byte("schema_version: 1\ngeneral: {name: New name}"), nil, &current)
	if err != nil || !reflect.DeepEqual(got.Config.Problems, current.Config.Problems) {
		t.Fatal("omitting problems removed saved subtasks", err)
	}
}
