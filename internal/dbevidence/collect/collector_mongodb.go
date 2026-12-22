package collect

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/internal/dbevidence/mongocatalog"
)

type mongoCatalogCollector func(ctx context.Context, uri, database string, opts mongocatalog.Options) (*mongocatalog.Catalog, error)

func (collector *Collector) collectMongoDB(ctx context.Context, source dbevidence.SourceConfig) (dbevidence.SourceManifest, []dbevidence.CollectionEvidence, error) {
	if err := dbevidence.NormalizeSource(&source); err != nil {
		return dbevidence.SourceManifest{}, nil, &dbevidence.SourceError{Code: "configuration_invalid", SourceID: "invalid", Op: "validate"}
	}
	if !source.Enabled {
		return dbevidence.SourceManifest{}, nil, &dbevidence.SourceError{Code: "source_disabled", SourceID: source.SourceID, Op: "connect"}
	}
	if !dbevidence.EngineCollectable(source.Engine) {
		return dbevidence.SourceManifest{}, nil, &dbevidence.SourceError{Code: "engine_not_implemented", SourceID: source.SourceID, Op: "collect"}
	}
	provider := collector.credentialProvider
	if provider == nil {
		provider = dbevidence.NewEnvironmentCredentialProvider(collector.getenv)
	}
	uri, credErr := provider.Resolve(ctx, dbevidence.CredentialRequest{SourceID: source.SourceID, Reference: source.CredentialEnv})
	if credErr != nil {
		return dbevidence.SourceManifest{}, nil, &dbevidence.SourceError{Code: "credential_env_missing", SourceID: source.SourceID, Op: "connect"}
	}
	run := collector.collectMongo
	if run == nil {
		run = mongocatalog.CollectWithOptions
	}
	queryCtx, cancel := context.WithTimeout(ctx, source.QueryTimeout())
	defer cancel()
	catalog, err := run(queryCtx, uri, source.Database, mongocatalog.Options{
		ConnectTimeout: source.ConnectTimeout(),
		Include: func(name string) bool {
			return dbevidence.Included(source, source.Database, name)
		},
	})
	if err != nil {
		return dbevidence.SourceManifest{}, nil, classifyMongoError(ctx, source.SourceID, source.Database, err)
	}
	manifest := dbevidence.SourceManifest{
		Version: dbevidence.SourceManifestVersion, SourceID: source.SourceID, Engine: source.Engine,
		Database: source.Database, Namespaces: dbevidence.SortedCopy(source.Namespaces),
		IncludeNamespaces: dbevidence.SortedCopy(source.IncludeNamespaces), ExcludeNamespaces: dbevidence.SortedCopy(source.ExcludeNamespaces),
		IncludeTables: dbevidence.SortedCopy(source.IncludeTables), ExcludeTables: dbevidence.SortedCopy(source.ExcludeTables),
		CaseSemantics:    dbevidence.CaseSemantics{IdentifierCase: "preserve_exact"},
		ServerVersion:    dbevidence.NormalizeCatalogText(catalog.ServerVersion),
		BusinessDataRead: false,
	}
	collections := make([]dbevidence.CollectionEvidence, 0, len(catalog.Collections))
	for _, item := range catalog.Collections {
		if !dbevidence.Included(source, source.Database, item.Name) {
			continue
		}
		objectRef, err := dbevidence.CanonicalObjectRef(source.SourceID, source.Database, item.Name)
		if err != nil {
			return dbevidence.SourceManifest{}, nil, &dbevidence.SourceError{Code: "evidence_invalid", SourceID: source.SourceID, Op: "canonicalize"}
		}
		var view *dbevidence.CollectionView
		if item.View != nil {
			view = &dbevidence.CollectionView{ViewOn: item.View.ViewOn, Pipeline: item.View.Pipeline}
		}
		indexes := item.Indexes
		if indexes == nil {
			indexes = []json.RawMessage{}
		}
		collections = append(collections, dbevidence.CollectionEvidence{
			Version:   dbevidence.CollectionEvidenceVersion,
			ObjectRef: objectRef,
			Engine:    dbevidence.EngineMongoDB,
			SourceID:  source.SourceID,
			Database:  source.Database,
			Namespace: source.Database,
			Name:      item.Name,
			Kind:      item.Kind,
			Options:   item.Options,
			Validator: item.Validator,
			View:      view,
			Indexes:   indexes,
		})
	}
	sort.Slice(collections, func(i, j int) bool { return collections[i].ObjectRef < collections[j].ObjectRef })
	return manifest, collections, nil
}

func classifyMongoError(parent context.Context, sourceID, database string, err error) error {
	if errors.Is(parent.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return &dbevidence.SourceError{Code: "cancelled", SourceID: sourceID, Op: "catalog_query"}
	}
	if errors.Is(parent.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return &dbevidence.SourceError{Code: "timeout", SourceID: sourceID, Op: "catalog_query"}
	}
	if errors.Is(err, mongocatalog.ErrCatalogChanged) {
		return &dbevidence.SourceError{Code: "catalog_query_failed", SourceID: sourceID, Op: "catalog_changed"}
	}
	var mongoErr *mongocatalog.Error
	if errors.As(err, &mongoErr) {
		srcErr := &dbevidence.SourceError{
			Code:     mongoErr.Code,
			SourceID: sourceID,
			Op:       mongoErr.Op,
		}
		if mongoErr.Object != "" {
			srcErr.SetObjectName(dbevidence.CatalogObjectName{Namespace: database, Table: mongoErr.Object})
		}
		return srcErr
	}
	return &dbevidence.SourceError{Code: "catalog_query_failed", SourceID: sourceID, Op: "catalog_query"}
}
