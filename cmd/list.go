package main

import (
	"bufio"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
)

func init() {
	lsCmd.Flags().Bool("latest", false, "Use the newest saved version for file operands without prompting")
	rootCmd.AddCommand(lsCmd)
}

var lsCmd = &cobra.Command{
	Use:   "ls",
	Short: "Lists archive entries",
	Long:  "List matching archive paths with an (N versions) suffix when applicable.\nChoose a version when naming a file directly; directory and pattern listings\nshow the newest versions. Use --latest to skip version selection.",
	RunE: func(cmd *cobra.Command, args []string) error {
		index, err := fs.OpenIndex(&options)
		if err != nil {
			return err
		}
		latest, err := cmd.Flags().GetBool("latest")
		if err != nil {
			return err
		}
		var names []string
		matches := make(map[string]fs.Versions)
		visit := func(name string, versions fs.Versions) error {
			if matchesAny(name, args) {
				names = append(names, name)
				matches[name] = versions
			}
			return nil
		}
		if len(args) == 1 && args[0] != "" && !strings.ContainsAny(args[0], "*?[") {
			name := strings.TrimSuffix(filepath.ToSlash(args[0]), "/")
			exact, err := index.Lookup(name)
			if err != nil {
				return err
			}
			if len(exact) > 0 {
				if err := visit(name, exact); err != nil {
					return err
				}
			}
			if err := index.List(name+"/", visit); err != nil {
				return err
			}
		} else if err := index.List("", visit); err != nil {
			return err
		}
		v := newVersionSelector(matches, bufio.NewReader(commandInput(cmd)), cmd.OutOrStdout(), latest)
		sort.Strings(names)
		selected := make(map[string]*archiveVersion)
		for _, name := range names {
			// Overview listings stay prompt-free; exact file operands select
			// the metadata version just like interactive ls FILE.
			v.latest = true
			for _, arg := range args {
				if filepath.ToSlash(arg) == filepath.ToSlash(name) && !strings.ContainsAny(arg, "*?[") {
					v.latest = latest
				}
			}
			choice, err := v.choose(name)
			if err != nil {
				return err
			}
			selected[name] = choice
		}
		for _, name := range names {
			if choice := selected[name]; choice != nil {
				stats := choice.entry.GetFileStats()
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s %10s %s%s\n", stats.MTime.Format("2006-01-02 15:04"), stats.Size, name, versionCountSuffix(len(matches[name]))); err != nil {
					return err
				}
			}
		}
		return nil
	},
}

func versionCountSuffix(count int) string {
	if count > 1 {
		return fmt.Sprintf(" (%d versions)", count)
	}
	return ""
}

func matchesAny(path string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}

	path = filepath.ToSlash(path)
	for _, pattern := range patterns {
		p := filepath.ToSlash(pattern)
		if p == "" {
			continue
		}
		if strings.ContainsAny(p, "*?[") {
			if ok, _ := filepath.Match(p, path); ok {
				return true
			}
			continue
		}
		if path == p || strings.HasPrefix(path, strings.TrimSuffix(p, "/")+"/") {
			return true
		}
	}
	return false
}
