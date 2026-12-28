package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/storage"
	"josvisser.nl/erwtensoep/internal/tarutil"
)

func init() {
	var check bool
	command := &cobra.Command{
		Use:   "config [COMMAND]",
		Short: "Validate ~/.erwtensoep.json and show effective settings with credentials redacted",
		Long: "Validate the complete configuration without opening a repository or contacting cloud storage.\n" +
			"Print JSON with shared defaults and command-specific differences, or name a\n" +
			"command to see its merged settings. Global flags override configured values.\n" +
			"S3 and Azure credentials are redacted. Explicit $NAME references must be set and nonempty.\n" +
			"Inspection checks encrypted fields without prompting for a password.",
		Example: "  erwtensoep config\n  erwtensoep config --check\n  erwtensoep -a @work config merge\n  erwtensoep config encrypt",
		Args:    cobra.MaximumNArgs(1),
		// Skip normal startup, including the permissive configuration loader.
		PersistentPreRun: func(*cobra.Command, []string) {},
		RunE: func(cmd *cobra.Command, args []string) error {
			data, err := readConfigFile()
			if err != nil {
				return err
			}
			cfg := &config{}
			if data == nil {
				fmt.Fprintln(cmd.ErrOrStderr(), "No ~/.erwtensoep.json found. Using built-in defaults.")
			} else if cfg, err = decodeConfig(data); err != nil {
				return fmt.Errorf("~/.erwtensoep.json: %w", err)
			}
			target := ""
			if len(args) > 0 {
				target = args[0]
			}
			report, err := configReport(cmd, cfg, target)
			if err != nil {
				return fmt.Errorf("configuration: %w", err)
			}
			if check {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), "Configuration is valid.")
				return err
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(report)
		},
	}
	command.Flags().BoolVar(&check, "check", false, "Validate only, without displaying settings")
	command.AddCommand(newConfigEncryptCommand())
	rootCmd.AddCommand(command)
}

// The config command bypasses applyConfig, so the flag bindings still hold
// their registered defaults and any explicit global command-line overrides.
func configDefaults(command string) map[string]any {
	v := map[string]any{
		"archive-dir": options.ArchiveDir, "storage-backend": options.StorageBackend,
		"index-cache-bytes": options.CacheBytes, "read-only": options.ReadOnly, "tar-prefix": options.TarPrefix,
		"endpoint_url": options.S3.EndpointURL, "region": options.S3.Region,
	}
	if command == "merge" || command == "merge_repo" || command == "migrate" || command == "verify" {
		v["workers"] = options.Workers
	}
	switch command {
	case "init", "merge", "merge_repo", "migrate", "replicate":
		v["encrypt"] = false
	}
	if command == "merge_repo" {
		v["verify-transfers"] = false
	}
	if command == "merge" || command == "merge_repo" {
		v["auto-recover"] = true
	}
	switch command {
	case "merge":
		v["change-detection"] = options.ChangeDetection
		v["min-size"], v["max-size"] = options.MinSize, options.MaxSize
		v["dry-run"], v["sb-write-threshold"] = options.DryRun, options.SuperblockWriteThreshold
	case "migrate", "gc", "prune", "heal", "replicate", "tombstone":
		v["dry-run"] = options.DryRun
	case "merge_repo":
		v["copy_blocks"], v["dry-run"] = false, options.DryRun
	case "restore":
		v["overwrite"] = options.Overwrite
		v["output-dir"] = outputDir
	case "verify", "compare":
		v["shallow"] = false
	}
	return v
}

func configReport(cmd *cobra.Command, cfg *config, target string) (map[string]any, error) {
	sections := cfg.sections()
	if _, known := sections[target]; target != "" && !known {
		return nil, fmt.Errorf("unknown command %q", target)
	}
	if err := cfg.validateSection("", cfg.Repositories); err != nil {
		return nil, err
	}
	shared, err := effectiveConfig(cmd, cfg, "", nil)
	if err != nil {
		return nil, err
	}
	report := maps.Clone(shared)
	// Validate all sections before emitting anything, even for a scoped view.
	for _, name := range slices.Sorted(maps.Keys(sections)) {
		section := sections[name]
		if section != nil {
			if err := section.validateSection(name, cfg.Repositories); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}
		view, err := effectiveConfig(cmd, cfg, name, section)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if name == target {
			report = view
		} else if target == "" {
			maps.DeleteFunc(view, func(k string, v any) bool {
				// Redaction can make two different credential pairs look equal.
				if k == "azure-accounts" && section != nil && len(section.AzureAccounts) > 0 {
					return false
				}
				if k == "s3-buckets" && section != nil && (len(section.S3Buckets) > 0 || len(section.S3Credentials) > 0) {
					return false
				}
				return reflect.DeepEqual(shared[k], v)
			})
			if len(view) > 0 {
				report[name] = view
			}
		}
	}
	return report, nil
}

type configLocation struct {
	namedRepository
	storage.RepositoryLocation
}

