package ui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aoci-spec/aoci-code/internal/baseline"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aoci-spec/aoci-code/textassets"
)

// ErrNotLoopback and ErrNoRepository are the two ways Serve refuses to start.
var (
	ErrNotLoopback  = errors.New("ui_not_loopback")
	ErrNoRepository = errors.New("ui_no_repository")
)

type detailError struct {
	kind   error
	detail string
}

func (e *detailError) Error() string { return e.kind.Error() + ": " + e.detail }
func (e *detailError) Unwrap() error { return e.kind }

// IsNotLoopback reports a refused bind address; ErrorDetail returns the address.
func IsNotLoopback(err error) bool  { return errors.Is(err, ErrNotLoopback) }
func IsNoRepository(err error) bool { return errors.Is(err, ErrNoRepository) }

func ErrorDetail(err error) string {
	var detailed *detailError
	if errors.As(err, &detailed) {
		return detailed.detail
	}
	return ""
}

// pageStringKeys are the localized strings the page needs; every key must
// exist in every locale catalog, which the ui tests assert.
// pageStringKeys are the strings the page renders. Every official locale must
// carry all of them: the page ships both catalogs and switches without a
// reload, so a key missing from one locale would blank a live panel.
var pageStringKeys = []string{
	"ui.page.title", "ui.page.index_pane", "ui.page.status_pane", "ui.page.command_pane",
	"ui.page.env_pane", "ui.page.filter", "ui.page.no_match", "ui.page.matched_lines",
	"ui.page.asset_meta", "ui.page.volume_absent", "ui.page.copied", "ui.page.copy",
	"ui.page.tab_root", "ui.page.tab_meta", "ui.page.tab_code", "ui.page.tab_database",
	"ui.page.repository", "ui.page.governance", "ui.page.composite_identity", "ui.page.objects",
	"ui.page.sources", "ui.page.tokens", "ui.page.chunks", "ui.page.scope", "ui.page.drift",
	"ui.page.database_index", "ui.page.none", "ui.page.recovery", "ui.page.recovery_pending",
	"ui.page.no_action", "ui.page.replaced_on_disk", "ui.page.no_running_server",
	"ui.page.integration.claude_mcp", "ui.page.integration.claude_hook", "ui.page.integration.codex_mcp",
	"ui.page.integration.opencode_mcp", "ui.page.integration.qoder_mcp", "ui.page.integration.pi_mcp", "ui.page.integration.antigravity_mcp", "ui.page.integration.agents_block",
	"ui.page.refreshed", "ui.page.up_to_date", "ui.page.disconnected", "ui.page.unauthorized",
	"ui.page.tab_all", "ui.page.copy_all", "ui.page.overview_hint", "ui.page.refresh_every",
	"ui.page.refresh_now", "ui.page.interval_10s", "ui.page.interval_30s", "ui.page.interval_1m",
	"ui.page.interval_5m", "ui.page.interval_manual", "ui.page.tokens_estimate", "ui.page.tokens_hint",
	"ui.page.stat_objects", "ui.page.stat_lines", "ui.page.stat_size", "ui.page.stat_chunks",
	"ui.page.copy_failed", "ui.page.integrations",
	"ui.page.index_label", "ui.page.cov_label", "ui.page.cov_files", "ui.page.cov_lines", "ui.page.cov_lines_small",
	"ui.page.cov_tokens", "ui.page.cov_ratio", "ui.page.cov_unreadable", "ui.page.cov_hint", "ui.page.ratio_hint",
	"ui.page.db_label", "ui.page.db_tables", "ui.page.db_none", "ui.page.coverage", "ui.page.ratio",
	"ui.page.token_ratio", "ui.page.token_ratio_hint", "ui.page.line_ratio", "ui.page.line_ratio_hint",
	"ui.page.bpe_tokens_hint", "ui.page.budget_tokens_note", "ui.page.observe_note", "ui.page.index_total_lines",
	"ui.page.wrap_lines", "ui.page.theme_auto", "ui.page.theme_light", "ui.page.theme_dark",
	"ui.page.loading", "ui.page.importance_dist", "ui.page.scope_dist",
}

type server struct {
	options       Options
	roots         []string
	cache         *repoCache
	page          []byte
	allowedHost   string
	accessToken   string
	discoverMu    sync.Mutex
	discoverAt    time.Time
	discoverCache []Instance
}

const discoverCacheTTL = 2 * time.Second

