package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDockerAutoStartConfig(t *testing.T) {
	for _, tc := range []struct {
		line    string
		want    bool
		invalid bool
	}{
		{},
		{line: "docker_auto_start = true", want: true},
		{line: "docker_auto_start = false"},
		{line: "docker_auto_start = enabled", invalid: true},
	} {
		file := filepath.Join(t.TempDir(), "config.ini")
		if err := os.WriteFile(file, []byte("[guanlan]\n"+tc.line+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadConfig(file)
		if (err != nil) != tc.invalid || cfg.DockerAutoStart != tc.want {
			t.Errorf("%q: enabled=%t, error=%v", tc.line, cfg.DockerAutoStart, err)
		}
	}
}

func TestBrandRenameKeepsConfiguredDataRoot(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"HOME", "AppData", "XDG_CONFIG_HOME"} {
		t.Setenv(name, home)
	}
	for _, name := range []string{"HUASHAN_ROOT", "GUANLAN_ROOT", "HUASHAN_ADMIN_PASSWORD", "GUANLAN_ADMIN_PASSWORD"} {
		t.Setenv(name, "")
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	check := func(section, wantRoot, wantPassword string) {
		t.Helper()
		file := filepath.Join(home, "config.ini")
		if err := os.WriteFile(file, []byte(section+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadConfig(file)
		if err != nil || cfg.Root != wantRoot || cfg.Password != wantPassword {
			t.Fatalf("section %s: root %q, password matches %t, error %v", section, cfg.Root, cfg.Password == wantPassword, err)
		}
	}
	check("[guanlan]", filepath.Join(dir, "Guanlan"), "")
	legacy := filepath.Join(dir, "Huashan")
	if err := os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, ".huashan-root.json"), []byte(`{"platform_id":"existing"}`), 0600); err != nil {
		t.Fatal(err)
	}
	check("[huashan]", legacy, "")
	t.Setenv("HUASHAN_ROOT", filepath.Join(home, "configured"))
	t.Setenv("HUASHAN_ADMIN_PASSWORD", "legacy-test-value")
	check("[guanlan]", filepath.Join(home, "configured"), "legacy-test-value")
	t.Setenv("GUANLAN_ROOT", filepath.Join(home, "selected"))
	t.Setenv("GUANLAN_ADMIN_PASSWORD", "current-test-value")
	check("[guanlan]", filepath.Join(home, "selected"), "current-test-value")
}
