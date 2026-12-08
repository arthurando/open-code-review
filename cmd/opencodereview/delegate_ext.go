// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"

	"github.com/alibaba/open-code-review/internal/config/template"
	"github.com/alibaba/open-code-review/internal/delegate"
	"github.com/alibaba/open-code-review/internal/diff"
	"github.com/alibaba/open-code-review/internal/model"
	"github.com/alibaba/open-code-review/internal/scan"
	"github.com/spf13/cobra"
)

type delegateBundleOptions struct {
	delegateOptions
	maxFiles           int
	maxLines           int
	planFileThreshold  int
	planGroupThreshold int
}

type delegatePositionOptions struct {
	delegateOptions
	inputPath string
	force     bool
}

type delegateScanPreviewOptions struct {
	repoDir           string
	excludes          string
	rulePath          string
	background        string
	backgroundFile    string
	maxGitProcs       int
	format            string
	maxFiles          int
	maxLines          int
	planLineThreshold int
}

var (
	delegateBundleOpts      delegateBundleOptions
	delegatePositionOpts    delegatePositionOptions
	delegateScanPreviewOpts delegateScanPreviewOptions
)

var delegateBundleCmd = &cobra.Command{
	Use:   "bundle [flags]",
	Short: "Output smart file bundles, matched rules, and plan triggers for host-agent delegation",
	Long:  "Combines preview, rule resolution, directory-aware bundling, and Native plan-mode thresholds into one JSON payload for parallel host-agent review.",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if delegateBundleOpts.format == "" {
			delegateBundleOpts.format = "json"
		}
		if err := validateDelegateOptions(&delegateBundleOpts.delegateOptions); err != nil {
			return err
		}
		return executeDelegateBundle(delegateBundleOpts)
	},
}

var delegatePositionCmd = &cobra.Command{
	Use:   "position [flags]",
	Short: "Deterministically anchor candidate review comments to exact diff hunk line numbers",
	Long:  "Reads candidate findings JSON from --input or stdin and resolves exact start_line/end_line using OCR's native diff hunk matcher.",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if delegatePositionOpts.format == "" {
			delegatePositionOpts.format = "json"
		}
		if err := validateDelegateOptions(&delegatePositionOpts.delegateOptions); err != nil {
			return err
		}
		return executeDelegatePosition(delegatePositionOpts, cmd.InOrStdin())
	},
}

var delegateScanPreviewCmd = &cobra.Command{
	Use:   "scan-preview [flags] [path...]",
	Short: "Preview and bundle full files for no-diff directory audit in delegation mode",
	Long:  "Enumerates reviewable files using OCR's native scan filter (no Git diff required), resolves rules, and emits bounded bundles for host-agent auditing.",
	Args:  cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if delegateScanPreviewOpts.format == "" {
			delegateScanPreviewOpts.format = "json"
		}
		if delegateScanPreviewOpts.format != "json" && delegateScanPreviewOpts.format != "text" {
			return fmt.Errorf("invalid --format %q (expected json or text)", delegateScanPreviewOpts.format)
		}
		return executeDelegateScanPreview(delegateScanPreviewOpts, args)
	},
}

