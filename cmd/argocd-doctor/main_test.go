package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func run(args ...string) (string, error) {
	var out strings.Builder
	cmd := newRootCommand()
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err := cmd.Execute()
	return out.String(), err
}

func TestInvalidFlags(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"scan", "--output", "xml"}, "--output"},
		{[]string{"scan", "--fail-on", "critical"}, "--fail-on"},
		{[]string{"scan", "--inspect-duration", "10s"}, "need --inspect"},
		{[]string{"scan", "--inspect", "--inspect-context", "prod"}, "CLUSTER=CONTEXT"},
		{[]string{"compare", "one.json"}, "2 arg"},
	} {
		if _, err := run(c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.args, err)
		}
	}
}

func TestCompareCommand(t *testing.T) {
	dir := t.TempDir()
	write := func(name, status, findings string) string {
		path := filepath.Join(dir, name)
		doc := `{"schemaVersion":1,"generatedAt":"2026-01-01T00:00:00Z","context":"prod","rules":[{"id":"1","status":"` + status + `","findings":[` + findings + `]}]}`
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	before := write("before.json", "problems", `{"subject":"Pod","severity":"high","title":"Pod is noisy"}`)
	after := write("after.json", "ok", "")
	markdown := filepath.Join(dir, "out.md")
	out, err := run("compare", before, after, "--markdown", markdown)
	if err != nil || !strings.Contains(out, "1 resolved, 0 still there, 0 new") {
		t.Errorf("%v:\n%s", err, out)
	}
	if data, err := os.ReadFile(markdown); err != nil || !strings.Contains(string(data), "## Resolved (1)") {
		t.Errorf("%v:\n%s", err, data)
	}
	if out, err := run("compare", before, after, "-o", "json"); err != nil || !strings.Contains(out, `"state": "resolved"`) {
		t.Errorf("%v:\n%s", err, out)
	}
}
