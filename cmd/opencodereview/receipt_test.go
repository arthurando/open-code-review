// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type receiptRun struct {
	code   int
	stdout string
	stderr string
}

// TestReceiptProcess is not a test: receiptCommand re-executes this binary
// through it, because the receipt depends on the exit status of a whole run.
func TestReceiptProcess(t *testing.T) {
	if os.Getenv("OCR_TEST_RECEIPT_PROCESS") != "1" {
		t.Skip("helper process")
	}
	for i, arg := range os.Args {
		if arg == "--" {
			rootCmd.SetArgs(os.Args[i+1:])
			os.Exit(run())
		}
	}
}

func receiptCommand(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestReceiptProcess$", "--"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "OCR_TEST_RECEIPT_PROCESS=1", "OCR_ENABLE_TELEMETRY=0")
	return cmd
}

func finishReceiptRun(t *testing.T, cmd *exec.Cmd) receiptRun {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return receiptRun{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

// receiptHome gives the run a home directory, with a Claude directory in it when
// asked, and returns the receipt file that belongs to it.
func receiptHome(t *testing.T, claude bool) string {
	t.Helper()
	home := freshOCRHome(t)
	t.Setenv("OCR_RECEIPT_FILE", "")
	for _, name := range []string{"OCR_LLM_URL", "OCR_LLM_TOKEN", "OCR_LLM_MODEL", "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_MODEL"} {
		t.Setenv(name, "")
	}
	if claude {
		if err := os.Mkdir(filepath.Join(home, ".claude"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(home, ".claude", "cache", "ocr-receipts.json")
}

type receiptJSON struct {
	At   int64  `json:"at"`
	Repo string `json:"repo"`
}

func readReceipts(t *testing.T, file string) map[string]receiptJSON {
	t.Helper()
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var receipts map[string]receiptJSON
	if err := json.Unmarshal(data, &receipts); err != nil {
		t.Fatalf("receipt file is not valid JSON: %v\n%s", err, data)
	}
	return receipts
}

func headTree(t *testing.T, repo string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD^{tree}").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func commitReceiptFile(t *testing.T, repo, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	retryTestGit(t, repo, "add", name)
	retryTestGit(t, repo, "commit", "-q", "-m", name)
}

func TestReceiptWrittenAfterSuccessfulReview(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		stdin string
		llm   bool
	}{
		{name: "delegate bundle", args: []string{"delegate", "bundle", "--format", "json", "--from", "HEAD~1"}},
		{name: "delegate preview", args: []string{"delegate", "preview", "--from", "HEAD~1"}},
		{name: "delegate position", args: []string{"delegate", "position", "--from", "HEAD~1"}, stdin: "[]"},
		{name: "delegate scan-preview", args: []string{"delegate", "scan-preview"}},
		{name: "review", args: []string{"review", "--from", "HEAD~1", "--format", "json"}, llm: true},
		{name: "scan", args: []string{"scan", "--no-plan", "--no-dedup", "--no-summary", "--format", "json"}, llm: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := receiptHome(t, true)
			if tc.llm {
				startFakeLLM(t, newFakeLLM())
				file = filepath.Join(t.TempDir(), "receipts.json")
				t.Setenv("OCR_RECEIPT_FILE", file)
			}
			repo := retryTestRepo(t)
			for _, in := range []struct {
				dir  string
				args []string
			}{{repo, tc.args}, {t.TempDir(), append(append([]string{}, tc.args...), "--repo", repo)}} {
				_ = os.Remove(file)
				before := time.Now().UnixMilli()
				cmd := receiptCommand(in.dir, in.args...)
				cmd.Stdin = strings.NewReader(tc.stdin)
				got := finishReceiptRun(t, cmd)
				if got.code != 0 {
					t.Fatalf("exit %d: %s", got.code, got.stderr)
				}
				receipts := readReceipts(t, file)
				receipt, ok := receipts[headTree(t, repo)]
				if !ok || len(receipts) != 1 {
					t.Fatalf("receipts = %v, want one for the reviewed tree; stderr: %s", receipts, got.stderr)
				}
				if receipt.Repo != filepath.Base(repo) || receipt.At < before || receipt.At > time.Now().UnixMilli() {
					t.Fatalf("receipt = %+v", receipt)
				}
			}
		})
	}
}

func TestReceiptNotWrittenWithoutCompleteReview(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		stdin string
		llm   func(*fakeLLM)
		code  int
		note  bool
	}{
		{name: "unknown ref", args: []string{"delegate", "bundle", "--from", "no-such-ref"}, code: 1},
		{name: "unknown ref in preview", args: []string{"delegate", "preview", "--from", "no-such-ref"}, code: 1},
		{name: "damaged findings", args: []string{"delegate", "position", "--from", "HEAD~1"}, stdin: "[{", code: 1},
		{name: "missing scan path", args: []string{"delegate", "scan-preview", "no-such-dir"}, code: 1},
		{name: "unknown flag", args: []string{"delegate", "bundle", "--no-such-flag"}, code: 1},
		{name: "review without a provider", args: []string{"review", "--from", "HEAD~1"}, code: 1},
		{name: "scan without a provider", args: []string{"scan"}, code: 1},
		{name: "every review request fails", args: []string{"review", "--from", "HEAD~1"}, llm: (*fakeLLM).failAll, code: 1, note: true},
		{name: "scan that loses one file and exits 0", args: []string{"scan", "--no-plan", "--no-dedup", "--no-summary"}, llm: func(f *fakeLLM) { f.hardFail["b.go"] = true }, note: true},
		{name: "review that stops on its budget and exits 0", args: []string{"review", "--from", "HEAD~1", "--effort", "low", "--no-filter", "--concurrency", "1", "--max-tokens-budget", "100000"},
			llm: func(f *fakeLLM) { f.mainInputTokens = 60_000 }, note: true},
		{name: "help", args: []string{"review", "--help"}},
		{name: "delegate rule", args: []string{"delegate", "rule", "a.go"}},
		{name: "version", args: []string{"version"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receiptHome(t, true)
			if tc.llm != nil {
				srv := newFakeLLM()
				tc.llm(srv)
				startFakeLLM(t, srv)
			}
			file := filepath.Join(t.TempDir(), "receipts.json")
			t.Setenv("OCR_RECEIPT_FILE", file)
			cmd := receiptCommand(retryTestRepo(t), tc.args...)
			cmd.Stdin = strings.NewReader(tc.stdin)
			got := finishReceiptRun(t, cmd)
			if got.code != tc.code {
				t.Fatalf("exit %d, want %d: %s", got.code, tc.code, got.stderr)
			}
			if receipts := readReceipts(t, file); receipts != nil {
				t.Fatalf("receipts = %v, want none", receipts)
			}
			if noted := strings.Contains(got.stderr, "no review receipt"); noted != tc.note {
				t.Fatalf("receipt note on stderr = %v, want %v: %s", noted, tc.note, got.stderr)
			}
		})
	}
}

func TestReceiptNotWrittenForScanWithUnreadableFile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a file that this user cannot read")
	}
	file := receiptHome(t, true)
	repo := retryTestRepo(t)
	if err := os.Chmod(filepath.Join(repo, "a.go"), 0); err != nil {
		t.Fatal(err)
	}
	got := finishReceiptRun(t, receiptCommand(repo, "delegate", "scan-preview"))
	if receipts := readReceipts(t, file); got.code != 0 || receipts != nil {
		t.Fatalf("exit %d, receipts = %v, want none: %s", got.code, receipts, got.stderr)
	}
}

