package competition

import (
	"bytes"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
	"guanlan/internal/environment"
)

const questionManifestSchemaVersion = 2
const maxManifestNodes = 40000
const maxManifestDepth = 16
const maxResourceProblems = 100

// QuestionResourceConfig holds the configurable fields in a resource snapshot.
type QuestionResourceConfig struct {
	Author             string            `json:"author"`
	Tags               []string          `json:"tags"`
	Background         string            `json:"background_description"`
	Scenario           string            `json:"scenario_description"`
	Attachments        []string          `json:"attachments"`
	Containers         []string          `json:"containers"`
	Problems           []ManifestProblem `json:"problems"`
	Writeup            ManifestWriteup   `json:"writeup"`
	VersionDescription string            `json:"version_description"`
}

type manifestProblem[Difficulty any] struct {
	ID          string     `json:"id" yaml:"id"`
	Name        string     `json:"name" yaml:"name"`
	Description string     `json:"description" yaml:"description,omitempty"`
	Difficulty  Difficulty `json:"difficulty" yaml:"difficulty,omitempty"`
	Knowledge   []string   `json:"knowledge_points" yaml:"knowledge_points,omitempty"`
	Attachments []string   `json:"attachments" yaml:"attachments,omitempty"`
	Containers  []string   `json:"containers" yaml:"containers,omitempty"`
	Answer      string     `json:"answer" yaml:"answer,omitempty"`
}

// The resource API and snapshots use difficulty codes. YAML uses their numbers.
type ManifestProblem = manifestProblem[string]
type yamlManifestProblem = manifestProblem[*int64]

func withManifestDifficulty[From, To any](p manifestProblem[From], difficulty To) manifestProblem[To] {
	return manifestProblem[To]{
		ID: p.ID, Name: p.Name, Description: p.Description, Difficulty: difficulty,
		Knowledge: p.Knowledge, Attachments: p.Attachments, Containers: p.Containers, Answer: p.Answer,
	}
}

type ManifestWriteup struct {
	File      string   `json:"file" yaml:"file,omitempty"`
	TestFiles []string `json:"test_files" yaml:"test_files,omitempty"`
	Note      string   `json:"note" yaml:"note,omitempty"`
}

type questionManifest struct {
	SchemaVersion int                   `yaml:"schema_version"`
	General       manifestGeneral       `yaml:"general"`
	Storage       manifestStorage       `yaml:"storage,omitempty"`
	Attachments   []string              `yaml:"attachments,omitempty"`
	Containers    []string              `yaml:"containers,omitempty"`
	Problems      []yamlManifestProblem `yaml:"problems,omitempty"`
	Writeup       ManifestWriteup       `yaml:"writeup,omitempty"`
}

type manifestGeneral struct {
	Name               string   `yaml:"name"`
	Note               string   `yaml:"note,omitempty"`
	Category           string   `yaml:"category,omitempty"`
	Difficulty         *int64   `yaml:"difficulty,omitempty"`
	Author             string   `yaml:"author,omitempty"`
	Tags               []string `yaml:"tags,omitempty"`
	Version            string   `yaml:"version,omitempty"`
	VersionDescription string   `yaml:"version_description,omitempty"`
	Background         string   `yaml:"background_description,omitempty"`
	Scenario           string   `yaml:"scenario_description,omitempty"`
}

type manifestStorage struct {
	Locations []string `yaml:"locations,omitempty"`
}

