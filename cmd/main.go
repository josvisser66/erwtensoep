package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/progress"
	"josvisser.nl/erwtensoep/internal/storage"
)

var rootCmd = &cobra.Command{
	Use: "erwtensoep",
	Long: "Create, browse, and restore deduplicated archives.\n\n" +
		"Define named repositories under repositories in ~/.erwtensoep.json.\n" +
		"Give each name a url and optional read-only setting, then use it as\n" +
		"-a @name, merge_repo @source or compare @first @second.\n" +
		"Use ./@name for a literal path.\n\n" +
		"In ~/.erwtensoep.json, set server, region and credentials for each\n" +
		"bucket under s3-buckets. Credentials contain access-key and secret-key.\n" +
		"A leading $ in either key reads an environment variable. Without a\n" +
		"configured pair, S3 uses AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY.\n" +
		"For azure://account/container/prefix, use Microsoft Entra ID\n" +
		"or configure an account key or SAS token under azure-accounts.\n" +
		"Use 'erwtensoep config encrypt' to password-protect literal credentials.\n" +
		"Supply the configuration password with --config-password-file,\n" +
		"ERWTENSOEP_CONFIG_PASSWORD or the terminal prompt, in that order.\n\n" +
		"Use merge --encrypt to create an encrypted version 1 repository.\n" +
		"Use snapshot create NAME to save a generation and --snapshot NAME\n" +
		"to read it. See 'erwtensoep snapshot --help' for examples.",
	SilenceUsage: true,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		aliases, err := applyConfig(cmd)
		if err != nil {
			return err
		}
		// Reject invalid policies before opening or creating a repository.
		switch cmd.Name() {
		case "merge":
			if err := fs.ValidateChangeDetection(options.ChangeDetection); err != nil {
				return err
			}
		case "restore":
			if err := fs.ValidateOverwrite(options.Overwrite); err != nil {
				return err
			}
		}
		if !requireArchive(cmd) {
			return nil
		}
		return configureSelectedRepository(cmd, aliases)
	},
}

func configureSelectedRepository(cmd *cobra.Command, aliases repositoryAliases) error {
	if cmd.Flag("workers") != nil {
		if err := fs.ValidateWorkers(options.Workers); err != nil {
			return err
		}
	}
	repo, err := aliases.resolve(options.ArchiveDir)
	if err != nil {
		return err
	}
	options.ArchiveDir = repo.URL
	// A name can add protection to the command defaults. Only an
	// explicit --read-only=false can lift it on a writable backend.
	if repo.ReadOnly && !cmd.Flags().Changed("read-only") {
		options.ReadOnly = true
	}
	return configureRepository(cmd)
}

func init() {
	rootCmd.SetGlobalNormalizationFunc(func(_ *pflag.FlagSet, name string) pflag.NormalizedName {
		if name == "endpoint_url" {
			name = "endpoint-url"
		} else if name == "copy-blocks" {
			name = "copy_blocks"
		}
		return pflag.NormalizedName(name)
	})
	// The repository location flag is inherited by all archive commands.
	addArchiveDirFlag(rootCmd)
	addBackendFlag(rootCmd)
	rootCmd.PersistentFlags().Int64Var(&options.CacheBytes, "index-cache-bytes", 32<<20, "Bound compressed index cache per operation in bytes (-1 disables)")
	rootCmd.PersistentFlags().StringVar(&passwordFile, "password-file", "", "Read the repository password from a file instead of a terminal")
	rootCmd.PersistentFlags().String("config-password-file", "", "Read the configuration password from a file, overriding ERWTENSOEP_CONFIG_PASSWORD")
	rootCmd.PersistentFlags().StringVar(&options.Snapshot, "snapshot", "", "Open a named snapshot read-only (ls, file, restore, stats, verify, cli, mc, diff, export, mount)")
}

