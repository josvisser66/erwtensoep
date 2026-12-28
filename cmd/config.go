package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/fs"
	"josvisser.nl/erwtensoep/internal/storage"
)

// Repository names are shared by all commands. A command section can select
// a different default name with archive-dir.
type namedRepository struct {
	URL      string `json:"url"`
	ReadOnly bool   `json:"read-only,omitempty"`
}

type repositoryAliases map[string]namedRepository

// Resolve only repository operands, leaving merge sources and archive entry
// names literal. The storage layer handles URLs and bare paths as usual.
func (aliases repositoryAliases) resolve(location string) (namedRepository, error) {
	name, named := strings.CutPrefix(location, "@")
	if !named {
		return namedRepository{URL: location}, nil
	}
	if strings.TrimSpace(name) == "" {
		return namedRepository{}, errors.New("missing repository name after @")
	}
	repo, ok := aliases[name]
	if !ok {
		return namedRepository{}, fmt.Errorf("unknown repository %q (define it under repositories in ~/.erwtensoep.json or use ./ for a literal path)", location)
	}
	if strings.TrimSpace(repo.URL) == "" {
		return namedRepository{}, fmt.Errorf("repository %q requires a nonempty url in ~/.erwtensoep.json", location)
	}
	if strings.HasPrefix(repo.URL, "@") {
		return namedRepository{}, fmt.Errorf("repository %q must point directly to a URL or path (nested @names are unsupported)", location)
	}
	return repo, nil
}

type config struct {
	CacheBytes      *int64  `json:"index-cache-bytes"`
	Encrypt         *bool   `json:"encrypt"`
	VerifyTransfers *bool   `json:"verify-transfers"`
	Init            *config `json:"init"`
	Snapshot        *config `json:"snapshot"`
	Tombstone       *config `json:"tombstone"`
	Passwd          *config `json:"passwd"`
	Gc              *config `json:"gc"`
	Prune           *config `json:"prune"`
	Heal            *config `json:"heal"`
	Replicate       *config `json:"replicate"`
	Diff            *config `json:"diff"`
	History         *config `json:"history"`
	Export          *config `json:"export"`
	Mount           *config `json:"mount"`
	ArchiveDir      *string `json:"archive-dir"`
	StorageBackend  *string `json:"storage-backend"`
	EndpointURL     *string `json:"endpoint_url"`
	Region          *string `json:"region"`
	ChangeDetection *string `json:"change-detection"`
	Overwrite       *string `json:"overwrite"`
	MinSize         *int64  `json:"min-size"`
	MaxSize         *int64  `json:"max-size"`
	DryRun          *bool   `json:"dry-run"`
	AutoRecover     *bool   `json:"auto-recover"`
	CopyBlocks      *bool   `json:"copy_blocks"`
	ReadOnly        *bool   `json:"read-only"`
	TarPrefix       *string `json:"tar-prefix"`
	SBThreshold     *int64  `json:"sb-write-threshold"`
	OutputDir       *string `json:"output-dir"`
	Workers         *int    `json:"workers"`
	Shallow         *bool   `json:"shallow"`
	Merge           *config `json:"merge"`
	MergeRepo       *config `json:"merge_repo"`
	Migrate         *config `json:"migrate"`
	Ls              *config `json:"ls"`
	File            *config `json:"file"`
	Cli             *config `json:"cli"`
	MC              *config `json:"mc"`
	MCP             *config `json:"mcp"`
	Ln              *config `json:"ln"`
	Rm              *config `json:"rm"`
	Restore         *config `json:"restore"`
	Verify          *config `json:"verify"`
	Compare         *config `json:"compare"`
	Fsck            *config `json:"fsck"`
	Stats           *config `json:"stats"`
	Rebuild         *config `json:"rebuild"`
	Recover         *config `json:"recover"`
	Hello           *config `json:"hello"`
	Recipe          *config `json:"recipe"`

	Repositories  repositoryAliases                `json:"repositories"`
	AzureAccounts map[string]storage.AzureAccount  `json:"azure-accounts"`
	S3Buckets     map[string]storage.S3Bucket      `json:"s3-buckets"`
	S3Credentials map[string]storage.S3Credentials `json:"s3-credentials"` // Legacy credentials-only format.
}

func configPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".erwtensoep.json"), nil
}

func readConfigFile() ([]byte, error) {
	path, err := configPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return data, nil
}

func loadConfig() (*config, error) {
	data, err := readConfigFile()
	if err != nil || data == nil {
		return nil, err
	}
	return decodeConfig(data)
}

// Return the top-level aliases for lookup after flags, command defaults and
// positional compare arguments have selected the actual repository operands.
func applyConfig(cmd *cobra.Command) (repositoryAliases, error) {
	if err := prepareOperation(cmd); err != nil {
		return nil, err
	}
	options.S3.Buckets = nil
	options.Azure.Accounts = nil
	options.S3.OverrideEndpoint = cmd.Flags().Changed("endpoint-url")
	options.S3.OverrideRegion = cmd.Flags().Changed("region")
	cfg, err := loadConfig()
	if err != nil || cfg == nil {
		return nil, err
	}

	// Both repositories share one unlock, even across storage providers.
	key := &configKey{password: configPassword(cmd)}
	section := cfg.sections()[commandKey(cmd)]
	// Validate the settings used by this invocation. Unrelated credentials
	// and aliases stay lazy, including credentials in another command.
	if section != nil {
		allowed := configDefaults(commandKey(cmd))
		for name := range section.values() {
			if _, ok := allowed[name]; !ok {
				return nil, fmt.Errorf("%s does not support %s", commandKey(cmd), name)
			}
		}
	}
	cfg.deferEncryptedCredentials("", key)
	if section != nil {
		section.deferEncryptedCredentials(commandKey(cmd), key)
	}
	applyConfigSection(cmd, cfg)
	applyConfigSection(cmd, section)
	return cfg.Repositories, nil
}

// Keep command selection and the settings inspected by config in sync.
func (cfg *config) sections() map[string]*config {
	return map[string]*config{
		"init": cfg.Init, "snapshot": cfg.Snapshot, "passwd": cfg.Passwd, "gc": cfg.Gc, "prune": cfg.Prune, "heal": cfg.Heal, "replicate": cfg.Replicate, "diff": cfg.Diff, "history": cfg.History, "export": cfg.Export, "mount": cfg.Mount,
		"tombstone": cfg.Tombstone,
		"merge":     cfg.Merge, "merge_repo": cfg.MergeRepo, "migrate": cfg.Migrate, "ls": cfg.Ls, "cli": cfg.Cli, "mc": cfg.MC, "mcp": cfg.MCP,
		"file": cfg.File, "ln": cfg.Ln, "rm": cfg.Rm, "restore": cfg.Restore, "verify": cfg.Verify,
		"compare": cfg.Compare, "fsck": cfg.Fsck, "stats": cfg.Stats,
		"rebuild": cfg.Rebuild, "recover": cfg.Recover, "hello": cfg.Hello, "recipe": cfg.Recipe,
	}
}

func applyConfigSection(cmd *cobra.Command, cfg *config) {
	if cfg == nil {
		return
	}
	cfg.mergeBuckets(&options.S3)
	cfg.mergeAzure(&options.Azure)
	for name, value := range cfg.values() {
		flag := cmd.Flag(name)
		if flag != nil && !flag.Changed {
			_ = flag.Value.Set(fmt.Sprint(value))
		}
	}
}

func (cfg *config) mergeAzure(opts *storage.AzureOptions) {
	if len(cfg.AzureAccounts) > 0 && opts.Accounts == nil {
		opts.Accounts = make(map[string]storage.AzureAccount)
	}
	for name, layer := range cfg.AzureAccounts {
		a := opts.Accounts[name]
		if layer.Server != nil {
			a.Server = layer.Server
		}
		if layer.Tier != nil {
			a.Tier = layer.Tier
		}
		if layer.Credentials != nil {
			a.Credentials = layer.Credentials
		}
		opts.Accounts[name] = a
	}
}

