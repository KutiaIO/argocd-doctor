// Command argocd-doctor finds out why an Argo CD installation is slow.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/hmizael/argocd-doctor/internal/collect"
	"github.com/hmizael/argocd-doctor/internal/mcpserver"
	"github.com/hmizael/argocd-doctor/internal/report"
	"github.com/hmizael/argocd-doctor/internal/scan"
)

var version = "" // set with -ldflags "-X main.version=..."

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
	root.AddCommand(newScanCommand(), newMCPCommand())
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
	var markdown string
	var anonymize bool
	cmd := &cobra.Command{
		Use:   "scan",
		Short: "Scan one Argo CD installation and report the problems",
		Example: `  argocd-doctor scan --context prod
  argocd-doctor scan --context prod --markdown report.md --anonymize
  argocd-doctor scan --context prod --inspect
  argocd-doctor scan --prometheus-url http://localhost:9090 --prometheus-selector 'cluster="prod"' --since 6h`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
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
			if err := report.Text(cmd.OutOrStdout(), r, useColor(os.Stdout)); err != nil {
				return err
			}
			if markdown == "" {
				return nil
			}
			file, err := os.OpenFile(markdown, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
			if err != nil {
				return err
			}
			if err := report.Markdown(file, r); err != nil {
				file.Close()
				return err
			}
			return file.Close()
		},
	}
	addCollectFlags(cmd, &opts)
	inspect.add(cmd, &opts, "also watch the problem resources, to find which fields change and who changes them")
	cmd.Flags().StringVar(&markdown, "markdown", "", "also write the full report to this Markdown file")
	cmd.Flags().BoolVar(&anonymize, "anonymize", false, "replace the names of Applications, repositories and clusters")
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
	return err == nil && info.Mode()&os.ModeCharDevice != 0 && os.Getenv("NO_COLOR") == ""
}