func init() {
	registerDelegateFlags(delegateBundleCmd, &delegateBundleOpts.delegateOptions)
	delegateBundleCmd.Flags().IntVar(&delegateBundleOpts.maxFiles, "max-files", 6, "Maximum files per review bundle")
	delegateBundleCmd.Flags().IntVar(&delegateBundleOpts.maxLines, "max-lines", 400, "Maximum changed lines per review bundle")
	delegateBundleCmd.Flags().IntVar(&delegateBundleOpts.planFileThreshold, "plan-file-threshold", 50, "Single-file changed lines threshold to trigger plan phase")
	delegateBundleCmd.Flags().IntVar(&delegateBundleOpts.planGroupThreshold, "plan-group-threshold", 100, "Multi-file bundle changed lines threshold to trigger plan phase")

	registerDelegateFlags(delegatePositionCmd, &delegatePositionOpts.delegateOptions)
	delegatePositionCmd.Flags().StringVarP(&delegatePositionOpts.inputPath, "input", "i", "", "Path to candidate comments JSON file (defaults to stdin)")
	delegatePositionCmd.Flags().BoolVar(&delegatePositionOpts.force, "force", false, "Re-anchor comments even when start_line/end_line are already populated")

	delegateScanPreviewCmd.Flags().StringVar(&delegateScanPreviewOpts.repoDir, "repo", ".", "Repository or directory path")
	delegateScanPreviewCmd.Flags().StringVar(&delegateScanPreviewOpts.excludes, "exclude", "", "Comma-separated exclude patterns")
	delegateScanPreviewCmd.Flags().StringVar(&delegateScanPreviewOpts.rulePath, "rule", "", "Custom rule.json path")
	delegateScanPreviewCmd.Flags().StringVarP(&delegateScanPreviewOpts.background, "background", "b", "", "Business context")
	delegateScanPreviewCmd.Flags().StringVarP(&delegateScanPreviewOpts.backgroundFile, "background-file", "B", "", "Business context from Markdown file")
	delegateScanPreviewCmd.Flags().IntVar(&delegateScanPreviewOpts.maxGitProcs, "max-git-procs", 0, "Max concurrent git processes")
	delegateScanPreviewCmd.Flags().StringVarP(&delegateScanPreviewOpts.format, "format", "f", "json", "Output format: json or text")
	delegateScanPreviewCmd.Flags().IntVar(&delegateScanPreviewOpts.maxFiles, "max-files", 6, "Maximum files per scan bundle")
	delegateScanPreviewCmd.Flags().IntVar(&delegateScanPreviewOpts.maxLines, "max-lines", 1200, "Maximum total lines per scan bundle")
	delegateScanPreviewCmd.Flags().IntVar(&delegateScanPreviewOpts.planLineThreshold, "plan-line-threshold", 200, "File line count threshold to trigger plan phase in scan mode")

	delegateCmd.AddCommand(delegateBundleCmd)
	delegateCmd.AddCommand(delegatePositionCmd)
	delegateCmd.AddCommand(delegateScanPreviewCmd)
}

type delegateBundleItemJSON struct {
	BundleID          int                       `json:"bundle_id"`
	RuleSource        string                    `json:"rule_source"`
	RulePattern       string                    `json:"rule_pattern"`
	Rule              string                    `json:"rule"`
	NeedsPlan         bool                      `json:"needs_plan"`
	PlanReason        string                    `json:"plan_reason,omitempty"`
	TotalInsertions   int64                     `json:"total_insertions"`
	TotalDeletions    int64                     `json:"total_deletions"`
	TotalChangedLines int64                     `json:"total_changed_lines"`
	Files             []delegatePreviewFileJSON `json:"files"`
}

type delegateBundlesOutputJSON struct {
	SchemaVersion   string                    `json:"schema_version"`
	Mode            string                    `json:"mode"`
	Repository      string                    `json:"repository"`
	From            string                    `json:"from,omitempty"`
	To              string                    `json:"to,omitempty"`
	Commit          string                    `json:"commit,omitempty"`
	MergeBase       string                    `json:"merge_base,omitempty"`
	Background      string                    `json:"background,omitempty"`
	TotalFiles      int                       `json:"total_files"`
	ReviewableCount int                       `json:"reviewable_count"`
	ExcludedCount   int                       `json:"excluded_count"`
	TotalInsertions int64                     `json:"total_insertions"`
	TotalDeletions  int64                     `json:"total_deletions"`
	BundleCount     int                       `json:"bundle_count"`
	Bundles         []delegateBundleItemJSON  `json:"bundles"`
	ExcludedFiles   []delegatePreviewFileJSON `json:"excluded_files"`
}