func resolveConfigLocation(aliases repositoryAliases, address, backend string) (configLocation, error) {
	repo, err := aliases.resolve(address)
	if err != nil {
		return configLocation{}, err
	}
	loc, err := storage.ParseRepositoryLocation(repo.URL, backend)
	if err != nil || strings.TrimSpace(repo.URL) == "" || strings.ContainsRune(repo.URL, 0) {
		return configLocation{}, errors.New("invalid archive-dir or incompatible storage-backend")
	}
	return configLocation{repo, loc}, nil
}

func effectiveConfig(cmd *cobra.Command, cfg *config, command string, section *config) (map[string]any, error) {
	view := configDefaults(command)
	var azure storage.AzureOptions
	s3 := storage.S3Options{
		OverrideEndpoint: cmd.Flags().Changed("endpoint-url"),
		OverrideRegion:   cmd.Flags().Changed("region"),
	}
	for _, layer := range []*config{cfg, section} {
		if layer == nil {
			continue
		}
		layer.mergeBuckets(&s3)
		layer.mergeAzure(&azure)
		for key, value := range layer.values() {
			if _, applies := view[key]; applies && !cmd.Flags().Changed(key) {
				view[key] = value
			}
		}
	}
	if command == "merge" && view["min-size"].(int64) > view["max-size"].(int64) {
		return nil, errors.New("min-size exceeds max-size")
	}
	backend := view["storage-backend"].(string)
	if !storage.ValidBackend(backend) {
		return nil, errors.New("invalid storage-backend")
	}
	if prefix := view["tar-prefix"].(string); prefix != "" {
		if _, err := tarutil.Path(prefix, true); err != nil {
			return nil, errors.New("tar-prefix must be relative and cannot contain ..")
		}
	}
	s3.EndpointURL, s3.Region = view["endpoint_url"].(string), view["region"].(string)
	if s3.EndpointURL != "" {
		if err := storage.ValidateS3Endpoint(s3.EndpointURL); err != nil {
			return nil, fmt.Errorf("endpoint_url: %w", err)
		}
	}
	if len(cfg.Repositories) != 0 {
		view["repositories"] = cfg.Repositories
	}
	var bucket, account string
	if address := view["archive-dir"].(string); address != "" {
		loc, err := resolveConfigLocation(cfg.Repositories, address, backend)
		if err != nil {
			return nil, err
		}
		if command == "compare" && loc.Backend == "local" {
			// An absent repository is fine for offline configuration checks.
			info, _ := os.Stat(loc.Path)
			loc.Backend = loc.ComparisonBackend(info)
		}
		view["resolved-archive"], view["resolved-backend"] = loc.Path, loc.Backend
		if storage.Packed(loc.Backend) || (loc.ReadOnly && !cmd.Flags().Changed("read-only")) {
			view["read-only"] = true
		}
		if loc.Backend == "azure" {
			account, _, _, _ = storage.ParseAzureArchive(loc.Path)
		}
		if loc.Backend == "s3" {
			bucket, _, _ = storage.ParseS3Archive(loc.Path)
		}
	}
	if command == "compare" {
		view["read-only"] = true
	}
	server, region := s3.ServerRegion(bucket)
	if bucket != "" && server == "" {
		return nil, fmt.Errorf("S3 bucket %q requires a server or endpoint_url", bucket)
	}
	view["endpoint_url"], view["region"] = server, region
	if len(s3.Buckets) > 0 || bucket != "" {
		view["s3-buckets"] = redactedBuckets(s3, bucket)
	}
	if len(azure.Accounts) > 0 || account != "" {
		accounts := map[string]any{}
		add := func(name string) {
			a := azure.Accounts[name]
			item := map[string]any{"server": a.Endpoint(name), "credentials": "Microsoft Entra ID"}
			if a.Tier != nil {
				item["tier"] = *a.Tier
			}
			if c := a.Credentials; c != nil && !c.Entra {
				field := "account-key"
				if c.SASToken != "" {
					field = "sas-token"
				}
				item["credentials"] = map[string]string{field: "[redacted]"}
			}
			accounts[name] = item
		}
		for name := range azure.Accounts {
			add(name)
		}
		if account != "" {
			add(account)
		}
		view["azure-accounts"] = accounts
	}
	return view, nil
}

// Build the public projection from scratch. Never marshal S3Bucket,
// S3Credentials or the raw configuration, even for legacy entries.
func redactedBuckets(s3 storage.S3Options, selected string) map[string]any {
	buckets := make(map[string]any)
	add := func(name string) {
		server, region := s3.ServerRegion(name)
		entry := map[string]any{"server": server, "region": region, "credentials": "AWS environment"}
		if s3.Buckets[name].Credentials != nil {
			entry["credentials"] = map[string]string{"access-key": "[redacted]", "secret-key": "[redacted]"}
		}
		buckets[name] = entry
	}
	for name := range s3.Buckets {
		add(name)
	}
	if selected != "" && buckets[selected] == nil {
		add(selected)
	}
	return buckets
}
