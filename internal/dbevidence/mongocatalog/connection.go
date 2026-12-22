package mongocatalog

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Options bounds connection timing and logical collection selection.
type Options struct {
	ConnectTimeout time.Duration
	Include        func(name string) bool
}

// Collection carries canonical Extended JSON projections for one logical
// MongoDB collection, time-series collection, or view.
type Collection struct {
	Name      string
	Kind      string
	Options   json.RawMessage
	Validator json.RawMessage
	View      *ViewDefinition
	Indexes   []json.RawMessage
}

// ViewDefinition records a view's source collection and ordered pipeline.
type ViewDefinition struct {
	ViewOn   string
	Pipeline json.RawMessage
}

// Catalog separates capture provenance from the canonical BSON and
// per-collection projections for one database.
type Catalog struct {
	ServerVersion string
	Evidence      bson.Raw
	Collections   []Collection
}

// Collect owns the connection so callers cannot bypass the URI policy with a
// preconfigured client. The explicit database is independent of the auth DB.
func Collect(ctx context.Context, uri, database string) (*Catalog, error) {
	return CollectWithOptions(ctx, uri, database, Options{})
}

// CollectWithOptions owns the connection, enforces URI and server policy,
// applies optional collection filtering before listIndexes and double-read
// comparison, and honors ConnectTimeout when set.
func CollectWithOptions(ctx context.Context, uri, database string, collectOpts Options) (*Catalog, error) {
	if ctx == nil || !validDatabaseName(database) {
		return nil, &Error{Code: "connection_failed", Op: "open"}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	opts, err := clientOptions(uri)
	if err != nil {
		return nil, err
	}
	if collectOpts.ConnectTimeout > 0 {
		opts.SetConnectTimeout(collectOpts.ConnectTimeout)
		opts.SetServerSelectionTimeout(collectOpts.ConnectTimeout)
	}
	client, err := mongo.Connect(opts)
	if err != nil {
		return nil, queryError(ctx, "open", err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = client.Disconnect(cleanup)
	}()
	return collectWithFilter(ctx, client.Database(database), collectOpts.Include)
}

func validDatabaseName(database string) bool {
	if database == "" || !utf8.ValidString(database) || strings.TrimSpace(database) != database ||
		strings.IndexFunc(database, unicode.IsControl) >= 0 {
		return false
	}
	return database != "admin" && database != "config" && database != "local"
}

// Check every occurrence before ApplyURI. Some validation options are ignored
// by the driver and a later duplicate can override an earlier setting.
func checkURI(uri string) error {
	invalid := &Error{Code: "connection_failed", Op: "open"}
	var rest string
	switch {
	case strings.HasPrefix(uri, "mongodb://"):
		rest = uri[len("mongodb://"):]
	case strings.HasPrefix(uri, "mongodb+srv://"):
		rest = uri[len("mongodb+srv://"):]
	default:
		return invalid
	}
	// Extract the query after the authority ([userinfo@]hosts) so '?' or '#'
	// inside credentials never hides query parameters, and do not truncate at
	// '#' because mongo-driver/v2 connstring still parses parameters after '#'.
	queryPart := ""
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		if _, q, ok := strings.Cut(rest[slash:], "?"); ok {
			queryPart = q
		}
	} else {
		hostAndQuery := rest
		if at := strings.LastIndexByte(rest, '@'); at >= 0 {
			hostAndQuery = rest[at+1:]
		}
		if _, q, ok := strings.Cut(hostAndQuery, "?"); ok {
			queryPart = q
		}
	}
	if queryPart == "" {
		return nil
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(queryPart, ";", "&"), "#", "&")
	values, err := url.ParseQuery(normalized)
	if err != nil {
		return invalid
	}
	for key, items := range values {
		switch strings.ToLower(key) {
		case "tlsinsecure", "sslinsecure", "tlsallowinvalidcertificates", "tlsallowinvalidhostnames":
			for _, value := range items {
				if !strings.EqualFold(value, "false") {
					return invalid
				}
			}
		}
	}
	return nil
}

func clientOptions(uri string) (*options.ClientOptions, error) {
	if err := checkURI(uri); err != nil {
		return nil, err
	}
	opts := options.Client().ApplyURI(uri)
	if opts.Validate() != nil || (opts.TLSConfig != nil && opts.TLSConfig.InsecureSkipVerify) {
		return nil, &Error{Code: "connection_failed", Op: "open"}
	}
	for _, host := range opts.Hosts {
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		host = strings.TrimSuffix(strings.ToLower(host), ".")
		for _, suffix := range []string{".docdb.amazonaws.com", ".docdb-elastic.amazonaws.com", ".mongo.cosmos.azure.com", ".documents.azure.com", ".mongocluster.cosmos.azure.com"} {
			if strings.HasSuffix(host, suffix) {
				return nil, unsupported("")
			}
		}
	}
	return opts, nil
}

func serverVersion(ctx context.Context, db *mongo.Database) (string, error) {
	raw, err := db.RunCommand(ctx, bson.D{{Key: "buildInfo", Value: 1}}).Raw()
	if err != nil {
		return "", queryError(ctx, "buildInfo", err)
	}
	return identifyServer(raw)
}

var releaseVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
var gitRevision = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Require positive build metadata even behind a custom DNS name. A compatible
// wire protocol or a MongoDB-shaped version string alone is insufficient.
func identifyServer(info bson.Raw) (string, error) {
	version, _ := info.Lookup("version").StringValueOK()
	revision, _ := info.Lookup("gitVersion").StringValueOK()
	if !releaseVersion.MatchString(version) || !gitRevision.MatchString(revision) ||
		info.Lookup("versionArray").Type != bson.TypeArray || info.Lookup("buildEnvironment").Type != bson.TypeEmbeddedDocument {
		return "", unsupported("")
	}
	description := strings.ToLower(info.String())
	for _, product := range []string{"documentdb", "cosmosdb", "cosmos db", "ferretdb"} {
		if strings.Contains(description, product) {
			return "", unsupported("")
		}
	}
	return version, nil
}

// Error exposes a stable classification without retaining server messages,
// URIs or the original driver error in the unwrap chain.
type Error struct {
	Code   string
	Op     string
	Object string
}

func (e *Error) Error() string { return "MongoDB " + e.Op + ": " + e.Code }

func unsupported(name string) error {
	return &Error{Code: "unsupported_catalog_feature", Op: "catalog", Object: name}
}

func queryError(ctx context.Context, op string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if mongo.IsTimeout(err) {
		return context.DeadlineExceeded
	}
	var server mongo.ServerError
	code := "catalog_query_failed"
	switch {
	case errors.As(err, &server) && (server.HasErrorCode(13) || server.HasErrorCode(18)):
		code = "permission_denied"
	case op == "open" || op == "buildInfo" || mongo.IsNetworkError(err):
		code = "connection_failed"
	}
	return &Error{Code: code, Op: op}
}
