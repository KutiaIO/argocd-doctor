package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/KutiaIO/argocd-doctor/internal/collect"
	"github.com/KutiaIO/argocd-doctor/internal/rules"
	"github.com/KutiaIO/argocd-doctor/internal/scan"
)

type call struct {
	opts      collect.Options
	anonymize bool
}

func connect(t *testing.T, anonymize bool, scanErr error) (*mcp.ClientSession, *[]call) {
	t.Helper()
	calls := &[]call{}
	run := func(_ context.Context, o collect.Options, a bool) (*scan.Report, error) {
		*calls = append(*calls, call{o, a})
		if scanErr != nil {
			return nil, scanErr
		}
		return &scan.Report{Context: "prod", Anonymized: a, Rules: []rules.Result{{ID: "1", Name: "Noisy resource", Status: rules.OK}}}, nil
	}
	defaults := collect.Options{Context: "prod", Namespace: "argocd", Since: time.Hour, Sample: time.Minute}
	ctx := context.Background()
	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := New("test", defaults, anonymize, run).Connect(ctx, serverSide, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session, calls
}

func scanWith(t *testing.T, s *mcp.ClientSession, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "scan", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestToolsAreReadOnlyAndCannotChooseTheTarget(t *testing.T) {
	s, _ := connect(t, false, nil)
	list, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 2 {
		t.Fatalf("%d tools", len(list.Tools))
	}
	for _, tool := range list.Tools {
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s is not marked as read-only", tool.Name)
		}
		schema, _ := json.Marshal(tool.InputSchema)
		for _, forbidden := range []string{"context", "kubeconfig", "url", "token"} {
			if strings.Contains(string(schema), `"`+forbidden) {
				t.Errorf("%s accepts %q", tool.Name, forbidden)
			}
		}
	}
}

func TestScan(t *testing.T) {
	s, calls := connect(t, false, nil)
	res := scanWith(t, s, nil)
	if res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "Noisy resource") {
		t.Fatalf("got %+v", res)
	}
	if data, _ := json.Marshal(res.StructuredContent); !strings.Contains(string(data), `"status":"ok"`) {
		t.Errorf("structured content: %s", data)
	}
	scanWith(t, s, map[string]any{"since_minutes": 30, "sample_seconds": 10, "inspect_seconds": 60, "anonymize": true})
	want := []call{
		{collect.Options{Context: "prod", Namespace: "argocd", Since: time.Hour, Sample: time.Minute}, false},
		{collect.Options{Context: "prod", Namespace: "argocd", Since: 30 * time.Minute, Sample: 10 * time.Second, Inspect: time.Minute}, true},
	}
	for i, w := range want {
		got := (*calls)[i]
		if got.anonymize != w.anonymize || got.opts.Since != w.opts.Since || got.opts.Sample != w.opts.Sample || got.opts.Inspect != w.opts.Inspect || got.opts.Context != "prod" {
			t.Errorf("call %d: %+v", i, got)
		}
	}
}

func TestClientCannotTurnOffAnonymize(t *testing.T) {
	s, calls := connect(t, true, nil)
	scanWith(t, s, map[string]any{"anonymize": false})
	if !(*calls)[0].anonymize {
		t.Error("the client turned it off")
	}
}

func TestScanErrors(t *testing.T) {
	s, calls := connect(t, false, errors.New("cluster unreachable"))
	if res := scanWith(t, s, map[string]any{"sample_seconds": 1}); !res.IsError || len(*calls) != 0 {
		t.Error("accepted an invalid sample")
	}
	if res := scanWith(t, s, map[string]any{"inspect_seconds": 1}); !res.IsError || len(*calls) != 0 {
		t.Error("accepted an invalid inspection")
	}
	if res := scanWith(t, s, nil); !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "cluster unreachable") {
		t.Errorf("got %+v", res)
	}
}

func TestListRules(t *testing.T) {
	s, _ := connect(t, false, nil)
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_rules"})
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := json.Marshal(res.StructuredContent); strings.Count(string(data), `"id"`) != 9 {
		t.Errorf("got %s", data)
	}
}
