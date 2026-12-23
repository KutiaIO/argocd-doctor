package collect

import (
	"fmt"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

const ignoreUpdatesPrefix = "resource.customizations.ignoreResourceUpdates."

// Argo CD always excludes these, whatever the configuration says.
// Source: util/settings/resources_filter.go, the same from v2.12 to v3.6.
var coreExclusions = []model.ResourceFilter{
	{APIGroups: []string{"events.k8s.io", "metrics.k8s.io"}},
	{APIGroups: []string{""}, Kinds: []string{"Event"}},
	{APIGroups: []string{"coordination.k8s.io"}, Kinds: []string{"Lease"}},
}

// allowedKey says which ConfigMap keys may be used. argocd-cm can hold
// credentials in plain text (dex.config, oidc.config), so everything else is
// dropped as soon as the ConfigMap is received.
func allowedKey(key string) bool {
	switch key {
	case "resource.exclusions",
		"resource.customizations",
		"resource.ignoreResourceUpdatesEnabled",
		"controller.log.level",
		"controller.sharding.algorithm",
		"controller.status.processors",
		"controller.operation.processors",
		"reposerver.parallelism.limit",
		"reposerver.git.lsremote.parallelism.limit",
		"application.namespaces":
		return true
	}
	return strings.HasPrefix(key, ignoreUpdatesPrefix)
}

func filterKeys(data map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range data {
		if allowedKey(k) {
			out[k] = v
		}
	}
	return out
}

type ignoreRule struct {
	JSONPointers      []string `json:"jsonPointers"`
	JQPathExpressions []string `json:"jqPathExpressions"`
}

func (r ignoreRule) empty() bool { return len(r.JSONPointers)+len(r.JQPathExpressions) == 0 }

func (r ignoreRule) ignoresStatus() bool {
	for _, p := range r.JSONPointers {
		if p == "/status" {
			return true
		}
	}
	for _, p := range r.JQPathExpressions {
		if strings.TrimSpace(p) == ".status" {
			return true
		}
	}
	return false
}

// parseConfig reads the settings of both ConfigMaps. A setting that cannot be
// parsed is reported and skipped. The version decides some of the defaults.
func parseConfig(cm, params map[string]string, version string) (model.Config, []model.Warning) {
	cfg := model.Config{
		Known:                cm != nil,
		IgnoreUpdatesEnabled: !model.BeforeVersion(version, 2, 14), // off by default before v2.14
		IgnoreRules:          map[model.GroupKind]bool{},
		Exclusions:           append([]model.ResourceFilter(nil), coreExclusions...),
		ControllerLogLevel:   strings.ToLower(params["controller.log.level"]),
		ShardingAlgorithm:    params["controller.sharding.algorithm"],
		StatusProcessors:     intOr(params["controller.status.processors"], 20),
		OperationProcessors:  intOr(params["controller.operation.processors"], 10),
		RepoParallelismLimit: intOr(params["reposerver.parallelism.limit"], 0),
		LsRemoteLimit:        intOr(params["reposerver.git.lsremote.parallelism.limit"], 0),
	}
	var warnings []model.Warning
	warn := func(key string, err error) {
		warnings = append(warnings, model.Warning{
			Message: fmt.Sprintf("Could not parse %q in argocd-cm, so it was ignored.", key), Detail: err.Error(),
		})
	}
	for _, ns := range strings.Split(params["application.namespaces"], ",") {
		if ns = strings.TrimSpace(ns); ns != "" {
			cfg.AppNamespaces = append(cfg.AppNamespaces, ns)
		}
	}

	var exclusions []model.ResourceFilter
	if err := yaml.Unmarshal([]byte(cm["resource.exclusions"]), &exclusions); err != nil {
		warn("resource.exclusions", err)
	}
	cfg.Exclusions = append(cfg.Exclusions, exclusions...)

	if v := cm["resource.ignoreResourceUpdatesEnabled"]; v != "" {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			warn("resource.ignoreResourceUpdatesEnabled", err)
		} else {
			cfg.IgnoreUpdatesEnabled = enabled
		}
	}

	add := func(gk model.GroupKind, all bool, raw, key string) {
		var rule ignoreRule
		if err := yaml.Unmarshal([]byte(raw), &rule); err != nil {
			warn(key, err)
			return
		}
		switch {
		case all:
			cfg.IgnoreAllStatus = cfg.IgnoreAllStatus || rule.ignoresStatus()
		case !rule.empty():
			cfg.IgnoreRules[gk] = true
		}
	}
	// Older format: one YAML document with "group/Kind" keys.
	var customizations map[string]struct {
		IgnoreResourceUpdates string `json:"ignoreResourceUpdates"`
	}
	if err := yaml.Unmarshal([]byte(cm["resource.customizations"]), &customizations); err != nil {
		warn("resource.customizations", err)
	}
	for name, c := range customizations {
		if c.IgnoreResourceUpdates != "" {
			add(splitGroupKind(name, "/"), name == "*/*", c.IgnoreResourceUpdates, "resource.customizations")
		}
	}
	// Current format: one key for each type, "group_Kind" or "Kind".
	for key, raw := range cm {
		if name, ok := strings.CutPrefix(key, ignoreUpdatesPrefix); ok {
			add(splitGroupKind(name, "_"), name == "all", raw, key)
		}
	}
	return cfg, warnings
}

func intOr(s string, unset int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		return n
	}
	return unset
}

func splitGroupKind(s, sep string) model.GroupKind {
	if group, kind, ok := strings.Cut(s, sep); ok {
		return model.GroupKind{Group: group, Kind: kind}
	}
	return model.GroupKind{Kind: s}
}
