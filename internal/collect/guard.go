package collect

import (
	"fmt"
	"net/http"
	"regexp"
)

var secretsPath = regexp.MustCompile(`^(/.*)?/api/v1/(watch/)?(namespaces/[^/]+/)?secrets(/|$)`)

// readOnlyTransport is the last line of defense for the two promises of this
// tool: it never changes the cluster and it never reads Secrets. Every request
// to the Kubernetes API goes through it.
type readOnlyTransport struct {
	next http.RoundTripper
}

func (t readOnlyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet {
		return nil, fmt.Errorf("blocked by argocd-doctor: %s requests are not allowed, the tool is read-only", req.Method)
	}
	if secretsPath.MatchString(req.URL.Path) {
		return nil, fmt.Errorf("blocked by argocd-doctor: the tool never reads Secrets")
	}
	return t.next.RoundTrip(req)
}
