package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillsInstall(t *testing.T) {
	t.Parallel()
	// Keep the command's working directory and environment private to this test.
	if os.Getenv("PORCUPINE_SKILL_FIXTURE") != "1" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSkillsInstall$")
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "PORCUPINE_SKILL_FIXTURE=1", "PORCUPINE_API_KEY=unused", "PORCUPINE_URL=invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("skill fixture: %v\n%s", err, out)
		}
		return
	}
	run := func(extra ...string) error {
		return newApp().Run(t.Context(), append([]string{"porcupine", "skills", "install"}, extra...))
	}
	if run("unexpected") == nil {
		t.Fatal("accepted a positional argument")
	}
	for range 2 {
		if err := run(); err != nil {
			t.Fatal(err)
		}
	}
	agents := filepath.Join(".agents", "skills", "porcupine", "SKILL.md")
	claude := filepath.Join(".claude", "skills", "porcupine", "SKILL.md")
	for _, path := range []string{agents, claude} {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, bundledSkill()) || !strings.Contains(string(got), "Bundled with Porcupine CLI "+version+".") || bytes.Contains(got, []byte("{{VERSION}}")) {
			t.Fatalf("invalid installed skill at %s: %v", path, err)
		}
	}
	if err := os.Remove(agents); err != nil {
		t.Fatal(err)
	}
	edited := strings.ReplaceAll(skillTemplate, "{{VERSION}}", "1.2.3. Local edit")
	if err := os.WriteFile(claude, []byte(edited), 0644); err != nil {
		t.Fatal(err)
	}
	if run() == nil {
		t.Fatal("accepted edits")
	}
	if got, err := os.ReadFile(claude); err != nil || string(got) != edited {
		t.Fatal("changed local edits")
	}
	if _, err := os.Stat(agents); !os.IsNotExist(err) {
		t.Fatal("partially installed skill")
	}
	old := strings.ReplaceAll(skillTemplate, "{{VERSION}}", "0.1.2")
	if err := os.WriteFile(claude, []byte(old), 0644); err != nil {
		t.Fatal(err)
	}
	if err := (projectSetup{}).skills(".", false, nil); err != nil {
		t.Fatal(err)
	}
	state := projectSetup{Project: "example", Origin: cloudOrigin}
	if err := state.skills(".", true, nil); err != nil {
		t.Fatal(err)
	}
	if run() == nil {
		t.Fatal("accepted scoped skills")
	}
	for _, path := range []string{agents, claude} {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, state.skill()) {
			t.Fatalf("expected project skill at %s", path)
		}
	}
}

func TestSkillsRejectSymlinks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, bundledSkill(), 0644); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(dir, ".agents", "skills", "porcupine")
	if err := os.MkdirAll(parent, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(parent, "SKILL.md")); err != nil {
		t.Skip(err)
	}
	if err := syncSkills(dir, bundledSkill(), true, nil); err == nil {
		t.Fatal("followed symlink to skill")
	}
}
