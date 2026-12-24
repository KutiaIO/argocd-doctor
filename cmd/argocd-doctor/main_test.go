package main

import (
	"net/http"
	"net/http/httptest"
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
		{[]string{"scan", "--output", "xml"}, "--output must be text, json or prompt"},
		{[]string{"compare", "a.json", "b.json", "--output", "prompt"}, "--output must be text or json"},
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

// fakeCluster has one Argo CD without Applications, metrics or logs.
func fakeCluster(t *testing.T) (kubeconfig, address string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/namespaces/argocd/pods") && strings.Contains(r.URL.Query().Get("labelSelector"), "controller"):
			w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"controller-0","namespace":"argocd"},` +
				`"spec":{"containers":[{"name":"application-controller","image":"argocd:v3.6.7"}]},"status":{"phase":"Running"}}]}`))
		case strings.HasSuffix(r.URL.Path, "/applications"):
			w.Write([]byte(`{"kind":"ApplicationList","apiVersion":"argoproj.io/v1alpha1","items":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}
	}))
	t.Cleanup(server.Close)
	kubeconfig = filepath.Join(t.TempDir(), "config")
	config := `{"apiVersion":"v1","kind":"Config","current-context":"prod","clusters":[{"name":"c","cluster":{"server":"` + server.URL + `"}}],` +
		`"contexts":[{"name":"prod","context":{"cluster":"c","user":"u"}}],"users":[{"name":"u","user":{}}]}`
	if err := os.WriteFile(kubeconfig, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return kubeconfig, server.URL
}

func TestScanPrompt(t *testing.T) {
	kubeconfig, address := fakeCluster(t)
	scan := func(args ...string) (stdout, stderr string) {
		t.Helper()
		var out, errOut strings.Builder
		cmd := newRootCommand()
		cmd.SetArgs(append([]string{"scan", "--kubeconfig", kubeconfig, "--prometheus-url", address}, args...))
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return out.String(), errOut.String()
	}

	out, errOut := scan("--output", "prompt")
	if !strings.HasPrefix(out, "You are helping") || !strings.Contains(out, "**Context:** prod") || !strings.Contains(out, "SKIPPED") {
		t.Errorf("got:\n%s", out)
	}
	if strings.Contains(out, promptWarning) || !strings.Contains(errOut, promptWarning) {
		t.Errorf("the warning must go to stderr only:\n%s", errOut)
	}
	if out, errOut := scan("--output", "prompt", "--anonymize"); !strings.Contains(out, "placeholders") || strings.Contains(errOut, promptWarning) {
		t.Errorf("anonymized:\n%s\n%s", errOut, out)
	}
	if _, errOut := scan(); strings.Contains(errOut, promptWarning) {
		t.Errorf("text output has the prompt warning:\n%s", errOut)
	}
}