func (cfg *config) mergeBuckets(s3 *storage.S3Options) {
	// Overlay individual settings, keeping each credential pair together.
	// Within a section, s3-buckets takes precedence over s3-credentials.
	if s3.Buckets == nil && (len(cfg.S3Buckets) > 0 || len(cfg.S3Credentials) > 0) {
		s3.Buckets = make(map[string]storage.S3Bucket)
	}
	for name, credentials := range cfg.S3Credentials {
		bucket := s3.Buckets[name]
		bucket.Credentials = &credentials
		s3.Buckets[name] = bucket
	}
	for name, settings := range cfg.S3Buckets {
		bucket := s3.Buckets[name]
		if settings.Server != nil {
			bucket.Server = settings.Server
		}
		if settings.Region != nil {
			bucket.Region = settings.Region
		}
		if settings.Credentials != nil {
			bucket.Credentials = settings.Credentials
		}
		s3.Buckets[name] = bucket
	}
}

// values returns only explicitly configured scalars, including false and zero.
// Maps, credentials and command sections are handled separately.
func (cfg *config) values() map[string]any {
	v := make(map[string]any)
	addValue(v, "archive-dir", cfg.ArchiveDir)
	addValue(v, "storage-backend", cfg.StorageBackend)
	addValue(v, "endpoint_url", cfg.EndpointURL)
	addValue(v, "region", cfg.Region)
	addValue(v, "change-detection", cfg.ChangeDetection)
	addValue(v, "overwrite", cfg.Overwrite)
	addValue(v, "index-cache-bytes", cfg.CacheBytes)
	addValue(v, "encrypt", cfg.Encrypt)
	addValue(v, "verify-transfers", cfg.VerifyTransfers)
	addValue(v, "min-size", cfg.MinSize)
	addValue(v, "max-size", cfg.MaxSize)
	addValue(v, "dry-run", cfg.DryRun)
	addValue(v, "auto-recover", cfg.AutoRecover)
	addValue(v, "copy_blocks", cfg.CopyBlocks)
	addValue(v, "read-only", cfg.ReadOnly)
	addValue(v, "tar-prefix", cfg.TarPrefix)
	addValue(v, "sb-write-threshold", cfg.SBThreshold)
	addValue(v, "output-dir", cfg.OutputDir)
	addValue(v, "shallow", cfg.Shallow)
	addValue(v, "workers", cfg.Workers)
	return v
}

func addValue[T any](values map[string]any, key string, value *T) {
	if value != nil {
		values[key] = *value
	}
}

func requireArchive(cmd *cobra.Command) bool {
	switch cmd.Name() {
	case "hello", "recipe":
		return false
	default:
		return true
	}
}

// Only directory repositories can be created at a missing filesystem path.
func ensureArchiveDir(cmd *cobra.Command, dir string) error {
	if info, err := os.Stat(dir); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("archive %q is not a directory", dir)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if cmd.Name() == "init" {
		return os.MkdirAll(dir, 0700)
	}
	if options.ReadOnly || policyFor(cmd).mode == fs.OpenExisting || policyFor(cmd).mode == fs.OpenForRecovery {
		return fmt.Errorf("archive directory %q does not exist", dir)
	}
	if options.DryRun && (cmd.Name() == "merge" || cmd.Name() == "merge_repo" || cmd.Name() == "migrate" || cmd.Name() == "replicate") {
		// Preview a new destination without prompting or creating it.
		return nil
	}

	writePrompt(cmd, fmt.Sprintf("Archive directory %q does not exist. Create it? [y/N]: ", dir))
	reader := bufio.NewReader(commandInput(cmd))
	answer, readErr := reader.ReadString('\n')
	if errors.Is(readErr, context.Canceled) {
		return readErr
	}
	answer = strings.TrimSpace(strings.ToLower(answer))
	if answer != "y" && answer != "yes" {
		return errors.New("archive directory does not exist")
	}
	return os.MkdirAll(dir, 0700)
}