func buildDelegateBundles(
	reviewable []delegatePreviewFileJSON,
	ruleGroups []delegate.RuleGroup,
	maxFiles, maxLines, planFileThreshold, planGroupThreshold int,
) []delegateBundleItemJSON {
	if maxFiles <= 0 {
		maxFiles = 6
	}
	if maxLines <= 0 {
		maxLines = 400
	}
	byPath := make(map[string][]delegatePreviewFileJSON, len(reviewable))
	for _, f := range reviewable {
		byPath[f.Path] = append(byPath[f.Path], f)
	}

	bundles := make([]delegateBundleItemJSON, 0)
	seen := make(map[string]bool)

	for _, rg := range ruleGroups {
		dirOrder := make([]string, 0)
		byDir := make(map[string][]delegatePreviewFileJSON)
		for _, p := range rg.Files {
			if seen[p] {
				continue
			}
			seen[p] = true
			entries := byPath[p]
			if len(entries) == 0 {
				continue
			}
			dir := path.Dir(p)
			if _, ok := byDir[dir]; !ok {
				dirOrder = append(dirOrder, dir)
			}
			byDir[dir] = append(byDir[dir], entries...)
		}
		sort.Strings(dirOrder)

		var curFiles []delegatePreviewFileJSON
		var curIns, curDel int64
		flush := func() {
			if len(curFiles) == 0 {
				return
			}
			var maxSingle int64
			for _, f := range curFiles {
				churn := f.Insertions + f.Deletions
				if churn > maxSingle {
					maxSingle = churn
				}
			}
			total := curIns + curDel
			needsPlan := false
			planReason := ""
			if planFileThreshold > 0 && maxSingle >= int64(planFileThreshold) {
				needsPlan = true
				planReason = fmt.Sprintf("file_churn>=%d", planFileThreshold)
			} else if planGroupThreshold > 0 && len(curFiles) >= 2 && total >= int64(planGroupThreshold) {
				needsPlan = true
				planReason = fmt.Sprintf("group_churn>=%d", planGroupThreshold)
			}
			bundles = append(bundles, delegateBundleItemJSON{
				BundleID:          len(bundles) + 1,
				RuleSource:        rg.Source,
				RulePattern:       rg.Pattern,
				Rule:              rg.Text,
				NeedsPlan:         needsPlan,
				PlanReason:        planReason,
				TotalInsertions:   curIns,
				TotalDeletions:    curDel,
				TotalChangedLines: total,
				Files:             curFiles,
			})
			curFiles = nil
			curIns = 0
			curDel = 0
		}

		for _, dir := range dirOrder {
			for _, f := range byDir[dir] {
				churn := f.Insertions + f.Deletions
				if len(curFiles) > 0 && (len(curFiles) >= maxFiles || (curIns+curDel+churn) > int64(maxLines)) {
					flush()
				}
				curFiles = append(curFiles, f)
				curIns += f.Insertions
				curDel += f.Deletions
			}
		}
		flush()
	}

	return bundles
}

func executeDelegateBundle(opts delegateBundleOptions) error {
	dc, err := loadDelegateContext(opts.delegateOptions)
	if err != nil {
		return err
	}
	ctx := context.Background()
	preview, err := dc.preview(ctx)
	if err != nil {
		return fmt.Errorf("preview failed: %w", err)
	}

	revFiles := previewFiles(preview, true)
	excFiles := previewFiles(preview, false)
	paths := make([]string, 0, len(revFiles))
	seenPath := make(map[string]bool, len(revFiles))
	for _, f := range revFiles {
		if !seenPath[f.Path] {
			seenPath[f.Path] = true
			paths = append(paths, f.Path)
		}
	}

	var ruleGroups []delegate.RuleGroup
	if len(paths) > 0 {
		ruleGroups = delegate.GroupRules(dc.resolver(), paths)
	}
	bundles := buildDelegateBundles(
		revFiles,
		ruleGroups,
		opts.maxFiles,
		opts.maxLines,
		opts.planFileThreshold,
		opts.planGroupThreshold,
	)

	out := delegateBundlesOutputJSON{
		SchemaVersion:   delegateSchemaVersion,
		Mode:            dc.reviewMode(),
		Repository:      dc.cc.RepoDir,
		From:            dc.opts.from,
		To:              dc.opts.to,
		Commit:          dc.opts.commit,
		MergeBase:       dc.mergeBase(ctx),
		Background:      dc.opts.background,
		TotalFiles:      preview.TotalFiles,
		ReviewableCount: preview.ReviewableCount,
		ExcludedCount:   preview.ExcludedCount,
		TotalInsertions: preview.TotalInsertions,
		TotalDeletions:  preview.TotalDeletions,
		BundleCount:     len(bundles),
		Bundles:         bundles,
		ExcludedFiles:   excFiles,
	}

	if opts.format == "json" {
		return writeDelegateJSON(out)
	}

	fmt.Printf("# Delegate Bundles (%d bundles, %d reviewable / %d total)\n\n", out.BundleCount, out.ReviewableCount, out.TotalFiles)
	for _, b := range out.Bundles {
		planTag := "no"
		if b.NeedsPlan {
			planTag = "yes (" + b.PlanReason + ")"
		}
		fmt.Printf("## Bundle %d [%s] (plan: %s, +%d/-%d)\n", b.BundleID, b.RulePattern, planTag, b.TotalInsertions, b.TotalDeletions)
		for _, f := range b.Files {
			fmt.Printf("- `%s` [%s] +%d/-%d\n", f.Path, f.Status, f.Insertions, f.Deletions)
		}
		fmt.Println()
	}
	return nil
}

