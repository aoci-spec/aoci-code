package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	dbcollect "github.com/aoci-spec/aoci-code/internal/dbevidence/collect"
	"github.com/aoci-spec/aoci-code/textassets"
	"github.com/spf13/cobra"
)

func init() {
	registerCommand(newDatabaseCmd())
}

func newDatabaseCmd() *cobra.Command {
	command := &cobra.Command{Use: "database", Short: cliMessage("cli.short.database")}
	command.AddCommand(newDatabaseSourceCmd(), newDatabaseSnapshotCmd(), newDatabaseInventoryCmd(),
		newDatabaseVerifyCmd(), newDatabaseBaselineCmd(), newDatabaseEvidenceCmd(), newDatabaseCognitionCmd())
	return command
}

func newDatabaseSourceCmd() *cobra.Command {
	command := &cobra.Command{Use: "source", Short: cliMessage("cli.short.database_source")}
	command.AddCommand(newDatabaseSourceAddCmd(), newDatabaseSourceListCmd(), newDatabaseSourceAccessCmd(), newDatabaseSourceInspectCmd())
	return command
}

func newDatabaseSourceAddCmd() *cobra.Command {
	var sourceID, engine, database, filePath, credentialEnv string
	var namespaces, includeNamespaces, excludeNamespaces, includeTables, excludeTables []string
	var connectTimeout, queryTimeout int
	var disabled, replace bool
	command := &cobra.Command{
		Use:   "add",
		Short: cliMessage("cli.short.database_source_add"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			defer func() {
				sourceID, engine, database, filePath, credentialEnv = "", "", "", "", ""
				namespaces, includeNamespaces, excludeNamespaces, includeTables, excludeTables = nil, nil, nil, nil, nil
				connectTimeout, queryTimeout = 10, 30
				disabled, replace = false, false
			}()
			root, err := resolveRepoRoot()
			if err != nil {
				return &ExitError{Code: ExitConfig, Msg: err.Error()}
			}
			cfg, err := config.LoadBase(root)
			if err != nil {
				return &ExitError{Code: ExitConfig, Msg: err.Error()}
			}
			if credentialEnv == "" && engine != string(dbevidence.EngineSQLite) {
				credentialEnv = dbevidence.DefaultCredentialEnv(sourceID)
			}
			source := dbevidence.SourceConfig{
				SourceID: sourceID, Engine: dbevidence.Engine(engine), Database: database, Path: filePath,
				Namespaces: namespaces, IncludeNamespaces: includeNamespaces, ExcludeNamespaces: excludeNamespaces,
				IncludeTables: includeTables, ExcludeTables: excludeTables, CredentialEnv: credentialEnv,
				ConnectTimeoutSeconds: connectTimeout, QueryTimeoutSeconds: queryTimeout, Enabled: !disabled,
			}
			if err := dbevidence.NormalizeSource(&source); err != nil {
				return &ExitError{Code: ExitConfig, MachineCode: "database_configuration_invalid", Msg: cliMessage("database.error.configuration_invalid")}
			}
			// A source AOCI cannot collect from would leave the Entries already
			// written under its id without Evidence for ever, and the whole
			// index stopped on them; they are removed first.
			if !dbevidence.EngineCollectable(source.Engine) {
				count, known := databaseEntriesOfSource(root, cfg.IndexPath, source.SourceID)
				if !known {
					return &ExitError{Code: ExitConfig, MachineCode: "database_source_entries_unverifiable",
						Msg: cliMessage("database.error.source_entries_unverifiable", source.SourceID)}
				}
				if count > 0 {
					return &ExitError{Code: ExitConfig, MachineCode: "database_source_has_entries",
						Msg: cliMessage("database.error.source_has_entries", source.SourceID, count)}
				}
			}
			found := false
			for index := range cfg.DatabaseSources {
				if cfg.DatabaseSources[index].SourceID != source.SourceID {
					continue
				}
				if !replace {
					return &ExitError{Code: ExitConfig, MachineCode: "database_source_exists", Msg: cliMessage("database.error.source_exists", source.SourceID)}
				}
				cfg.DatabaseSources[index] = source
				found = true
				break
			}
			if !found {
				cfg.DatabaseSources = append(cfg.DatabaseSources, source)
			}
			if err := config.Save(root, cfg); err != nil {
				return &ExitError{Code: ExitConfig, MachineCode: "database_configuration_write_failed", Msg: cliMessage("database.error.configuration_write_failed", source.SourceID)}
			}
			if flagJSON {
				return writeDatabaseJSON(cmd, struct {
					Version         int                     `json:"version"`
					Source          dbevidence.SourceConfig `json:"source"`
					CredentialSaved bool                    `json:"credential_saved"`
					NetworkAccessed bool                    `json:"network_accessed"`
				}{1, source, false, false})
			}
			if source.Engine == dbevidence.EngineSQLite {
				fmt.Fprintln(cmd.OutOrStdout(), cliMessage("database.source.sqlite_saved", source.SourceID, source.Path))
			} else {
				fmt.Fprintln(cmd.OutOrStdout(), cliMessage("database.source.saved", source.SourceID, source.CredentialEnv))
			}
			return nil
		},
	}
	flags := command.Flags()
	flags.StringVar(&sourceID, "source-id", "", cliMessage("database.flag.source_id"))
	flags.StringVar(&engine, "engine", "", cliMessage("database.flag.engine"))
	flags.StringVar(&database, "database-name", "", cliMessage("database.flag.database"))
	flags.StringVar(&filePath, "path", "", cliMessage("database.flag.path"))
	flags.StringSliceVar(&namespaces, "namespace", nil, cliMessage("database.flag.namespace"))
	flags.StringSliceVar(&includeNamespaces, "include-namespace", nil, cliMessage("database.flag.include_namespace"))
	flags.StringSliceVar(&excludeNamespaces, "exclude-namespace", nil, cliMessage("database.flag.exclude_namespace"))
	flags.StringSliceVar(&includeTables, "include-table", nil, cliMessage("database.flag.include_table"))
	flags.StringSliceVar(&excludeTables, "exclude-table", nil, cliMessage("database.flag.exclude_table"))
	flags.StringVar(&credentialEnv, "credential-env", "", cliMessage("database.flag.credential_env"))
	flags.IntVar(&connectTimeout, "connect-timeout", 10, cliMessage("database.flag.connect_timeout"))
	flags.IntVar(&queryTimeout, "query-timeout", 30, cliMessage("database.flag.query_timeout"))
	flags.BoolVar(&disabled, "disabled", false, cliMessage("database.flag.disabled"))
	flags.BoolVar(&replace, "replace", false, cliMessage("database.flag.replace"))
	_ = command.MarkFlagRequired("source-id")
	_ = command.MarkFlagRequired("engine")
	return command
}

func newDatabaseSourceListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: cliMessage("cli.short.database_source_list"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, cfg, err := loadDatabaseConfig()
			if err != nil {
				return err
			}
			sources := append([]dbevidence.SourceConfig{}, cfg.DatabaseSources...)
			sort.Slice(sources, func(i, j int) bool { return sources[i].SourceID < sources[j].SourceID })
			report := struct {
				Version         int                       `json:"version"`
				Sources         []dbevidence.SourceConfig `json:"sources"`
				CredentialSaved bool                      `json:"credential_saved"`
				NetworkAccessed bool                      `json:"network_accessed"`
			}{1, sources, false, false}
			if flagJSON {
				return writeDatabaseJSON(cmd, report)
			}
			if len(sources) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), cliMessage("database.source.none"))
				return nil
			}
			for _, source := range sources {
				if source.Engine == dbevidence.EngineSQLite {
					fmt.Fprintln(cmd.OutOrStdout(), cliMessage("database.source.sqlite_row", source.SourceID, source.Engine, source.Path, source.Enabled))
				} else {
					fmt.Fprintln(cmd.OutOrStdout(), cliMessage("database.source.row", source.SourceID, source.Engine, source.Database, source.CredentialEnv, source.Enabled))
				}
			}
			return nil
		},
	}
}

func newDatabaseSourceInspectCmd() *cobra.Command {
	var sourceID string
	command := &cobra.Command{
		Use:   "inspect",
		Short: cliMessage("cli.short.database_source_inspect"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, source, err := configuredDatabaseSource(sourceID)
			if err != nil {
				return err
			}
			inspection, err := dbcollect.NewCollectorAtRoot(root).Inspect(cmd.Context(), source)
			if err != nil {
				return databaseSourceExitError(err)
			}
			if flagJSON {
				return writeDatabaseJSON(cmd, inspection)
			}
			fmt.Fprintln(cmd.OutOrStdout(), cliMessage("database.inspect.summary", inspection.SourceID, inspection.Engine, inspection.VisibleTables, len(inspection.VisibleNamespaces)))
			return nil
		},
	}
	command.Flags().StringVar(&sourceID, "source", "", cliMessage("database.flag.source"))
	return command
}

