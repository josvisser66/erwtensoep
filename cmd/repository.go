package main

import (
	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
)

// Command policy is evaluated before opening a backend or asking for secrets.
type commandPolicy struct {
	mode               fs.OpenMode
	writes, historical bool
}

var policies = map[string]commandPolicy{
	"init":       {mode: fs.CreateNew, writes: true},
	"merge":      {mode: fs.OpenOrCreate, writes: true},
	"merge_repo": {mode: fs.OpenOrCreate, writes: true},
	"replicate":  {mode: fs.OpenOrCreate, writes: true},
	"migrate":    {mode: fs.CreateNew, writes: true},
	"fsck":       {mode: fs.OpenForRecovery},
	"recover":    {mode: fs.OpenForRecovery, writes: true},
	"rebuild":    {mode: fs.OpenForRecovery, writes: true},
	"ln":         {mode: fs.OpenExisting, writes: true},
	"rm":         {mode: fs.OpenExisting, writes: true},
	"passwd":     {mode: fs.OpenExisting, writes: true},
	"gc":         {mode: fs.OpenExisting, writes: true},
	"prune":      {mode: fs.OpenExisting, writes: true},
	"heal":       {mode: fs.OpenExisting, writes: true},
	"ls":         {mode: fs.OpenExisting, historical: true},
	"file":       {mode: fs.OpenExisting, historical: true},
	"restore":    {mode: fs.OpenExisting, historical: true},
	"stats":      {mode: fs.OpenExisting, historical: true},
	"verify":     {mode: fs.OpenExisting, historical: true},
	"cli":        {mode: fs.OpenExisting, historical: true},
	"mc":         {mode: fs.OpenExisting, historical: true},
	"history":    {mode: fs.OpenExisting},
	"mount":      {mode: fs.OpenExisting, historical: true},
	"export":     {mode: fs.OpenExisting, historical: true},
	"diff":       {mode: fs.OpenExisting, historical: true},
}

func commandKey(cmd *cobra.Command) string {
	if parent := cmd.Parent(); parent != nil && (parent.Name() == "snapshot" || parent.Name() == "tombstone") {
		return parent.Name()
	}
	return cmd.Name()
}
func policyFor(cmd *cobra.Command) commandPolicy {
	if commandKey(cmd) == "tombstone" {
		return commandPolicy{mode: fs.OpenExisting, writes: cmd.Name() == "add" || cmd.Name() == "remove"}
	}
	if commandKey(cmd) == "snapshot" {
		return commandPolicy{mode: fs.OpenExisting, writes: cmd.Name() != "list"}
	}
	p, ok := policies[cmd.Name()]
	if !ok {
		p.mode = fs.OpenExisting
	}
	if cmd.Name() == "recover" {
		list, _ := cmd.Flags().GetBool("list-indexes")
		locks, _ := cmd.Flags().GetBool("list-locks")
		p.writes = !list && !locks
	}
	return p
}
func init() {
	var version int
	c := &cobra.Command{Use: "init", Short: "Create an empty repository and persist the selected format and encryption policy", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		return fs.Initialize(options, version)
	}}
	c.Flags().IntVar(&version, "archive-version", 1, "Archive format (0 or 1)")
	addEncryptionFlags(c, false)
	rootCmd.AddCommand(c)
}
