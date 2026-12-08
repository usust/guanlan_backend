package competition

import (
	"archive/zip"
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestQuestionArchiveFileChecks(t *testing.T) {
	s, ctx := setup(t)
	const manifest = `schema_version: 1
general: {name: 资源检查}
attachments: [a.txt]
containers: [image.tar]
problems:
  - id: one
    name: 子题
    attachments: [a.txt]
    containers: [missing.tar]
writeup: {file: docs, test_files: [tests/check.txt]}
`
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, name := range []string{"info.yaml", "a.txt", "image.tar", "docs/", "tests/check.txt"} {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if name == "info.yaml" {
			if _, err := w.Write([]byte(manifest)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	preview, err := s.PreviewQuestionArchive(ctx, "", bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	files := preview.Archive.Files
	if len(files) != 6 || len(preview.Warnings) != 1 {
		t.Fatal("expected six file checks and an incomplete answer warning")
	}
	for i, want := range []bool{true, true, true, false, false, true} {
		if files[i].Exists != want {
			t.Fatalf("unexpected file result %+v", files[i])
		}
	}
}

func TestQuestionArchiveInvalidEntries(t *testing.T) {
	for _, tc := range []struct {
		name  string
		paths []string
		want  string
	}{
		{"no manifest", []string{"notes"}, "缺少"},
		{"ambiguous", []string{"info.yaml", "copy/info.yaml"}, "多个"},
		{"duplicate", []string{"info.yaml", "info.yaml"}, "重复"},
		{"unsafe", []string{"info.yaml", "../file"}, "路径"},
		{"conflict", []string{"info.yaml", "file/sub", "file"}, "冲突"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			z := zip.NewWriter(&buf)
			for _, name := range tc.paths {
				if _, err := z.Create(name); err != nil {
					t.Fatal(err)
				}
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			_, err := (&Service{}).PreviewQuestionArchive(context.Background(), "", bytes.NewReader(buf.Bytes()), int64(buf.Len()))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %s, got %v", tc.want, err)
			}
		})
	}
}