type delegateAnchoredCommentJSON struct {
	model.LlmComment
	Anchored bool `json:"anchored"`
}

type delegatePositionOutputJSON struct {
	SchemaVersion   string                        `json:"schema_version"`
	Mode            string                        `json:"mode"`
	Repository      string                        `json:"repository"`
	TotalCount      int                           `json:"total_count"`
	AnchoredCount   int                           `json:"anchored_count"`
	UnanchoredCount int                           `json:"unanchored_count"`
	Comments        []delegateAnchoredCommentJSON `json:"comments"`
}

func parseCandidateComments(raw []byte) ([]model.LlmComment, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return []model.LlmComment{}, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var list []model.LlmComment
		if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
			return nil, fmt.Errorf("parse comments array: %w", err)
		}
		return list, nil
	}
	var wrapper struct {
		Comments []model.LlmComment `json:"comments"`
	}
	if err := json.Unmarshal([]byte(trimmed), &wrapper); err != nil {
		return nil, fmt.Errorf("parse comments object: %w", err)
	}
	return wrapper.Comments, nil
}

func (dc *delegateContext) diffProvider() *diff.Provider {
	switch {
	case dc.opts.commit != "":
		return diff.NewCommitProvider(dc.cc.RepoDir, dc.opts.commit, dc.cc.GitRunner)
	case dc.opts.from != "" && dc.opts.to != "":
		return diff.NewProvider(dc.cc.RepoDir, dc.opts.from, dc.opts.to, dc.cc.GitRunner)
	default:
		return diff.NewWorkspaceProvider(dc.cc.RepoDir, dc.cc.GitRunner)
	}
}

func executeDelegatePosition(opts delegatePositionOptions, stdin io.Reader) error {
	dc, err := loadDelegateContext(opts.delegateOptions)
	if err != nil {
		return err
	}

	var raw []byte
	if opts.inputPath != "" {
		raw, err = os.ReadFile(opts.inputPath)
	} else {
		raw, err = io.ReadAll(stdin)
	}
	if err != nil {
		return fmt.Errorf("read candidate comments: %w", err)
	}

	comments, err := parseCandidateComments(raw)
	if err != nil {
		return err
	}
	if opts.force {
		for i := range comments {
			comments[i].StartLine = 0
			comments[i].EndLine = 0
		}
	}

	ctx := context.Background()
	diffs, err := dc.diffProvider().GetDiff(ctx)
	if err != nil {
		return fmt.Errorf("load diffs for positioning: %w", err)
	}

	resolved := diff.ResolveLineNumbers(comments, diffs)
	out := delegatePositionOutputJSON{
		SchemaVersion: delegateSchemaVersion,
		Mode:          dc.reviewMode(),
		Repository:    dc.cc.RepoDir,
		TotalCount:    len(resolved),
		Comments:      make([]delegateAnchoredCommentJSON, 0, len(resolved)),
	}
	for _, c := range resolved {
		anchored := c.StartLine > 0 && c.EndLine > 0
		if anchored {
			out.AnchoredCount++
		} else {
			out.UnanchoredCount++
		}
		out.Comments = append(out.Comments, delegateAnchoredCommentJSON{
			LlmComment: c,
			Anchored:   anchored,
		})
	}

	if opts.format == "json" {
		return writeDelegateJSON(out)
	}
	fmt.Printf("# Positioned Comments (%d anchored / %d total)\n\n", out.AnchoredCount, out.TotalCount)
	for _, c := range out.Comments {
		status := "anchored"
		if !c.Anchored {
			status = "unanchored"
		}
		fmt.Printf("- `%s:%d-%d` [%s] (%s) %s\n", c.Path, c.StartLine, c.EndLine, status, c.Severity, c.Content)
	}
	return nil
}

