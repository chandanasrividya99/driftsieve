package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/chandanasrividya99/driftsieve/internal/differ"
	"github.com/chandanasrividya99/driftsieve/internal/graph"
	"github.com/chandanasrividya99/driftsieve/internal/learner"
	"github.com/chandanasrividya99/driftsieve/internal/report"
	"github.com/chandanasrividya99/driftsieve/internal/scorer"
)

type riskThresholdError struct {
	maxRisk   int
	threshold int
}

func (e *riskThresholdError) Error() string {
	return fmt.Sprintf("risk threshold exceeded: max risk score %d >= threshold %d", e.maxRisk, e.threshold)
}

func main() {
	if err := execute(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		var riskErr *riskThresholdError
		if errors.As(err, &riskErr) {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(2)
		}
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func execute(args []string, stdout, stderr io.Writer) error {
	cmd := newRootCmd(stdout, stderr)
	cmd.SetArgs(args)
	return cmd.Execute()
}

func newRootCmd(stdout, stderr io.Writer) *cobra.Command {
	rootCmd := &cobra.Command{
		Use:           "driftsieve",
		Short:         "Detect and risk-score configuration drift across environments",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	rootCmd.SetOut(stdout)
	rootCmd.SetErr(stderr)

	rootCmd.AddCommand(newDiffCmd(stdout))
	return rootCmd
}

func newDiffCmd(stdout io.Writer) *cobra.Command {
	var (
		formatStr    string
		failOnRisk   int
		noGit        bool
		historyLimit int
		codeRoots    []string
	)

	cmd := &cobra.Command{
		Use:   "diff <dir1> <dir2> [dirN...]",
		Short: "Compare configuration directories across 2-N environments",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			format, err := report.ParseFormat(formatStr)
			if err != nil {
				return fmt.Errorf("invalid --format flag: %w", err)
			}

			thresholdSet := cmd.Flags().Changed("fail-on-risk")
			if thresholdSet && (failOnRisk < 0 || failOnRisk > 100) {
				return fmt.Errorf("invalid --fail-on-risk value %d: must be between 0 and 100", failOnRisk)
			}

			if !noGit && historyLimit < 1 {
				return fmt.Errorf("invalid --history-limit value %d: must be >= 1", historyLimit)
			}

			diffRes, err := differ.CompareDirs(args)
			if err != nil {
				return fmt.Errorf("compare environments: %w", err)
			}

			var history *learner.Result
			if !noGit && len(diffRes.Diffs) > 0 {
				learned, err := learner.Learn(args, diffRes.Diffs, learner.Options{
					HistoryLimit: historyLimit,
				})
				if err == nil {
					history = learned
				}
			}

			var depGraph *graph.Result
			if len(codeRoots) > 0 {
				scanned, err := graph.Scan(codeRoots, args, diffRes.Diffs)
				if err != nil {
					return fmt.Errorf("scan code roots: %w", err)
				}
				depGraph = scanned
			}

			scoredRes := scorer.ScoreAllWithSignals(diffRes, history, depGraph)

			if err := report.Render(stdout, scoredRes, format); err != nil {
				return fmt.Errorf("render report: %w", err)
			}

			if thresholdSet {
				summary := report.Summarize(scoredRes)
				if summary.MaxRisk >= failOnRisk && summary.TotalDiffs > 0 {
					return &riskThresholdError{
						maxRisk:   summary.MaxRisk,
						threshold: failOnRisk,
					}
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&formatStr, "format", "f", string(report.FormatTable), "Output format: table, md, or json")
	cmd.Flags().IntVar(&failOnRisk, "fail-on-risk", -1, "Exit with non-zero status if any diff has risk score >= threshold (0-100)")
	cmd.Flags().BoolVar(&noGit, "no-git", false, "Disable git history learning and use v1 risk priors only")
	cmd.Flags().IntVar(&historyLimit, "history-limit", learner.DefaultHistoryLimit, "Maximum number of git commits touching the target directories to inspect")
	cmd.Flags().StringArrayVar(&codeRoots, "code-root", nil, "Source code root directory to scan for config blast radius (repeatable)")

	return cmd
}
