package mcptools

import (
	"context"
	"sync"

	"github.com/aoci-spec/aoci-code/textassets"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpLocaleLease coordinates concurrent MCP tool calls across repositories
// that use different Locales in the same process (for example, an embedder
// hosting en-US and zh-CN repositories simultaneously through package engine).
//
// Calls using the same Locale execute concurrently without serializing against
// each other. Only when a call arrives for a different Locale while another
// Locale is active does it wait until in-flight calls of the previous Locale
// finish, switch textassets.SetActiveLocale cleanly under the mutex, and run.
var mcpLocaleLease = &localeLease{
	notify: make(chan struct{}),
}

type localeLease struct {
	mu     sync.Mutex
	locale string
	active int
	notify chan struct{}
}

func (l *localeLease) acquire(ctx context.Context, locale string) (func(), error) {
	for {
		l.mu.Lock()
		if l.active == 0 {
			if textassets.ActiveLocale() != locale {
				if err := textassets.SetActiveLocale(locale); err != nil {
					l.mu.Unlock()
					return nil, err
				}
			}
			l.locale = locale
			l.active = 1
			l.mu.Unlock()
			return l.release, nil
		}
		if l.locale == locale {
			l.active++
			l.mu.Unlock()
			return l.release, nil
		}
		waitCh := l.notify
		l.mu.Unlock()
		select {
		case <-waitCh:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (l *localeLease) release() {
	l.mu.Lock()
	l.active--
	if l.active == 0 {
		close(l.notify)
		l.notify = make(chan struct{})
	}
	l.mu.Unlock()
}

// mcpLocaleLeaseMiddleware binds each tools/call execution to its repository's
// effective Locale without mutating global Locale state at server creation time.
func mcpLocaleLeaseMiddleware(root, defaultLocale string) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, request)
			}
			locale := defaultLocale
			if cfg, err := loadMCPConfig(root); err == nil && textassets.IsOfficialLocale(cfg.Locale) {
				locale = cfg.Locale
			}
			release, err := mcpLocaleLease.acquire(ctx, locale)
			if err != nil {
				return nil, err
			}
			defer release()
			return next(ctx, method, request)
		}
	}
}