func executeDelegateScanPreview(opts delegateScanPreviewOptions, paths []string) error {
	cc, err := loadCommonContext(opts.repoDir, opts.rulePath, "", 0, opts.maxGitProcs, true)
	if err != nil {
		return err
	}
	applyCLIExcludes(cc, splitPaths(opts.excludes))

	bg, err := resolveBackground(cc.RepoDir, opts.background, opts.backgroundFile, "")
	if err != nil {
		return err
	}

	scanTpl, err := template.LoadScanDefault()
	if err != nil {
		return fmt.Errorf("load scan template: %w", err)
	}

	ctx := context.Background()
	preview, err := scan.Preview(ctx, scan.Args{
		RepoDir:          cc.RepoDir,
		Paths:            paths,
		FileFilter:       cc.FileFilter,
		GitRunner:        cc.GitRunner,
		MaxFileSizeBytes: scanTpl.MaxFileSizeBytes,
		Template:         *scanTpl,
	})
	if err != nil {
		return fmt.Errorf("scan preview failed: %w", err)
	}

	revFiles := make([]delegatePreviewFileJSON, 0, preview.ReviewableCount)
	excFiles := make([]delegatePreviewFileJSON, 0, preview.ExcludedCount)
	revPaths := make([]string, 0, preview.ReviewableCount)
	for _, e := range preview.Entries {
		item := delegatePreviewFileJSON{
			Path:          e.Path,
			Status:        e.Status,
			Insertions:    e.Insertions,
			Deletions:     e.Deletions,
			ExcludeReason: string(e.ExcludeReason),
		}
		if e.WillReview {
			revFiles = append(revFiles, item)
			revPaths = append(revPaths, e.Path)
		} else {
			excFiles = append(excFiles, item)
		}
	}

	var ruleGroups []delegate.RuleGroup
	if len(revPaths) > 0 {
		ruleGroups = delegate.GroupRules(cc.Resolver, revPaths)
	}
	bundles := buildDelegateBundles(
		revFiles,
		ruleGroups,
		opts.maxFiles,
		opts.maxLines,
		opts.planLineThreshold,
		0,
	)

	out := delegateBundlesOutputJSON{
		SchemaVersion:   delegateSchemaVersion,
		Mode:            "scan",
		Repository:      cc.RepoDir,
		Background:      bg,
		TotalFiles:      preview.TotalFiles,
		ReviewableCount: preview.ReviewableCount,
		ExcludedCount:   preview.ExcludedCount,
		TotalInsertions: preview.TotalInsertions,
		TotalDeletions:  preview.TotalDeletions,
		BundleCount:     len(bundles),
		Bundles:         bundles,
		ExcludedFiles:   excFiles,
	}
	if opts.format == "json" {
		return writeDelegateJSON(out)
	}
	fmt.Printf("# Delegate Scan Bundles (%d bundles, %d reviewable / %d total)\n\n", out.BundleCount, out.ReviewableCount, out.TotalFiles)
	for _, b := range out.Bundles {
		fmt.Printf("## Bundle %d [%s] (plan: %v, lines: %d)\n", b.BundleID, b.RulePattern, b.NeedsPlan, b.TotalInsertions)
		for _, f := range b.Files {
			fmt.Printf("- `%s` (%d lines)\n", f.Path, f.Insertions)
		}
		fmt.Println()
	}
	return nil
}
