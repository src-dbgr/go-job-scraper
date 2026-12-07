package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDotEnv(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	if err := loadDotEnv(filepath.Join(dir, "missing.env")); err != nil {
		t.Errorf("missing file: err = %v, want nil", err)
	}

	if err := loadDotEnv(write("bad.env", "FOO=\"unterminated\n")); err == nil {
		t.Error("syntax error: err = nil, want an error")
	}

	t.Setenv("JOBSCRAPER_DOTENV_TEST", "") // restored after the test
	if err := os.Unsetenv("JOBSCRAPER_DOTENV_TEST"); err != nil {
		t.Fatal(err)
	}
	if err := loadDotEnv(write("ok.env", "JOBSCRAPER_DOTENV_TEST=loaded\n")); err != nil {
		t.Fatalf("valid file: err = %v", err)
	}
	if got := os.Getenv("JOBSCRAPER_DOTENV_TEST"); got != "loaded" {
		t.Errorf("JOBSCRAPER_DOTENV_TEST = %q, want loaded", got)
	}
}