func configureRepository(cmd *cobra.Command) error {
	if options.CacheBytes < -1 {
		return errors.New("index-cache-bytes must be -1 or nonnegative")
	}
	loc, err := storage.ParseRepositoryLocation(options.ArchiveDir, options.StorageBackend)
	if err != nil {
		return err
	}
	if err := checkRepositoryAccess(cmd, loc); err != nil {
		return err
	}
	if loc.Backend == "local" {
		if err := ensureArchiveDir(cmd, loc.Path); err != nil {
			return err
		}
	}

	b, err := loc.Open(options.S3, options.Azure, tarOptions(cmd))
	if err != nil {
		return err
	}
	if options.ReadOnly {
		b = storage.AsReadOnly(b)
	}
	options.Password = repositoryPassword(cmd, false)
	options.Storage = b
	return nil
}

func tarOptions(cmd *cobra.Command) storage.TarOptions {
	return storage.TarOptions{Prefix: options.TarPrefix, Context: cmd.Context(), Events: options.Progress}
}

// Reject commands that write before opening/indexing the repository or asking
// to create it. Checks on a read-only repository never offer to apply repairs.
func checkRepositoryAccess(cmd *cobra.Command, loc storage.RepositoryLocation) error {
	policy := policyFor(cmd)
	options.Mode = policy.mode
	if loc.Backend == "memory" && policy.mode == fs.OpenExisting {
		options.Mode = fs.OpenOrCreate
	}
	if cmd.Flags().Changed("snapshot") && options.Snapshot == "" {
		return fmt.Errorf("snapshot name cannot be empty")
	}
	if options.Snapshot != "" {
		if !policy.historical {
			return fmt.Errorf("%s cannot use a read-only snapshot", cmd.Name())
		}
		options.ReadOnly = true
	}
	if commandKey(cmd) == "tombstone" && !policy.writes {
		options.ReadOnly = true
	}
	if cmd.Parent() != nil && cmd.Parent().Name() == "snapshot" {
		if cmd.Name() == "list" {
			options.ReadOnly = true
		}
		if (options.ReadOnly || storage.Packed(loc.Backend)) && cmd.Name() != "list" {
			return fmt.Errorf("snapshot %s requires write access: %w", cmd.Name(), storage.ErrReadOnly)
		}
	}
	if !options.ReadOnly && !storage.Packed(loc.Backend) {
		return nil
	}
	if policy.writes {
		return fmt.Errorf("%s requires write access: %w", cmd.Name(), storage.ErrReadOnly)
	}
	if cmd.Name() == "fsck" {
		yes, _ := cmd.Flags().GetBool("yes")
		if yes {
			return fmt.Errorf("fsck --yes requires write access: %w", storage.ErrReadOnly)
		}
		return cmd.Flags().Set("no", "true")
	}
	return nil
}

var (
	errPartial        = errors.New("operation incomplete")
	errArchivesDiffer = errors.New("archives differ")
	errSaveFailed     = errors.New("could not save the repository index")
)

// Keep exit status independent of human-readable error text and wrapping.
func exitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, context.Canceled):
		return 130
	case errors.Is(err, errSaveFailed):
		return 1

	case errors.Is(err, errPartial):
		return 2
	case errors.Is(err, errArchivesDiffer), errors.Is(err, errFSCKUnrepaired), errors.Is(err, fs.ErrVerification):
		return 3
	default:
		return 1
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// Restore the default signal behavior after the first interrupt so a
	// second interrupt can stop a blocked prompt or unresponsive device.
	defer stop()
	context.AfterFunc(ctx, stop)
	rootCmd.SilenceErrors = true
	cmd, err := rootCmd.ExecuteContextC(ctx)
	if ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
		err = errors.Join(ctx.Err(), err)
	}
	if err == nil {
		if progressMode == "json" {
			options.Progress.Emit(progress.Event{Operation: cmd.Name(), Phase: "finished"})
		}
		return
	}
	if progressMode == "json" {
		_ = json.NewEncoder(cmd.ErrOrStderr()).Encode(progress.Event{Operation: cmd.Name(), Phase: "error", Level: "error", Detail: err.Error()})
	} else {
		fmt.Fprintln(cmd.ErrOrStderr(), "Error:", err)
	}
	os.Exit(exitCode(err))
}
