// Command argocd-doctor finds out why an Argo CD installation is slow.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/KutiaIO/argocd-doctor/internal/collect"
	"github.com/KutiaIO/argocd-doctor/internal/compare"
	"github.com/KutiaIO/argocd-doctor/internal/mcpserver"
	"github.com/KutiaIO/argocd-doctor/internal/report"
	"github.com/KutiaIO/argocd-doctor/internal/rules"
	"github.com/KutiaIO/argocd-doctor/internal/scan"
)

var version = "" // set with -ldflags "-X main.version=..."

// errFindings makes the exit code 2, so that CI can tell a problem in Argo CD
// from a scan that failed.
var errFindings = errors.New("found problems at or above the --fail-on severity")

const promptWarning = "Warning: this prompt has the names and addresses of your Applications, repositories and clusters. With a cloud AI, they go to its provider. " +
	"Use --anonymize to replace them, but then the AI cannot match the findings to your files."

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "dev"
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newRootCommand().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		if errors.Is(err, errFindings) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func newRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "argocd-doctor",
		Short:         "Find out why an Argo CD installation is slow",
		Long:          "argocd-doctor diagnoses a slow Argo CD installation. It only reads: it never changes the cluster and never reads Secrets.",
		Version:       buildVersion(),
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(newScanCommand(), newCompareCommand(), newMCPCommand())
	return root
}

func addCollectFlags(cmd *cobra.Command, o *collect.Options) {
	f := cmd.Flags()
	f.StringVar(&o.Kubeconfig, "kubeconfig", "", "path to the kubeconfig file (default: KUBECONFIG or ~/.kube/config)")
	f.StringVar(&o.Context, "context", "", "kubeconfig context to scan (default: the current one)")
	f.StringVarP(&o.Namespace, "namespace", "n", "argocd", "namespace where Argo CD runs")
	f.DurationVar(&o.Since, "since", time.Hour, "how far back to read logs and Prometheus")
	f.DurationVar(&o.Sample, "sample", time.Minute, "time between the two readings of the metrics endpoints, without Prometheus")
	f.StringVar(&o.PrometheusURL, "prometheus-url", "", "read metrics from this Prometheus instead of the Argo CD pods")
	f.StringVar(&o.PrometheusSelector, "prometheus-selector", "", `label matchers that select this installation, such as 'cluster="prod"'`)
	f.StringVar(&o.PrometheusTokenFile, "prometheus-token-file", "", "file with a bearer token for Prometheus")
	f.StringVar(&o.ControllerSelector, "controller-selector", "app.kubernetes.io/name=argocd-application-controller", "label selector of the application controller pods")
	f.StringVar(&o.RepoServerSelector, "repo-server-selector", "app.kubernetes.io/name=argocd-repo-server", "label selector of the repo-server pods")
}

// inspectFlags are separate from collect.Options because the inspection is
// turned on by a flag of its own.
type inspectFlags struct {
	on       bool
	duration time.Duration
}

func (i *inspectFlags) add(cmd *cobra.Command, o *collect.Options, usage string) {
	f := cmd.Flags()
	f.BoolVar(&i.on, "inspect", false, usage)
	f.DurationVar(&i.duration, "inspect-duration", time.Minute, "how long --inspect watches")
	f.StringArrayVar(&o.InspectContexts, "inspect-context", nil, "CLUSTER=CONTEXT, the kubeconfig context for another cluster that Argo CD manages; can be repeated")
}

func newScanCommand() *cobra.Command {
	var opts collect.Options
	var inspect inspectFlags
	var out outputFlags
	var failOn string
	var anonymize bool
	cmd := &cobra.Command{
		Use:   "scan",
		Short: "Scan one Argo CD installation and report the problems",
		Example: `  argocd-doctor scan --context prod
  argocd-doctor scan --context prod --markdown report.md --anonymize
  argocd-doctor scan --context prod --inspect
  argocd-doctor scan --context prod --output json --fail-on high > report.json
  argocd-doctor scan --context prod --inspect --output prompt > prompt.md
  argocd-doctor scan --prometheus-url http://localhost:9090 --prometheus-selector 'cluster="prod"' --since 6h`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := out.validate(); err != nil {
				return err
			}
			level := rules.Severity(failOn)
			if failOn != "" && level != rules.Low && level != rules.Medium && level != rules.High {
				return fmt.Errorf("--fail-on must be low, medium or high, not %q", failOn)
			}
			if inspect.on {
				opts.Inspect = inspect.duration
			} else if len(opts.InspectContexts) > 0 || cmd.Flags().Changed("inspect-duration") {
				return errors.New("--inspect-context and --inspect-duration need --inspect")
			}
			opts.Progress = func(s string) { fmt.Fprintln(cmd.ErrOrStderr(), s+"...") }
			r, err := scan.Run(cmd.Context(), opts, anonymize)
			if err != nil {
				return err
			}
			err = out.write(cmd.OutOrStdout(), r,
				func(w io.Writer) error {
					if out.format == "prompt" {
						return report.Prompt(w, r)
					}
					return report.Text(w, r, useColor(os.Stdout))
				},
				func(w io.Writer) error { return report.Markdown(w, r) })
			if err == nil && out.format == "prompt" && !anonymize {
				fmt.Fprintln(cmd.ErrOrStderr(), promptWarning)
			}
			if err != nil || failOn == "" {
				return err
			}
			for _, res := range r.Rules {
				if res.Status == rules.Skipped {
					fmt.Fprintf(cmd.ErrOrStderr(), "Warning: rule %s was skipped, so --fail-on does not cover it. %s\n", res.ID, res.Reason)
				}
			}
			if r.Worst(level) {
				return errFindings
			}
			return nil
		},
	}
	addCollectFlags(cmd, &opts)
	inspect.add(cmd, &opts, "also watch the problem resources, to find which fields change and who changes them")
	out.add(cmd, "text", "json", "prompt")
	cmd.Flags().Lookup("output").Usage = "what to print: text, json, or prompt, which is a report to paste into an AI assistant"
	cmd.Flags().StringVar(&failOn, "fail-on", "", "exit with code 2 when a finding is low, medium or high, or more severe; for CI")
	cmd.Flags().BoolVar(&anonymize, "anonymize", false, "replace the names of Applications, repositories and clusters")
	return cmd
}

