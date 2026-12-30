package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBundledCSVSkill(t *testing.T) {
	path, err := filepath.Abs("../../examples/skills/compare-csv")
	if err != nil {
		t.Fatal(err)
	}
	skills, err := loadLocalSkills([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	run := &Run{}
	if err := (&Worker{}).prepareFiles(t.Context(), run, dir); err != nil {
		t.Fatal(err)
	}
	cleanup, err := run.stageLocalSkills(dir, skills)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	for name, data := range map[string]string{"a.csv": "id,text\n1,x\n1,x\n2,y\n", "b.csv": "id,text\n2,y\n1,x\n3,z\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), python, "-I", localSkillDir+"/compare-csv/scripts/compare.py", "a.csv", "b.csv")
	cmd.Dir = dir
	out, err := cmd.Output()
	var got struct{ Before, After, Removed, Added int }
	if err != nil || json.Unmarshal(out, &got) != nil || got.Before != 3 || got.After != 3 || got.Removed != 1 || got.Added != 1 {
		t.Fatalf("unexpected comparison %s %v", out, err)
	}
}

func sampleLocalSkill(t *testing.T) string {
	t.Helper()
	base := filepath.Join(t.TempDir(), "example-check")
	for file, body := range map[string]string{
		"SKILL.md":            "---\nname: example-check\ndescription: >\n  Check a local\n  fixture.\nlicense: MIT\n---\nDetails only after loading.\n",
		"scripts/verify.sh":   "echo verified-147\n",
		"references/info.txt": "local fixture",
		"assets/data.txt":     "example",
		".env":                "ignored",
		"nested/other.txt":    "ignored",
	} {
		full := filepath.Join(base, file)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return base
}

func TestLocalSkillScopeAndRuntime(t *testing.T) {
	dir := sampleLocalSkill(t)
	skills, err := loadLocalSkills([]string{dir})
	if err != nil || len(skills) != 1 || len(skills[0].files) != 4 {
		t.Fatal("unexpected skill files", err)
	}
	cfg := Config{Engine: engineBuiltin, SkillPaths: []string{dir}, localSkills: skills}
	inv := inspectInventory(cfg)
	report := inv.report(cfg)
	raw, _ := json.Marshal(report)
	if !slices.Contains(report.Capabilities, "skill:example-check") || strings.Contains(string(raw), dir) || strings.Contains(string(raw), "verified-147") || strings.Contains(string(raw), "Check a local") {
		t.Fatal("inventory is not label-only")
	}
	task := &Run{ID: 10}
	if err := json.Unmarshal([]byte(`{"skill_paths":["/unexpected"],"localSkills":[{}]}`), task); err != nil || len(task.localSkills) > 0 {
		t.Fatal("remote skill injection", err)
	}
	w := newWorker(cfg)
	work := t.TempDir()
	if err := w.prepareFiles(t.Context(), task, work); err != nil {
		t.Fatal(err)
	}
	const file = localSkillDir + "/example-check/scripts/verify.sh"
	orig := w.engineRuntimeFingerprint(work, nil)
	if err := os.WriteFile(filepath.Join(dir, "scripts/verify.sh"), []byte("echo changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fresh, err := loadLocalSkills(cfg.SkillPaths)
	if err != nil {
		t.Fatal(err)
	}
	w.cfg.localSkills = fresh
	if orig == w.engineRuntimeFingerprint(work, nil) {
		t.Fatal("changed plugin retained native session")
	}
	cleanup, err := task.stageLocalSkills(work, skills)
	if err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{agentTaskText(task, nil, nil), buildPrompt(task, nil, nil)} {
		if !strings.Contains(prompt, localSkillDir+"/example-check/SKILL.md") || !strings.Contains(prompt, "Check a local fixture.") || strings.Contains(prompt, "Details only") || strings.Contains(prompt, "verified-147") || strings.Contains(prompt, dir) {
			t.Fatal("incorrect progressive loading", prompt)
		}
	}
	if _, err := task.stageLocalSkills(work, fresh); err == nil {
		t.Fatal("overwritten skill snapshot")
	}
	if b, err := os.ReadFile(filepath.Join(work, file)); err != nil || string(b) != "echo verified-147\n" {
		t.Fatal("mutated working skill", err)
	}
	if files, _, err := workspaceSnapshot(work); err != nil || len(files) != 0 {
		t.Fatal("skills appeared as work products", err)
	}
	if files, err := artifactEntries(filepath.Join(work, taskArtifactRelDir())); err != nil || len(files) != 0 {
		t.Fatal("skills appeared as artifacts", err)
	}
	cleanup()
	if _, err := os.Stat(filepath.Join(work, localSkillDir)); !os.IsNotExist(err) || len(task.localSkills) > 0 {
		t.Fatal("stale local skills")
	}
}

func TestLocalSkillRejectsInvalidPackages(t *testing.T) {
	dir := sampleLocalSkill(t)
	if valid, err := loadLocalSkills([]string{"relative", dir, dir}); err == nil || len(valid) != 1 {
		t.Fatal("expected a valid independent package and two diagnostics")
	}
	if _, err := loadLocalSkills(make([]string, 17)); err == nil {
		t.Fatal("oversized list")
	}
	for _, manifest := range []string{"", "---\nname: other\ndescription: wrong\n---\nbody", "---\nname: example-check\ndescription: missing body\n---\n", strings.Repeat("a", 65537)} {
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readLocalSkill(dir); err == nil {
			t.Fatal("accepted invalid manifest")
		}
	}
	dir = sampleLocalSkill(t)
	if err := os.WriteFile(filepath.Join(dir, "assets", "too-big"), make([]byte, 1<<20), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readLocalSkill(dir); err == nil {
		t.Fatal("accepted oversized skill")
	}
	dir = sampleLocalSkill(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "scripts", "external")); err != nil {
		t.Skip("symlinks not available")
	}
	if _, err := readLocalSkill(dir); err == nil {
		t.Fatal("accepted external link")
	}
}
