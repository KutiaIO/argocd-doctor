package report

import (
	"regexp"
	"strings"
	"testing"
)

var escapes = regexp.MustCompile(`\x1b\[\d+m`)

const suggestion = `# argocd-cm. Add this entry: it is new
data:
  controller.status.processors: "40"
  timeout.reconciliation: 300s
  resource.exclusions: |
    - apiGroups:
        - "example.com"
      clusters:
        - "https://10.0.0.1:6443"
    jqPathExpressions:
      - .metadata.annotations["a: b"]
      - /spec/replicas # the field
  "quoted: key": 'it''s # not a comment'
---
spec:
  replicas: 3
  on: true
  syncOptions:
    - RespectIgnoreDifferences=true
`

func TestYAMLBlockColors(t *testing.T) {
	got := colors.yamlBlock(suggestion)
	named := strings.NewReplacer(colors.cyan, "<key>", colors.green, "<str>", colors.yellow, "<lit>", colors.dim, "<dim>", colors.reset, "</>").Replace(got)
	for _, want := range []string{
		"<dim>```yaml</>\n<dim># argocd-cm. Add this entry: it is new</>\n<key>data</>:\n",
		"\n  <key>controller.status.processors</>: <str>\"40\"</>\n",
		"\n  <key>timeout.reconciliation</>: <str>300s</>\n",
		"\n  <key>resource.exclusions</>: |\n    - <key>apiGroups</>:\n        - <str>\"example.com\"</>\n",
		"\n        - <str>\"https://10.0.0.1:6443\"</>\n",
		"\n      - <str>/spec/replicas</><dim> # the field</>\n",
		"\n  <key>\"quoted: key\"</>: <str>'it''s # not a comment'</>\n---\n",
		"\n  <key>replicas</>: <lit>3</>\n  <key>on</>: <lit>true</>\n",
		"\n    - <str>RespectIgnoreDifferences=true</>\n<dim>```</>",
	} {
		if !strings.Contains(named, want) {
			t.Errorf("missing %q in:\n%s", want, named)
		}
	}
}

// The text that people copy must be the same with and without color.
func TestYAMLBlockKeepsText(t *testing.T) {
	want := "```yaml\n" + suggestion + "```"
	if got := (style{}).yamlBlock(suggestion); got != want {
		t.Errorf("without color: %q", got)
	}
	if got := escapes.ReplaceAllString(colors.yamlBlock(suggestion), ""); got != want {
		t.Errorf("with color: %q", got)
	}
}

func TestYAMLBlockIsSafe(t *testing.T) {
	for _, st := range []style{{}, colors} {
		got := escapes.ReplaceAllString(st.yamlBlock("name: a\x1b]0;evil\x07b\n```\n: [\n- \"open\n"), "")
		if strings.ContainsAny(got, "\x1b\x07") || strings.Count(got, "```") != 2 {
			t.Errorf("unsafe block: %q", got)
		}
	}
}