// Serve binds a loopback listener, calls ready with the URL, and serves until
// ctx is cancelled. It returns nil after a clean shutdown.
func Serve(ctx context.Context, options Options, ready func(url string, repositories int)) error {
	// The page is documented to change no byte of a repository it reads, and
	// its state handler assesses governance, which hashes sources through the
	// fingerprint cache; reads stay, saves are disabled for the duration of
	// Serve and restored on exit (T4-16).
	defer baseline.DisableFingerprintCacheWrites()()
	host := options.Host
	if host == "" {
		host = "127.0.0.1"
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return &detailError{kind: ErrNotLoopback, detail: host}
	}
	roots := NormalizeRoots(options.Roots)
	if options.Discover {
		for _, instance := range discoverRunningServers() {
			if instance.Root != "" {
				roots = appendRoot(roots, instance.Root)
			}
		}
	}
	if len(roots) == 0 {
		return &detailError{kind: ErrNoRepository, detail: "none"}
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	accessToken := hex.EncodeToString(secret)
	listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(options.Port)))
	if err != nil {
		return err
	}
	url := "http://" + listener.Addr().String() + "/#access_token=" + accessToken
	if dir, dirErr := RegistryDir(options.RegistryDir); dirErr == nil {
		// Best effort and outside the repository: it lets a later --detach
		// reuse this page and --stop end it. Serving never depends on it.
		_ = Register(dir, Registration{PID: os.Getpid(), URL: url, Root: roots[0], StartedAt: time.Now().UTC()})
		defer func() { _ = Unregister(dir, roots[0], os.Getpid()) }()
	}
	s := &server{options: options, roots: roots, cache: newRepoCache(), allowedHost: listener.Addr().String(), accessToken: accessToken}
	s.page = []byte(renderPage(options.Locale))
	httpServer := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()
	if ready != nil {
		ready(url, len(roots))
	}
	if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// canonicalRootPath resolves symlinks when the path exists so a symlinked
// --repo argument and a real /proc/<pid>/cwd collapse to one canonical root.
func canonicalRootPath(candidate string) string {
	cleaned := filepath.Clean(candidate)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	return cleaned
}

// NormalizeRoots returns unique absolute roots in input order, skipping blank
// or unresolvable paths. Serving and registry lookups must share this identity.
func NormalizeRoots(roots []string) []string {
	result := []string{}
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		absolute, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		result = appendRoot(result, canonicalRootPath(absolute))
	}
	return result
}

func appendRoot(roots []string, candidate string) []string {
	candidate = canonicalRootPath(candidate)
	for _, existing := range roots {
		if existing == candidate {
			return roots
		}
	}
	return append(roots, candidate)
}

// renderPage embeds every official locale's strings and the server's active
// locale as the default. Switching language is then a client-side choice that
// needs no restart and no second request.
func renderPage(locale string) string {
	locales := pageLocales()
	catalogs := map[string]map[string]string{}
	for _, candidate := range locales {
		bundle := map[string]string{}
		for _, key := range pageStringKeys {
			bundle[key] = message(candidate, key)
		}
		catalogs[candidate] = bundle
	}
	if _, present := catalogs[locale]; !present {
		locale = textassets.DefaultLocale
	}
	encoded, _ := json.Marshal(catalogs)
	page := replaceOnce(pageHTML, "__AOCI_I18N__", string(encoded))
	for strings.Contains(page, "__AOCI_LANG__") {
		page = replaceOnce(page, "__AOCI_LANG__", locale)
	}
	return page
}

func replaceOnce(text, marker, value string) string {
	index := strings.Index(text, marker)
	if index < 0 {
		return text
	}
	return text[:index] + value + text[index+len(marker):]
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.guard(s.servePage))
	mux.HandleFunc("/api/repos", s.guard(s.serveRepos))
	mux.HandleFunc("/api/state", s.guard(s.serveState))
	mux.HandleFunc("/api/entries", s.guard(s.serveEntries))
	mux.HandleFunc("/api/raw", s.guard(s.serveRaw))
	return mux
}

// guard makes every route read-only and self-contained: GET or HEAD only, no
// external resources, no caching outside the ETag handshake.
func (s *server) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; frame-ancestors 'none'")
		if !hostAllowed(r.Host, s.allowedHost) {
			http.Error(w, "unexpected Host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "read-only", http.StatusMethodNotAllowed)
			return
		}
		// The static shell contains no repository data or token. Every data
		// route authenticates before repository lookup, including HEAD/ETag.
		if r.URL.Path != "/" && (s.accessToken == "" ||
			subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.accessToken)) != 1) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func (s *server) servePage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(s.page)
}