var (
	manifestLine     = regexp.MustCompile(`line [0-9]+`)
	badBlockKey      = regexp.MustCompile(`^[ \t]*(?:background_description|scenario_description|description):[|>]`)
	problemIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,119}$`)
	safeYAMLKey      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)
)

func parseQuestionManifest(data []byte, difficulties manifestDifficulties, current *QuestionResourceContent) (QuestionResourceContent, error) {
	var content QuestionResourceContent
	if len(data) == 0 || !utf8.Valid(data) {
		return content, invalid("请选择 UTF-8 编码的非空 YAML 文件")
	}
	d := yaml.NewDecoder(bytes.NewReader(data))
	var doc, extra yaml.Node
	if err := d.Decode(&doc); err != nil {
		for index, line := range bytes.Split(data, []byte("\n")) {
			if badBlockKey.Match(line) {
				return content, invalid(fmt.Sprintf("YAML 第 %d 行的块文本标记前缺少空格，请写成“: |-”，并将正文缩进到字段下一级", index+1))
			}
		}
		where := strings.TrimPrefix(manifestLine.FindString(err.Error()), "line ")
		if where != "" {
			where = "（请检查第 " + where + " 行及其上一行）"
		}
		return content, invalid("YAML 语法错误" + where + "。请检查冒号后的空格、列表层级和块文本缩进")
	}
	if d.Decode(&extra) != io.EOF {
		return content, invalid("配置文件只允许一个 YAML 文档")
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return content, invalid("YAML 顶层须为包含 general 的映射")
	}
	root := doc.Content[0]
	var count int
	if err := validateManifestTree(root, 1, &count); err != nil {
		return content, err
	}
	var m questionManifest
	if err := checkManifestShape(root, reflect.TypeOf(m), ""); err != nil {
		return content, err
	}
	if err := root.Decode(&m); err != nil {
		return content, invalid("YAML 字段值无效，请检查数字范围和配置格式")
	}
	if m.SchemaVersion != 1 && m.SchemaVersion != questionManifestSchemaVersion {
		return content, invalid("配置格式仅支持 schema_version: 1 或 2，请重新下载模板")
	}
	inputLevels := difficulties.forSchema(m.SchemaVersion)
	if current != nil && m.SchemaVersion == questionManifestSchemaVersion {
		// Merge using stable IDs so omitted fields can still refer to archived levels.
		if err := translateManifestRanks(root, m, inputLevels, difficulties); err != nil {
			return content, err
		}
	} else {
		difficulties = inputLevels
	}
	if current != nil {
		base, err := buildQuestionManifest(*current, true, difficulties, m.SchemaVersion)
		if err != nil {
			return content, err
		}
		var merged yaml.Node
		if err = merged.Encode(base); err != nil {
			return content, err
		}
		mergeManifestFields(&merged, root, true)
		m = questionManifest{}
		if err = merged.Decode(&m); err != nil {
			return content, invalid("YAML 更新字段值无效")
		}
	}

	g := m.General
	difficulty, err := difficulties.code("general.difficulty", g.Difficulty)
	if err != nil {
		return content, err
	}
	var problems []ManifestProblem
	for i, p := range m.Problems {
		code, err := difficulties.code(fmt.Sprintf("problems[%d].difficulty", i+1), p.Difficulty)
		if err != nil {
			return content, err
		}
		problems = append(problems, withManifestDifficulty(p, code))
	}
	content = QuestionResourceContent{
		Title: g.Name, Description: g.Note, Locations: m.Storage.Locations, Category: g.Category,
		Difficulty: difficulty, VersionLabel: g.Version,
		Config: &QuestionResourceConfig{
			Author: g.Author, Tags: g.Tags, Background: g.Background, Scenario: g.Scenario,
			Attachments: m.Attachments, Containers: m.Containers, Problems: problems,
			Writeup: m.Writeup, VersionDescription: g.VersionDescription,
		},
	}
	if err := content.normalize(); err != nil {
		return content, err
	}
	return content, nil
}

// Lists supplied by the upload replace their previous membership and order.
// A supplied subtask can still inherit omitted fields from the same subtask ID.
func translateManifestRanks(root *yaml.Node, input questionManifest, ranked, stable manifestDifficulties) error {
	translate := func(mapping *yaml.Node, field string, rank *int64) error {
		if rank == nil {
			return nil
		}
		code, err := ranked.code(field, rank)
		if err != nil {
			return err
		}
		number, err := stable.number(field, code)
		if err != nil {
			return err
		}
		return mapping.Content[manifestFieldIndex(mapping, "difficulty")].Encode(*number)
	}
	if i := manifestFieldIndex(root, "general"); i >= 0 {
		if err := translate(root.Content[i], "general.difficulty", input.General.Difficulty); err != nil {
			return err
		}
	}
	if i := manifestFieldIndex(root, "problems"); i >= 0 {
		for j, p := range input.Problems {
			if err := translate(root.Content[i].Content[j], fmt.Sprintf("problems[%d].difficulty", j+1), p.Difficulty); err != nil {
				return err
			}
		}
	}
	return nil
}

func mergeManifestFields(base, update *yaml.Node, topLevel bool) {
	for i := 0; i < len(update.Content); i += 2 {
		key, value := update.Content[i], update.Content[i+1]
		index := manifestFieldIndex(base, key.Value)
		if index < 0 {
			base.Content = append(base.Content, key, value)
			continue
		}
		previous := base.Content[index]
		switch {
		case previous.Kind == yaml.MappingNode && value.Kind == yaml.MappingNode:
			mergeManifestFields(previous, value, false)
		case topLevel && key.Value == "problems" && previous.Kind == yaml.SequenceNode && value.Kind == yaml.SequenceNode:
			mergeManifestProblems(previous, value)
		default:
			base.Content[index] = value
		}
	}
}

func manifestFieldIndex(mapping *yaml.Node, name string) int {
	for i := 0; i < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == name {
			return i + 1
		}
	}
	return -1
}

func mergeManifestProblems(previous, update *yaml.Node) {
	byID := make(map[string]*yaml.Node, len(previous.Content))
	for _, p := range previous.Content {
		if i := manifestFieldIndex(p, "id"); i >= 0 {
			byID[strings.ToLower(strings.TrimSpace(p.Content[i].Value))] = p
		}
	}
	for i, p := range update.Content {
		if field := manifestFieldIndex(p, "id"); field >= 0 {
			if existing := byID[strings.ToLower(strings.TrimSpace(p.Content[field].Value))]; existing != nil {
				// Give each entry its own fields even if the upload repeats an ID.
				// Validation rejects duplicate IDs after the merge.
				merged := *existing
				merged.Content = append([]*yaml.Node(nil), existing.Content...)
				mergeManifestFields(&merged, p, false)
				update.Content[i] = &merged
			}
		}
	}
	previous.Content = update.Content
}

func validateManifestTree(n *yaml.Node, depth int, count *int) error {
	*count += 1
	if depth > maxManifestDepth || *count > maxManifestNodes {
		return invalid("YAML 配置层级过深或节点过多")
	}
	if n.Anchor != "" || n.Kind == yaml.AliasNode || n.Style&yaml.TaggedStyle != 0 {
		return invalid(fmt.Sprintf("YAML 第 %d 行使用了锚点、别名或显式标签，请展开后重试", n.Line))
	}
	if n.Kind == yaml.MappingNode {
		keys := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Value == "<<" || keys[key.Value] {
				return invalid(fmt.Sprintf("YAML 第 %d 行字段名重复或无效，请使用唯一的文本字段名", key.Line))
			}
			keys[key.Value] = true
		}
	}
	for _, child := range n.Content {
		if err := validateManifestTree(child, depth+1, count); err != nil {
			return err
		}
	}
	return nil
}

// Check node types before decoding to avoid YAML's implicit coercions and
// reject unsupported fields without printing configured values.
func checkManifestShape(n *yaml.Node, t reflect.Type, field string) error {
	if field == ".attachments" && n.Kind != yaml.SequenceNode {
		return invalid(fmt.Sprintf("YAML 第 %d 行的顶层 attachments 须直接填写路径列表，例如 attachments: []", n.Line))
	}
	if n.Tag == "!!null" {
		return nil
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		if n.Kind == yaml.MappingNode {
			for i := 0; i < len(n.Content); i += 2 {
				key, value := n.Content[i], n.Content[i+1]
				if err := checkManifestField(t, field, key, value); err != nil {
					return err
				}
			}
			return nil
		}
	case reflect.Slice:
		if n.Kind == yaml.SequenceNode {
			for i, child := range n.Content {
				if child.Tag == "!!null" {
					return invalid(fmt.Sprintf("YAML 第 %d 行的 %s 列表项不能为空", child.Line, strings.TrimPrefix(field, ".")))
				}
				if err := checkManifestShape(child, t.Elem(), fmt.Sprintf("%s[%d]", field, i+1)); err != nil {
					return err
				}
			}
			return nil
		}
	case reflect.String:
		if n.Tag == "!!str" {
			return nil
		}
	case reflect.Int, reflect.Int64:
		if n.Tag == "!!int" {
			return nil
		}
	}
	if strings.HasSuffix(field, ".difficulty") {
		return invalid(fmt.Sprintf("YAML 第 %d 行的 %s 须填写整数难度编号或 null", n.Line, strings.TrimPrefix(field, ".")))
	}
	return invalid(fmt.Sprintf("YAML 第 %d 行的 %s 字段类型不正确，请检查文本、数字、对象或列表格式", n.Line, strings.TrimPrefix(field, ".")))
}

func checkManifestField(t reflect.Type, field string, key, value *yaml.Node) error {
	path := strings.TrimPrefix(field+"."+key.Value, ".")
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == key.Value {
			return checkManifestShape(value, f.Type, field+"."+name)
		}
	}

	hint := "存在不支持的字段，请使用最新模板"
	switch {
	case path == "version":
		hint = fmt.Sprintf("顶层 version 已移除，请使用 schema_version: %d", questionManifestSchemaVersion)
	case path == "general.id":
		hint = "general.id 已移除，赛题编号由系统生成"
	case path == "general.knowledge_points":
		hint = "general.knowledge_points 已移除，请填写各小题的 knowledge_points"
	case t == reflect.TypeOf(yamlManifestProblem{}) && key.Value == "score":
		hint = "子题 score 已移除，请在创建竞赛时设置分值"
	case t == reflect.TypeOf(yamlManifestProblem{}) && key.Value == "evaluation":
		hint = "子题 evaluation 已移除，答案填在 answer"
	case t == reflect.TypeOf(yamlManifestProblem{}) && key.Value == "files":
		hint = "子题 files 已移除，请使用 attachments"
	case safeYAMLKey.MatchString(key.Value):
		hint = fmt.Sprintf("不支持字段 %s，请使用最新模板", path)
	}
	return invalid(fmt.Sprintf("YAML 第 %d 行%s", key.Line, hint))
}

func (x *QuestionResourceConfig) validate() error {
	x.Author = strings.TrimSpace(x.Author)
	if utf8.RuneCountInString(x.Author) > 200 || len(x.Background) > 24000 || len(x.Scenario) > 24000 ||
		len(x.VersionDescription) > 8000 || len(x.Writeup.Note) > 8000 {
		return invalid("出题人最多 200 字，背景与场景各最多 24000 字节，版本与验证说明各最多 8000 字节")
	}
	if err := validateManifestTexts("标签", x.Tags, 30, 120); err != nil {
		return err
	}
	if len(x.Problems) > maxResourceProblems {
		return invalid("每道赛题最多登记 100 道子题")
	}
	if err := validateManifestPaths("公共附件、容器、题解或测试文件", x.Attachments, x.Containers, x.Writeup.TestFiles, optionalManifestPath(x.Writeup.File)); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i := range x.Problems {
		p := &x.Problems[i]
		p.ID = strings.TrimSpace(p.ID)
		p.Name = strings.TrimSpace(p.Name)
		field := fmt.Sprintf("子题 %d", i+1)
		if !problemIDPattern.MatchString(p.ID) || seen[strings.ToLower(p.ID)] {
			return invalid(field + "的编号缺失、重复或无效，请使用唯一的字母数字编号，可包含点、下划线和连字符")
		}
		seen[strings.ToLower(p.ID)] = true
		if p.Name == "" || utf8.RuneCountInString(p.Name) > 200 || len(p.Description) > 24000 || len(p.Answer) > 8000 {
			return invalid(field + "须填写名称，且须检查名称、描述、答案长度")
		}
		if err := validateManifestTexts(field+"的知识点", p.Knowledge, 20, 256); err != nil {
			return err
		}
		if err := validateManifestPaths(field+"的附件或容器", p.Attachments, p.Containers); err != nil {
			return err
		}
	}
	return nil
}

func validateManifestTexts(field string, values []string, limit, size int) error {
	if len(values) > limit {
		return invalid(fmt.Sprintf("%s最多登记 %d 项", field, limit))
	}
	for _, value := range values {
		if strings.TrimSpace(value) == "" || len(value) > size {
			return invalid(fmt.Sprintf("%s的列表项不能为空，且最多 %d 字节", field, size))
		}
	}
	return nil
}

func optionalManifestPath(value string) []string {
	if value == "" {
		return nil
	}
	return []string{value}
}

func validateManifestPaths(field string, lists ...[]string) error {
	for _, values := range lists {
		if len(values) > 50 {
			return invalid(field + "的每类资源最多登记 50 项")
		}
		for _, value := range values {
			if !environment.CleanFile(value) || value == "." || len(value) > 1024 ||
				value != strings.TrimSpace(value) || strings.Contains(value, "%") ||
				strings.ContainsFunc(value, unicode.IsControl) {
				return invalid(field + "必须使用 YAML 目录内的相对路径，不能包含网址、绝对路径、上级目录或转义字符")
			}
		}
	}
	return nil
}

func marshalQuestionManifest(x QuestionResourceContent, private bool, difficulties manifestDifficulties) ([]byte, error) {
	version := questionManifestSchemaVersion
	// Old resources can retain a custom difficulty without a numeric rank.
	for _, level := range difficulties {
		if level.rank != 0 {
			continue
		}
		if level.code == x.Difficulty {
			version = 1
			break
		}
		if x.Config != nil && slices.ContainsFunc(x.Config.Problems, func(p ManifestProblem) bool { return p.Difficulty == level.code }) {
			version = 1
			break
		}
	}
	m, err := buildQuestionManifest(x, private, difficulties.forSchema(version), version)
	if err != nil {
		return nil, err
	}
	return yaml.Marshal(m)
}

func buildQuestionManifest(x QuestionResourceContent, private bool, difficulties manifestDifficulties, version int) (questionManifest, error) {
	difficulty, err := difficulties.number("general.difficulty", x.Difficulty)
	if err != nil {
		return questionManifest{}, err
	}
	m := questionManifest{
		SchemaVersion: version, Storage: manifestStorage{Locations: x.Locations},
		General: manifestGeneral{Name: x.Title, Note: x.Description, Category: x.Category,
			Difficulty: difficulty, Version: x.VersionLabel},
	}
	if c := x.Config; c != nil {
		m.General.Author, m.General.Tags = c.Author, c.Tags
		m.General.Background, m.General.Scenario = c.Background, c.Scenario
		m.General.VersionDescription = c.VersionDescription
		m.Attachments, m.Containers = c.Attachments, c.Containers
		for i, p := range c.Problems {
			number, err := difficulties.number(fmt.Sprintf("problems[%d].difficulty", i+1), p.Difficulty)
			if err != nil {
				return questionManifest{}, err
			}
			if !private {
				p.Answer = ""
			}
			m.Problems = append(m.Problems, withManifestDifficulty(p, number))
		}
		if private {
			m.Writeup = c.Writeup
		}
	}
	return m, nil
}
