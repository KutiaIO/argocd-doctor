package anonymize

import (
	"fmt"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

// capacity replaces pod names, which can start with the name of a release. The
// component names are the ones of Argo CD.
func capacity(c *model.Capacity) {
	for i := range c.Controllers {
		c.Controllers[i].Pod = fmt.Sprintf("shard-%d", i)
	}
	for i := range c.RepoServers {
		c.RepoServers[i].Pod = fmt.Sprintf("repo-server-%d", i)
	}
	for i := range c.Components {
		for j := range c.Components[i].Restarts {
			c.Components[i].Restarts[j].Pod = fmt.Sprintf("pod-%d", j)
		}
	}
}
