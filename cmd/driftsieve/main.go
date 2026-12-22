package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/chandanasrividya99/driftsieve/internal/differ"
	"github.com/chandanasrividya99/driftsieve/internal/eval"
	"github.com/chandanasrividya99/driftsieve/internal/graph"
	"github.com/chandanasrividya99/driftsieve/internal/infer"
	"github.com/chandanasrividya99/driftsieve/internal/learner"
	"github.com/chandanasrividya99/driftsieve/internal/mutate"
	"github.com/chandanasrividya99/driftsieve/internal/report"
	"github.com/chandanasrividya99/driftsieve/internal/scorer"
	"github.com/chandanasrividya99/driftsieve/internal/spec"
)

type riskThresholdError struct {
	maxRisk   int
	threshold int
}

func (e *riskThresholdError) Error() string {
	return fmt.Sprintf("risk threshold exceeded: max risk score %d >= threshold %d", e.maxRisk, e.threshold)
}

type checkFailedError struct {
	msg string
}

func (e *checkFailedError) Error() string {
	return e.msg
}

func main() {
	if err := execute(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		var riskErr *riskThresholdError
		var checkErr *checkFailedError
		if errors.As(err, &riskErr) || errors.As(err, &checkErr) {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(2)
		}
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func execute(args []string, stdout, stderr io.Writer) error {
	return executeInDir(".", args, stdout, stderr)
}

func executeInDir(workDir string, args []string, stdout, stderr io.Writer) error {
	cmd := newRootCmd(workDir, stdout, stderr)
	cmd.SetArgs(args)
	return cmd.Execute()
}

func newRootCmd(workDir string, stdout, stderr io.Writer) *cobra.Command {
	rootCmd := &cobra.Command{
		Use:           "driftsieve",
		Short:         "Detect and risk-score configuration drift across environments",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	rootCmd.SetOut(stdout)
	rootCmd.SetErr(stderr)

	rootCmd.AddCommand(newDiffCmd(workDir, stdout))
	rootCmd.AddCommand(newTestCmd(stdout))
	rootCmd.AddCommand(newInferCmd(stdout))
	rootCmd.AddCommand(newMutateCmd(stdout))
	return rootCmd
}

func newDiffCmd(workDir string, stdout io.Writer) *cobra.Command {
	var (
		formatStr    string
		failOnRisk   int
		noGit        bool
		historyLimit int
		codeRoots    []string
		branches     []string
		branchPath   string
	)

	cmd := &cobra.Command{
		Use:   "diff [<dir1> <dir2> [dirN...]]",
		Short: "Compare configuration files across 2-N directories or git branches",
		RunE: func(cmd *cobra.Command, args []string) error {
			format, err := report.ParseFormat(formatStr)
			if err != nil {
				return fmt.Errorf("invalid --format flag: %w", err)
			}

			thresholdSet := cmd.Flags().Changed("fail-on-risk")
			if thresholdSet && (failOnRisk < 0 || failOnRisk > 100) {
				return fmt.Errorf("invalid --fail-on-risk value %d: must be between 0 and 100", failOnRisk)
			}

			branchMode := len(branches) > 0
			if branchMode && len(args) > 0 {
				return fmt.Errorf("cannot combine --branches with positional directory arguments")
			}
			if branchMode && len(branches) < 2 {
				return fmt.Errorf("at least 2 branches are required with --branches, got %d", len(branches))
			}
			if !branchMode && len(args) < 2 {
				return fmt.Errorf("requires at least 2 environment directories (or use --branches <b1,b2,...>)")
			}
			if !branchMode && cmd.Flags().Changed("path") {
				return fmt.Errorf("--path can only be used together with --branches")
			}

			if !branchMode && !noGit && historyLimit < 1 {
				return fmt.Errorf("invalid --history-limit value %d: must be >= 1", historyLimit)
			}

			var diffRes *differ.Result
			var excludeDirs []string
			if branchMode {
				diffRes, err = differ.CompareBranches(workDir, branches, branchPath)
				if err != nil {
					return fmt.Errorf("compare branches: %w", err)
				}
				if branchPath != "" {
					excludeDirs = []string{filepath.Join(workDir, branchPath)}
				}
			} else {
				diffRes, err = differ.CompareDirs(args)
				if err != nil {
					return fmt.Errorf("compare environments: %w", err)
				}
				excludeDirs = args
			}

			var history *learner.Result
			if !branchMode && !noGit && len(diffRes.Diffs) > 0 {
				learned, err := learner.Learn(args, diffRes.Diffs, learner.Options{
					HistoryLimit: historyLimit,
				})
				if err == nil {
					history = learned
				}
			}

			var depGraph *graph.Result
			if len(codeRoots) > 0 {
				scanned, err := graph.Scan(codeRoots, excludeDirs, diffRes.Diffs)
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
	cmd.Flags().StringSliceVar(&branches, "branches", nil, "Comma-separated list of 2-N git branches to compare without checking them out")
	cmd.Flags().StringVar(&branchPath, "path", "", "Optional subdirectory within each branch to compare (only valid with --branches)")

	return cmd
}

func newTestCmd(stdout io.Writer) *cobra.Command {
	var (
		rulesPath string
		formatStr string
	)

	cmd := &cobra.Command{
		Use:   "test <dir1> [dir2...]",
		Short: "Run declarative cross-environment config tests from a YAML rule file",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			suite, err := spec.LoadFile(rulesPath)
			if err != nil {
				return err
			}

			res, err := eval.EvaluateDirs(suite, args)
			if err != nil {
				return fmt.Errorf("evaluate config tests: %w", err)
			}

			if err := eval.RenderReport(stdout, res, formatStr); err != nil {
				return fmt.Errorf("render test report: %w", err)
			}

			if res.Failed > 0 {
				return &checkFailedError{
					msg: fmt.Sprintf("config tests failed: %d/%d checks failed", res.Failed, res.Total),
				}
			}
			return nil
		},
	}

	cmd.Flags().StringVarP(&rulesPath, "rules", "r", spec.DefaultRulesFile, "Path to YAML rule specification file")
	cmd.Flags().StringVarP(&formatStr, "format", "f", "table", "Output format: table, md, or json")
	return cmd
}

func newInferCmd(stdout io.Writer) *cobra.Command {
	var (
		outPath string
		fromGit bool
		commits int
	)

	cmd := &cobra.Command{
		Use:   "infer <dir1> <dir2> [dirN...]",
		Short: "Generate starter declarative YAML config tests from 2-N environment directories (or git history)",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if fromGit && commits < 1 {
				return fmt.Errorf("invalid --commits value %d: must be >= 1", commits)
			}

			var (
				raw       []byte
				ruleCount int
				err       error
			)
			if fromGit {
				mined, mineErr := infer.InferFromGit(args, infer.GitMineOptions{
					Commits: commits,
				})
				if mineErr != nil {
					return fmt.Errorf("infer rules from git history: %w", mineErr)
				}
				raw, err = infer.FormatAnnotatedYAML(mined)
				if err != nil {
					return fmt.Errorf("format mined rules: %w", err)
				}
				ruleCount = len(mined.Rules)
			} else {
				suite, inferErr := infer.InferDirs(args)
				if inferErr != nil {
					return fmt.Errorf("infer rules: %w", inferErr)
				}
				raw, err = spec.MarshalYAML(suite)
				if err != nil {
					return fmt.Errorf("marshal inferred rules: %w", err)
				}
				ruleCount = len(suite.Rules)
			}

			if outPath != "" {
				if err := os.WriteFile(outPath, raw, 0o644); err != nil {
					return fmt.Errorf("write inferred rules to %q: %w", outPath, err)
				}
				fmt.Fprintf(stdout, "Wrote %d inferred rule(s) to %s\n", ruleCount, outPath)
				return nil
			}

			_, err = stdout.Write(raw)
			return err
		},
	}

	cmd.Flags().StringVarP(&outPath, "out", "o", "", "Optional output file path (defaults to stdout)")
	cmd.Flags().BoolVar(&fromGit, "from-git", false, "Mine invariants over git commit history with support and revert correlation annotations")
	cmd.Flags().IntVar(&commits, "commits", infer.DefaultGitCommits, "Maximum number of git commits touching target directories to inspect with --from-git")
	return cmd
}

func newMutateCmd(stdout io.Writer) *cobra.Command {
	var (
		rulesPath    string
		formatStr    string
		minScore     float64
		suggestRules bool
	)

	cmd := &cobra.Command{
		Use:   "mutate <dir1> [dir2...]",
		Short: "Run mutation testing against your config test suite to measure assertion strength",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			minScoreSet := cmd.Flags().Changed("min-score")
			if minScoreSet && (minScore < 0 || minScore > 100) {
				return fmt.Errorf("invalid --min-score value %.1f: must be between 0 and 100", minScore)
			}

			suite, err := spec.LoadFile(rulesPath)
			if err != nil {
				return err
			}

			res, err := mutate.RunDirsWithOptions(suite, args, mutate.Options{
				SuggestRules: suggestRules,
			})
			if err != nil {
				return fmt.Errorf("run mutation testing: %w", err)
			}

			if err := mutate.RenderReport(stdout, res, formatStr); err != nil {
				return fmt.Errorf("render mutation report: %w", err)
			}

			if minScoreSet && res.MutationScore < minScore {
				return &checkFailedError{
					msg: fmt.Sprintf("mutation score %.1f%% is below --min-score %.1f%%", res.MutationScore, minScore),
				}
			}
			return nil
		},
	}

	cmd.Flags().StringVarP(&rulesPath, "rules", "r", spec.DefaultRulesFile, "Path to YAML rule specification file")
	cmd.Flags().StringVarP(&formatStr, "format", "f", "table", "Output format: table, md, or json")
	cmd.Flags().Float64Var(&minScore, "min-score", 0, "Exit non-zero if mutation score (%) is below threshold (0-100)")
	cmd.Flags().BoolVar(&suggestRules, "suggest-rules", false, "Synthesize ready-to-paste .driftsieve-tests.yaml rules to kill high-risk surviving mutants")
	return cmd
}
