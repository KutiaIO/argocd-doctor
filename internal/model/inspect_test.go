package model

import "testing"

func TestFieldPath(t *testing.T) {
	cases := []struct {
		path        FieldPath
		jq, pointer string
	}{
		{FieldPath{"status", "n"}, ".status.n", "/status/n"},
		{FieldPath{"metadata", "annotations", `a/b~"c`}, `.metadata.annotations["a/b~\"c"]`, `/metadata/annotations/a~1b~0"c`},
		{FieldPath{"status", "conditions", AnyElement, "at"}, ".status.conditions[]?.at", ""},
	}
	for _, c := range cases {
		pointer, ok := c.path.Pointer()
		if c.path.String() != c.jq || pointer != c.pointer || ok != (c.pointer != "") {
			t.Errorf("%q: got %s and %s", []string(c.path), c.path, pointer)
		}
	}
	if p := (FieldPath{"status", "n"}); !p.Within("status") || p.Within("spec") || p.Within("status", "n", "x") {
		t.Error("Within is wrong")
	}
}