func newDatabaseSourceAccessCmd() *cobra.Command {
	var sourceID string
	command := &cobra.Command{
		Use:   "access",
		Short: cliMessage("cli.short.database_source_access"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, source, err := configuredDatabaseSource(sourceID)
			if err != nil {
				return err
			}
			plan, err := dbevidence.InspectAccess(cmd.Context(), source, nil)
			if err != nil {
				return databaseSourceExitError(err)
			}
			hint := ""
			if plan.Status == dbevidence.AccessStatusActionRequired && plan.ConnectionStringExample != "" {
				hint = cliMessage("database.access.format_hint", plan.Reference, plan.ConnectionStringExample)
				plan.ActionHint = hint
			}
			if flagJSON {
				return writeDatabaseJSON(cmd, plan)
			}
			fmt.Fprintln(cmd.OutOrStdout(), cliMessage("database.access.summary", plan.SourceID, plan.Status, plan.Provider, plan.Reference, plan.NextAction))
			if hint != "" {
				fmt.Fprintln(cmd.OutOrStdout(), hint)
			}
			return nil
		},
	}
	command.Flags().StringVar(&sourceID, "source", "", cliMessage("database.flag.source"))
	return command
}

func loadDatabaseConfig() (string, *config.Config, error) {
	root, err := resolveRepoRoot()
	if err != nil {
		return "", nil, &ExitError{Code: ExitConfig, Msg: err.Error()}
	}
	cfg, err := config.Load(root)
	if err != nil {
		return "", nil, &ExitError{Code: ExitConfig, Msg: err.Error()}
	}
	return root, cfg, nil
}

func configuredDatabaseSource(sourceID string) (string, dbevidence.SourceConfig, error) {
	root, cfg, err := loadDatabaseConfig()
	if err != nil {
		return "", dbevidence.SourceConfig{}, err
	}
	if strings.TrimSpace(sourceID) == "" {
		// cobra's required-flag refusal said only that "source" was not set,
		// in English under every locale; this one names the flag and the
		// sources the configuration declares.
		declared := make([]string, 0, len(cfg.DatabaseSources))
		for _, source := range cfg.DatabaseSources {
			declared = append(declared, source.SourceID)
		}
		if len(declared) == 0 {
			return "", dbevidence.SourceConfig{}, &ExitError{Code: ExitConfig, MachineCode: "database_source_required",
				Msg: cliMessage("database.error.source_required_none")}
		}
		return "", dbevidence.SourceConfig{}, &ExitError{Code: ExitConfig, MachineCode: "database_source_required",
			Msg: cliMessage("database.error.source_required", strings.Join(declared, ", "))}
	}
	source, exists := dbevidence.FindSource(cfg.DatabaseSources, sourceID)
	if !exists {
		return "", dbevidence.SourceConfig{}, &ExitError{Code: ExitConfig, MachineCode: "database_source_not_found", Msg: cliMessage("database.error.source_not_found")}
	}
	return root, source, nil
}

func databaseSourceExitError(err error) error {
	var sourceErr *dbevidence.SourceError
	if !errors.As(err, &sourceErr) {
		return &ExitError{Code: ExitInternal, MachineCode: "database_internal", Msg: cliMessage("database.error.internal")}
	}
	code := ExitInternal
	if sourceErr.Code == "configuration_invalid" || sourceErr.Code == "credential_env_missing" || sourceErr.Code == "source_disabled" || sourceErr.Code == "engine_not_implemented" {
		code = ExitConfig
	}
	if sourceErr.Code == "credential_env_missing" {
		return &ExitError{Code: code, MachineCode: "database_" + sourceErr.Code,
			Msg: cliMessage("database.error.credential_env_missing", sourceErr.SourceID)}
	}
	if object := sourceErr.DisplayObject(); object != "" {
		return &ExitError{Code: code, MachineCode: "database_" + sourceErr.Code,
			Msg:            cliMessage("database.error.source_object", sourceErr.SourceID, sourceErr.Code, sourceErr.Op, object),
			renderedLocale: textassets.ActiveLocale()}
	}
	return &ExitError{Code: code, MachineCode: "database_" + sourceErr.Code, Msg: cliMessage("database.error.source", sourceErr.SourceID, sourceErr.Code, sourceErr.Op)}
}

func writeDatabaseJSON(cmd *cobra.Command, value any) error {
	encoder := json.NewEncoder(cmd.OutOrStdout())
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

// databaseEntriesOfSource counts the Database Entries the index holds under
// one source. A repository with no index has none; one whose index does not
// load cannot be counted, and the caller refuses rather than guess zero.
func databaseEntriesOfSource(root, indexPath, sourceID string) (int, bool) {
	if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(indexPath))); os.IsNotExist(err) {
		return 0, true
	}
	set, err := cognition.Load(root, indexPath)
	if err != nil || set == nil {
		return 0, false
	}
	asset := set.Volumes[cognition.ScopeDatabase]
	if asset == nil {
		return 0, true
	}
	count := 0
	for _, object := range asset.Objects {
		if strings.HasPrefix(object.CanonicalRef, "database://"+sourceID+"/") {
			count++
		}
	}
	return count, true
}