// outputFlags choose how a result is written.
type outputFlags struct {
	formats  []string // the first is the default
	format   string
	markdown string
}

func (o *outputFlags) add(cmd *cobra.Command, formats ...string) {
	o.formats = formats
	cmd.Flags().StringVarP(&o.format, "output", "o", formats[0], "what to print: "+o.choices())
	cmd.Flags().StringVar(&o.markdown, "markdown", "", "also write the full report to this Markdown file")
}

func (o *outputFlags) choices() string {
	last := len(o.formats) - 1
	return strings.Join(o.formats[:last], ", ") + " or " + o.formats[last]
}

func (o *outputFlags) validate() error {
	if !slices.Contains(o.formats, o.format) {
		return fmt.Errorf("--output must be %s, not %q", o.choices(), o.format)
	}
	return nil
}

func (o *outputFlags) write(w io.Writer, result any, text, markdown func(io.Writer) error) error {
	if o.format == "json" {
		text = func(w io.Writer) error { return report.JSON(w, result) }
	}
	if err := text(w); err != nil || o.markdown == "" {
		return err
	}
	file, err := os.OpenFile(o.markdown, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := markdown(file); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

func newCompareCommand() *cobra.Command {
	var out outputFlags
	cmd := &cobra.Command{
		Use:   "compare BEFORE.json AFTER.json",
		Short: "Compare two scans, to see if a fix worked",
		Long:  "Compares two reports written with \"scan --output json\". It only reads the files and does not contact the cluster.",
		Example: `  argocd-doctor scan --context prod --output json > before.json
  argocd-doctor scan --context prod --output json > after.json
  argocd-doctor compare before.json after.json`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := out.validate(); err != nil {
				return err
			}
			var reports [2]*scan.Report
			for i, name := range args {
				file, err := os.Open(name)
				if err != nil {
					return err
				}
				reports[i], err = compare.Read(file)
				file.Close()
				if err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
			}
			c, err := compare.Reports(reports[0], reports[1])
			if err != nil {
				return err
			}
			return out.write(cmd.OutOrStdout(), c,
				func(w io.Writer) error { return report.CompareText(w, c, useColor(os.Stdout)) },
				func(w io.Writer) error { return report.CompareMarkdown(w, c) })
		},
	}
	out.add(cmd, "text", "json")
	return cmd
}

func newMCPCommand() *cobra.Command {
	var opts collect.Options
	var inspect inspectFlags
	var anonymize bool
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Run as a local MCP server over stdin and stdout, for AI clients",
		Long: "Runs an MCP server that lets an AI client scan one Argo CD installation. The flags choose the installation, and the client cannot change it.\n" +
			"The findings go to the AI client. If it uses a cloud model, they also go to the provider of that model. Use --anonymize to hide names.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if inspect.on {
				opts.Inspect = inspect.duration
			}
			if err := opts.Validate(); err != nil {
				return err
			}
			err := mcpserver.New(buildVersion(), opts, anonymize, scan.Run).Run(cmd.Context(), &mcp.StdioTransport{})
			if cmd.Context().Err() != nil {
				return nil
			}
			return err
		},
	}
	addCollectFlags(cmd, &opts)
	inspect.add(cmd, &opts, "inspect in every scan; without it, the client can still ask for it")
	cmd.Flags().BoolVar(&anonymize, "anonymize", false, "always replace the names of Applications, repositories and clusters")
	return cmd
}

func useColor(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0 && os.Getenv("NO_COLOR") == "" && enableColor(f)
}
