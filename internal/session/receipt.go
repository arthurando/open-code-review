// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// A review receipt tells a local pre-push guard that the committed tree of a
// repository had a review. The guard reads the file; the key is the tree ID.
const (
	receiptTTL  = 24 * time.Hour
	maxReceipts = 100
)

type receiptEntry struct {
	At   int64  `json:"at"` // Unix milliseconds
	Repo string `json:"repo"`
}

type receiptRun struct {
	file, tree, repo string
}

// pendingReceipt belongs to the one command that this process runs. It is nil
// when the command is no review or can no longer prove one.
var pendingReceipt *receiptRun

// ReceiptFile returns OCR_RECEIPT_FILE, or the cache file of an existing
// ~/.claude directory. It returns "" on a machine that has neither: receipts
// are off there.
func ReceiptFile() string {
	if file := os.Getenv("OCR_RECEIPT_FILE"); file != "" {
		return file
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	dir := filepath.Join(home, ".claude")
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return filepath.Join(dir, "cache", "ocr-receipts.json")
}

// BeginReceipt notes the committed tree before the review reads anything, so a
// commit made while the review runs is not certified.
func BeginReceipt(repoDir string) {
	file := ReceiptFile()
	if file == "" {
		return
	}
	dir, err := filepath.Abs(repoDir)
	if err != nil {
		return
	}
	tree, err := exec.Command("git", "-C", dir, "rev-parse", "--verify", "--quiet", "HEAD^{tree}").Output()
	if err != nil {
		return
	}
	pendingReceipt = &receiptRun{file: file, tree: strings.TrimSpace(string(tree)), repo: filepath.Base(dir)}
}

// WithholdReceipt is for a run that exits successfully without a complete
// review.
func WithholdReceipt(reason string) {
	if pendingReceipt == nil {
		return
	}
	pendingReceipt = nil
	fmt.Fprintf(os.Stderr, "[ocr] no review receipt: %s\n", reason)
}

// WriteReceipt records the pending receipt. Call it only when the run
// succeeded.
func WriteReceipt() error {
	run := pendingReceipt
	pendingReceipt = nil
	if run == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(run.file), 0o755); err != nil {
		return err
	}
	// The rename replaces the receipt file, so the lock needs a file of its own.
	lock, err := os.OpenFile(run.file+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := lockExclusive(lock); err != nil {
		return err
	}
	defer unlock(lock)

	receipts, err := loadReceipts(run.file)
	if err != nil {
		return err
	}
	now := time.Now()
	receipts[run.tree] = receiptEntry{At: now.UnixMilli(), Repo: run.repo}
	return replaceReceipts(run.file, newestReceipts(receipts, now))
}

// loadReceipts drops what the guard cannot use either: the file is a cache.
func loadReceipts(file string) (map[string]receiptEntry, error) {
	receipts := map[string]receiptEntry{}
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return receipts, nil
	}
	if err != nil {
		return nil, err
	}
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(data, &raw)
	for tree, value := range raw {
		var entry receiptEntry
		if json.Unmarshal(value, &entry) == nil {
			receipts[tree] = entry
		}
	}
	return receipts, nil
}

func newestReceipts(receipts map[string]receiptEntry, now time.Time) map[string]receiptEntry {
	oldest := now.Add(-receiptTTL).UnixMilli()
	trees := make([]string, 0, len(receipts))
	for tree, entry := range receipts {
		if entry.At >= oldest {
			trees = append(trees, tree)
		}
	}
	sort.Slice(trees, func(i, j int) bool { return receipts[trees[i]].At > receipts[trees[j]].At })
	kept := make(map[string]receiptEntry, maxReceipts)
	for _, tree := range trees[:min(len(trees), maxReceipts)] {
		kept[tree] = receipts[tree]
	}
	return kept
}

func replaceReceipts(file string, receipts map[string]receiptEntry) error {
	data, err := json.MarshalIndent(receipts, "", "  ")
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(file), ".ocr-receipts-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(append(data, '\n'))
	if err = errors.Join(err, temp.Close()); err != nil {
		return err
	}
	return os.Rename(temp.Name(), file)
}
