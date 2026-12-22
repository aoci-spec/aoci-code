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
// Calls using the same Locale execute concurrently while no cross-Locale waiter
// is queued. Cross-Locale callers join a FIFO queue so they cannot starve,
// release restores the pre-lease ActiveLocale so global state does not leak to
// non-MCP callers, and blocking host I/O (such as session.Elicit) can suspend
// and re-acquire the lease without stalling other Locales or self-deadlocking.
var mcpLocaleLease = &localeLease{
	notify: make(chan struct{}),
}

type localeWaiter struct {
	locale string
}

type localeLease struct {
	mu         sync.Mutex
	locale     string
	prevLocale string
	active     int
	queue      []*localeWaiter
	notify     chan struct{}
}

func (l *localeLease) broadcastLocked() {
	close(l.notify)
	l.notify = make(chan struct{})
}

func (l *localeLease) removeWaiterLocked(w *localeWaiter) {
	for i, queued := range l.queue {
		if queued == w {
			l.queue = append(l.queue[:i], l.queue[i+1:]...)
			if i == 0 {
				l.broadcastLocked()
			}
			return
		}
	}
}

func (l *localeLease) acquire(ctx context.Context, locale string) (func(), error) {
	var waiter *localeWaiter
	for {
		l.mu.Lock()
		isFront := waiter == nil && len(l.queue) == 0 || (waiter != nil && len(l.queue) > 0 && l.queue[0] == waiter)
		if l.active == 0 && isFront {
			prev := textassets.ActiveLocale()
			if prev != locale {
				if err := textassets.SetActiveLocale(locale); err != nil {
					if waiter != nil {
						l.removeWaiterLocked(waiter)
					}
					l.mu.Unlock()
					return nil, err
				}
			}
			if waiter != nil {
				l.removeWaiterLocked(waiter)
			}
			l.prevLocale = prev
			l.locale = locale
			l.active = 1
			if len(l.queue) > 0 && l.queue[0].locale == locale {
				l.broadcastLocked()
			}
			l.mu.Unlock()
			return l.release, nil
		}
		if l.active > 0 && l.locale == locale && isFront {
			if waiter != nil {
				l.removeWaiterLocked(waiter)
			}
			l.active++
			if len(l.queue) > 0 && l.queue[0].locale == locale {
				l.broadcastLocked()
			}
			l.mu.Unlock()
			return l.release, nil
		}
		if waiter == nil {
			waiter = &localeWaiter{locale: locale}
			l.queue = append(l.queue, waiter)
		}
		waitCh := l.notify
		l.mu.Unlock()
		select {
		case <-waitCh:
		case <-ctx.Done():
			l.mu.Lock()
			l.removeWaiterLocked(waiter)
			l.mu.Unlock()
			return nil, ctx.Err()
		}
	}
}

func (l *localeLease) release() {
	l.mu.Lock()
	l.active--
	if l.active == 0 {
		restore := l.prevLocale
		l.locale = ""
		l.prevLocale = ""
		if restore != "" && textassets.ActiveLocale() != restore {
			_ = textassets.SetActiveLocale(restore)
		}
		l.broadcastLocked()
	}
	l.mu.Unlock()
}

// setBaseLocale coordinates non-isolated NewServer ActiveLocale updates with
// any active isolated tool leases so in-flight isolated calls are not clobbered.
func (l *localeLease) setBaseLocale(locale string) error {
	if err := textassets.ValidateLocale(locale); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active == 0 {
		return textassets.SetActiveLocale(locale)
	}
	l.prevLocale = locale
	return nil
}

type localeLeaseCtxKey struct{}

type activeLocaleLeaseHandle struct {
	mu      sync.Mutex
	locale  string
	release func()
}

func (h *activeLocaleLeaseHandle) releaseIfHeld() {
	h.mu.Lock()
	rel := h.release
	h.release = nil
	h.mu.Unlock()
	if rel != nil {
		rel()
	}
}

// runWithoutLocaleLease temporarily releases the calling tools/call Locale
// lease across blocking host I/O (such as session.Elicit) and re-acquires it
// before returning, preventing cross-Locale stalls and re-entrant deadlocks.
func runWithoutLocaleLease[T any](ctx context.Context, fn func() T) T {
	handle, _ := ctx.Value(localeLeaseCtxKey{}).(*activeLocaleLeaseHandle)
	if handle == nil {
		return fn()
	}
	handle.mu.Lock()
	rel := handle.release
	locale := handle.locale
	handle.release = nil
	handle.mu.Unlock()
	if rel == nil {
		return fn()
	}
	rel()
	result := fn()
	// Re-acquire with Background so post-I/O localized formatting still executes
	// under the repository's Locale even if the host cancelled ctx during I/O.
	newRel, err := mcpLocaleLease.acquire(context.Background(), locale)
	if err == nil {
		handle.mu.Lock()
		handle.release = newRel
		handle.mu.Unlock()
	}
	return result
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
			handle := &activeLocaleLeaseHandle{locale: locale, release: release}
			defer handle.releaseIfHeld()
			ctx = context.WithValue(ctx, localeLeaseCtxKey{}, handle)
			return next(ctx, method, request)
		}
	}
}
