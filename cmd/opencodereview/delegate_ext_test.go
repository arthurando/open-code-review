// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package main

import (
	"testing"

	"github.com/alibaba/open-code-review/internal/delegate"
)

func TestBuildDelegateBundles_SplitsAndTriggersPlan(t *testing.T) {
	files := []delegatePreviewFileJSON{
		{Path: "pkg/a/one.go", Status: "modified", Insertions: 30, Deletions: 5},
		{Path: "pkg/a/two.go", Status: "modified", Insertions: 60, Deletions: 10},
		{Path: "pkg/b/three.go", Status: "modified", Insertions: 10, Deletions: 2},
	}
	groups := []delegate.RuleGroup{
		{ID: 1, Source: "builtin", Pattern: "*.go", Files: []string{"pkg/a/one.go", "pkg/a/two.go", "pkg/b/three.go"}, Text: "go rules"},
	}

	bundles := buildDelegateBundles(files, groups, 2, 400, 50, 100)
	if len(bundles) != 2 {
		t.Fatalf("expected 2 bundles, got %d", len(bundles))
	}
	if !bundles[0].NeedsPlan || bundles[0].PlanReason != "file_churn>=50" {
		t.Fatalf("expected bundle 0 to require plan (file_churn>=50), got needs=%v reason=%q", bundles[0].NeedsPlan, bundles[0].PlanReason)
	}
	if bundles[1].NeedsPlan {
		t.Fatalf("expected bundle 1 not to require plan, got reason=%q", bundles[1].PlanReason)
	}
}

func TestBuildDelegateBundles_GroupPlanThreshold(t *testing.T) {
	files := []delegatePreviewFileJSON{
		{Path: "src/a.ts", Status: "modified", Insertions: 35, Deletions: 5},
		{Path: "src/b.ts", Status: "modified", Insertions: 35, Deletions: 5},
		{Path: "src/c.ts", Status: "modified", Insertions: 30, Deletions: 0},
	}
	groups := []delegate.RuleGroup{
		{ID: 1, Source: "builtin", Pattern: "*.ts", Files: []string{"src/a.ts", "src/b.ts", "src/c.ts"}, Text: "ts rules"},
	}

	bundles := buildDelegateBundles(files, groups, 6, 400, 50, 100)
	if len(bundles) != 1 {
		t.Fatalf("expected 1 bundle, got %d", len(bundles))
	}
	if !bundles[0].NeedsPlan || bundles[0].PlanReason != "group_churn>=100" {
		t.Fatalf("expected group_churn>=100 plan trigger, got needs=%v reason=%q", bundles[0].NeedsPlan, bundles[0].PlanReason)
	}
}

func TestParseCandidateComments_ArrayAndObject(t *testing.T) {
	arr, err := parseCandidateComments([]byte(`[{"path":"a.go","content":"bug","existing_code":"x := 1","severity":"high"}]`))
	if err != nil || len(arr) != 1 || arr[0].Path != "a.go" {
		t.Fatalf("unexpected array parse result: %+v, err=%v", arr, err)
	}

	obj, err := parseCandidateComments([]byte(`{"comments":[{"path":"b.go","content":"bug2","existing_code":"y := 2"}]}`))
	if err != nil || len(obj) != 1 || obj[0].Path != "b.go" {
		t.Fatalf("unexpected object parse result: %+v, err=%v", obj, err)
	}
}
