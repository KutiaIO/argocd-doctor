package report

import (
	"regexp"
	"strings"
)

var (
	yamlKey     = regexp.MustCompile(`^(\s*(?:- +)*)("(?:[^"\\]|\\.)*"|'[^']*'|[^\s"'#\[{&*!|>-][^\s]*?(?: [^\s:#]+)*)(:)(\s.*)?$`)
	yamlItem    = regexp.MustCompile(`^(\s*(?:- +)*)(.*)$`)
	yamlValue   = regexp.MustCompile(`^(\s*)("(?:[^"\\]|\\.)*"|'(?:[^']|'')*'|.*?)(\s+#.*|\s*)$`)
	yamlLiteral = regexp.MustCompile(`^(?:-?\d+(?:\.\d+)?|true|false|null)$`)
	yamlMark    = regexp.MustCompile(`^(?:[|>][+-]?|---|)$`)
)

// yamlBlock formats a suggestion as a fenced code block. It has no indentation
// and no border at the sides, so the lines can be copied from the terminal and
// pasted into a file.
func (s style) yamlBlock(text string) string {
	var b strings.Builder
	b.WriteString(s.paint(s.dim, "```yaml") + "\n")
	for _, line := range strings.Split(yamlText(text), "\n") {
		b.WriteString(s.yamlLine(line) + "\n")
	}
	b.WriteString(s.paint(s.dim, "```"))
	return b.String()
}

// yamlText makes a suggestion safe to print inside a fence.
func yamlText(text string) string {
	return strings.TrimRight(strings.ReplaceAll(clean(text), "```", ""), "\n")
}

// yamlLine colors one line and never changes its text. It covers the YAML that
// the rules write, including YAML inside a block value such as resource.exclusions.
func (s style) yamlLine(line string) string {
	if strings.HasPrefix(strings.TrimSpace(line), "#") {
		return s.paint(s.dim, line)
	}
	if m := yamlKey.FindStringSubmatch(line); m != nil {
		return m[1] + s.paint(s.cyan, m[2]) + m[3] + s.yamlScalar(m[4])
	}
	m := yamlItem.FindStringSubmatch(line)
	return m[1] + s.yamlScalar(m[2])
}

func (s style) yamlScalar(text string) string {
	m := yamlValue.FindStringSubmatch(text)
	color := s.green
	switch {
	case yamlMark.MatchString(m[2]):
		color = ""
	case yamlLiteral.MatchString(m[2]):
		color = s.yellow
	}
	return m[1] + s.paint(color, m[2]) + s.paint(s.dim, m[3])
}

func (s style) paint(color, text string) string {
	if color == "" || strings.TrimSpace(text) == "" {
		return text
	}
	return color + text + s.reset
}