func TestReceiptNamesTheTreeAtTheStartOfTheRun(t *testing.T) {
	file := receiptHome(t, true)
	repo := retryTestRepo(t)
	reviewed := headTree(t, repo)
	cmd := receiptCommand(repo, "delegate", "position", "--from", "HEAD~1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// More than a pipe holds: the write returns only when the run is under way
	// and reads its findings.
	if _, err := stdin.Write(bytes.Repeat([]byte(" "), 1<<20)); err != nil {
		t.Fatal(err)
	}
	commitReceiptFile(t, repo, "late.go", "package p\n")
	if _, err := stdin.Write([]byte("[]")); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(stdin.Close(), cmd.Wait()); err != nil {
		t.Fatal(err)
	}
	receipts := readReceipts(t, file)
	if _, ok := receipts[reviewed]; !ok || len(receipts) != 1 || headTree(t, repo) == reviewed {
		t.Fatalf("receipts = %v, want only %s", receipts, reviewed)
	}
}

func TestReceiptLeavesOtherUsersAlone(t *testing.T) {
	file := receiptHome(t, false)
	repo := retryTestRepo(t)
	got := finishReceiptRun(t, receiptCommand(repo, "delegate", "bundle", "--from", "HEAD~1"))
	if got.code != 0 || got.stderr != "" {
		t.Fatalf("exit %d: %s", got.code, got.stderr)
	}
	if _, err := os.Stat(filepath.Dir(filepath.Dir(file))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a run without ~/.claude created it: %v", err)
	}
	if got := finishReceiptRun(t, receiptCommand(repo, "version")); strings.Contains(got.stdout, "receipts") {
		t.Fatalf("version output changed: %s", got.stdout)
	}
	receiptHome(t, true)
	if got := finishReceiptRun(t, receiptCommand(repo, "--version")); !strings.Contains(got.stdout, "\nreview receipts: on\n") {
		t.Fatalf("version does not name the capability: %s", got.stdout)
	}
}

func TestReceiptWriteFailureOnlyWarns(t *testing.T) {
	receiptHome(t, true)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OCR_RECEIPT_FILE", filepath.Join(blocker, "receipts.json"))
	got := finishReceiptRun(t, receiptCommand(retryTestRepo(t), "delegate", "bundle", "--from", "HEAD~1"))
	if got.code != 0 || !strings.Contains(got.stderr, "review receipt not written") {
		t.Fatalf("exit %d, stderr: %s", got.code, got.stderr)
	}
}

func TestReceiptFileKeepsNewestHundredOfOneDay(t *testing.T) {
	file := receiptHome(t, true)
	now := time.Now().UnixMilli()
	old := map[string]any{"expired": receiptJSON{At: now - 25*time.Hour.Milliseconds(), Repo: "r"}, "damaged": "x"}
	for i := range 100 {
		old[fmt.Sprintf("tree-%03d", i)] = receiptJSON{At: now - int64(i+1)*1000, Repo: "r"}
	}
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	repo := retryTestRepo(t)
	if got := finishReceiptRun(t, receiptCommand(repo, "delegate", "bundle", "--from", "HEAD~1")); got.code != 0 || got.stderr != "" {
		t.Fatalf("exit %d: %s", got.code, got.stderr)
	}
	receipts := readReceipts(t, file)
	for tree, want := range map[string]bool{headTree(t, repo): true, "tree-000": true, "tree-098": true, "tree-099": false, "expired": false, "damaged": false} {
		if _, ok := receipts[tree]; ok != want {
			t.Errorf("receipt %s kept = %v, want %v", tree, ok, want)
		}
	}
	if len(receipts) != 100 {
		t.Errorf("%d receipts, want 100", len(receipts))
	}
}

func TestReceiptParallelRunsKeepEveryEntry(t *testing.T) {
	file := receiptHome(t, true)
	const runs = 12
	var wg sync.WaitGroup
	results := make([]receiptRun, runs)
	repos := make([]string, runs)
	for i := range runs {
		repos[i] = retryTestRepo(t)
		commitReceiptFile(t, repos[i], "own.go", fmt.Sprintf("package p\n\nconst own = %d\n", i))
	}
	for i := range runs {
		wg.Go(func() {
			cmd := receiptCommand(repos[i], "delegate", "bundle", "--from", "HEAD~1")
			out, err := cmd.CombinedOutput()
			results[i] = receiptRun{stderr: fmt.Sprintf("%v: %s", err, out)}
		})
	}
	wg.Wait()
	receipts := readReceipts(t, file)
	for i, repo := range repos {
		if _, ok := receipts[headTree(t, repo)]; !ok {
			t.Errorf("run %d lost its receipt: %s", i, results[i].stderr)
		}
	}
}
