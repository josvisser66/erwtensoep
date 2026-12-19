package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestRestoreCommandCollisions(t *testing.T) {
	previousOptions, previousOutputDir := options, outputDir
	t.Cleanup(func() { options, outputDir = previousOptions, previousOutputDir })
	opts, sb := savedVersionArchive(t)
	options = opts
	// Merge a second source so the file and its descendant have valid IDs.
	source := t.TempDir()
	if err := os.Mkdir(filepath.Join(source, "a.txt"), 0700); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(source, "a.txt", "child.txt")
	for i, contents := range []string{"old", "new contents"} {
		if err := os.WriteFile(child, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(int64(100*(i+1)), 0)
		if err := os.Chtimes(child, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if _, failures, err := sb.Merge(source); err != nil || failures != 0 {
			t.Fatalf("merge: %d failures, %v", failures, err)
		}
	}
	if err := sb.Write(); err != nil {
		t.Fatal(err)
	}
	for _, operand := range []string{"a.txt", "a.txt/"} {
		outputDir = t.TempDir()
		cmd := &cobra.Command{}
		cmd.Flags().Bool("latest", false, "")
		cmd.SetIn(strings.NewReader("2\n"))
		var out bytes.Buffer
		cmd.SetOut(&out)
		if err := restoreCmd.RunE(cmd, []string{operand}); err != nil {
			t.Fatalf("restore %s: %v", operand, err)
		}
		file := operand
		if strings.HasSuffix(operand, "/") {
			file += "child.txt"
		}
		if data, err := os.ReadFile(filepath.Join(outputDir, file)); err != nil || string(data) != "old" {
			t.Fatalf("restore %s: %q, %v", operand, data, err)
		}
		if strings.Count(out.String(), "Saved versions of") != 1 || !strings.Contains(out.String(), "Saved versions of \"/"+file+"\"") {
			t.Fatalf("wrong object offered for version selection: %s", out.String())
		}
	}
	for _, latest := range []bool{false, true} {
		for _, operands := range [][]string{{"a.txt", "a.txt/"}, {"*.txt", "a.txt/*"}} {
			outputDir = filepath.Join(t.TempDir(), "not-created")
			cmd := &cobra.Command{}
			cmd.Flags().Bool("latest", latest, "")
			// Any attempt to read before detecting the conflict fails the test.
			cmd.SetIn(removalInputFailure{})
			var out bytes.Buffer
			cmd.SetOut(&out)
			if err := restoreCmd.RunE(cmd, operands); err == nil || !strings.Contains(err.Error(), "restore path conflict") {
				t.Fatalf("restore %v latest=%t: %v", operands, latest, err)
			}
			if out.Len() != 0 {
				t.Fatalf("conflicting restore prompted: %s", out.String())
			}
			if _, err := os.Stat(outputDir); !os.IsNotExist(err) {
				t.Fatalf("conflicting restore created output: %v", err)
			}
		}
	}
}