func (s *server) running() []Instance {
	if !s.options.Discover {
		return nil
	}
	now := time.Now()
	s.discoverMu.Lock()
	defer s.discoverMu.Unlock()
	if !s.discoverAt.IsZero() && now.Sub(s.discoverAt) < discoverCacheTTL {
		return append([]Instance(nil), s.discoverCache...)
	}
	fresh := discoverRunningServers()
	s.discoverCache = fresh
	s.discoverAt = now
	return append([]Instance(nil), fresh...)
}

func (s *server) effectiveRoots(running []Instance) []string {
	roots := append([]string(nil), s.roots...)
	if s.options.Discover {
		for _, instance := range running {
			if instance.Root != "" {
				roots = appendRoot(roots, instance.Root)
			}
		}
	}
	return roots
}

func (s *server) serveRepos(w http.ResponseWriter, _ *http.Request) {
	running := s.running()
	roots := s.effectiveRoots(running)
	activeRoots := make(map[string]bool, len(roots))
	for _, r := range roots {
		activeRoots[r] = true
	}
	s.cache.prune(activeRoots)
	type repo struct {
		Root    string `json:"root"`
		Name    string `json:"name"`
		Running int    `json:"running"`
	}
	list := make([]repo, 0, len(roots))
	for _, root := range roots {
		entry := repo{Root: root, Name: filepath.Base(root)}
		for _, instance := range running {
			if canonicalRootPath(instance.Root) == root {
				entry.Running++
			}
		}
		list = append(list, entry)
	}
	writeJSON(w, list)
}

func (s *server) lookup(w http.ResponseWriter, r *http.Request) (*cacheEntry, bool) {
	requested := canonicalRootPath(r.URL.Query().Get("repo"))
	allRunning := s.running()
	root := ""
	for _, candidate := range s.effectiveRoots(allRunning) {
		if candidate == requested {
			root = candidate
		}
	}
	if root == "" {
		http.Error(w, "unknown repository", http.StatusNotFound)
		return nil, false
	}
	running := []Instance{}
	for _, instance := range allRunning {
		if canonicalRootPath(instance.Root) == root {
			running = append(running, instance)
		}
	}
	entry, err := s.cache.get(root, s.options, running, r.URL.Query().Get("refresh") == "1")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return nil, false
	}
	return entry, true
}

func (s *server) serveState(w http.ResponseWriter, r *http.Request) {
	entry, ok := s.lookup(w, r)
	if !ok {
		return
	}
	w.Header().Set("ETag", entry.etag)
	if r.Header.Get("If-None-Match") == entry.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(entry.body)
}

func (s *server) serveEntries(w http.ResponseWriter, r *http.Request) {
	entry, ok := s.lookup(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	matched := filterEntries(entry.entries, query.Get("q"), query.Get("c"), query.Get("e"))
	writeJSON(w, map[string]any{"total": len(entry.entries), "matched": len(matched), "entries": matched})
}

// serveRaw returns one formal asset exactly as the cached snapshot loaded it.
// The page shows Volumes verbatim — section markers keep their === form —
// because a reader checking cognition needs the bytes the tools validated,
// not a rendering or a later read from the same path.
func (s *server) serveRaw(w http.ResponseWriter, r *http.Request) {
	entry, ok := s.lookup(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	switch asset := r.URL.Query().Get("asset"); asset {
	case "root":
		_, _ = fmt.Fprint(w, entry.snapshot.RootText)
	case "meta":
		_, _ = fmt.Fprint(w, entry.snapshot.MetaText)
	case "all":
		// The complete index as an agent receives it through Overview: the
		// delivery path's own body, not a concatenation of the files.
		if entry.snapshot.OverviewText == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, entry.snapshot.OverviewText)
	case "code", "database":
		info, present := entry.snapshot.Assets[asset]
		if !present || info.State != "present" || info.Path == "" {
			http.NotFound(w, r)
			return
		}
		data, present := entry.snapshot.volumeBytes[asset]
		if !present {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	default:
		http.NotFound(w, r)
	}
}

// hostAllowed accepts the listener's exact address and, for the default HTTP
// port only, the same host without ":80", which is the form browsers send.
func hostAllowed(host, allowed string) bool {
	if allowed == "" || host == allowed {
		return true
	}
	return strings.HasSuffix(allowed, ":80") && host == strings.TrimSuffix(allowed, ":80")
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(value)
}
