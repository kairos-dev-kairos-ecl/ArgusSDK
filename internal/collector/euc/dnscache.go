package euc

import (
	"context"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	// dnsResolveTimeout bounds each individual host DNS lookup.
	dnsResolveTimeout = 5 * time.Second

	// dnsCacheWorkers is the bounded worker pool size for concurrent Refresh.
	dnsCacheWorkers = 8

	// defaultDNSRefreshInterval is used if Start is called with interval <= 0.
	defaultDNSRefreshInterval = 5 * time.Minute
)

// apexCloudExpansions maps apex AI service domains to common API subdomains.
var apexCloudExpansions = map[string][]string{
	"openai.com":        {"api.openai.com", "platform.openai.com", "auth.openai.com"},
	"anthropic.com":     {"api.anthropic.com", "console.anthropic.com"},
	"cursor.sh":         {"api2.cursor.sh", "api.cursor.sh"},
	"cursor.com":        {"api.cursor.com", "api2.cursor.sh"},
	"githubcopilot.com": {"api.githubcopilot.com", "copilot-proxy.githubusercontent.com"},
	"codeium.com":       {"server.codeium.com", "api.codeium.com"},
	"windsurf.com":      {"api.windsurf.com"},
	"huggingface.co":    {"api-inference.huggingface.co", "router.huggingface.co"},
	"cohere.com":        {"api.cohere.com"},
	"cohere.ai":         {"api.cohere.ai"},
}

// commonCloudHostnames expands apex catalog domains to common API subdomains
// in addition to keeping every entry as-is, deduplicated and lowercased.
func commonCloudHostnames(endpoints []string) []string {
	seen := make(map[string]struct{}, len(endpoints)*2)
	out := make([]string, 0, len(endpoints)*2)

	add := func(h string) {
		h = normalizeHost(strings.TrimSpace(h))
		if h == "" || len(h) > maxHostLen {
			return
		}
		if _, exists := seen[h]; exists {
			return
		}
		seen[h] = struct{}{}
		out = append(out, h)
	}

	for _, ep := range endpoints {
		norm := normalizeHost(strings.TrimSpace(ep))
		if norm == "" {
			continue
		}
		add(norm)
		if subs, ok := apexCloudExpansions[norm]; ok {
			for _, sub := range subs {
				add(sub)
			}
		}
	}
	return out
}

// dnsCache maps resolved IP addresses (e.g. "1.2.3.4", "2001:db8::1") back
// to their canonical watched AI hostname (e.g. "api.openai.com").
type dnsCache struct {
	resolveFn func(ctx context.Context, host string) ([]string, error)

	mu        sync.RWMutex
	hosts     []string
	ipToHost  map[string]string
	started   bool
	refreshCh chan struct{}
}

// newDNSCache creates a dnsCache using resolveFn. When resolveFn is nil,
// net.DefaultResolver.LookupHost is used.
func newDNSCache(resolveFn func(ctx context.Context, host string) ([]string, error)) *dnsCache {
	if resolveFn == nil {
		resolveFn = net.DefaultResolver.LookupHost
	}
	return &dnsCache{
		resolveFn: resolveFn,
		ipToHost:  make(map[string]string),
		refreshCh: make(chan struct{}, 1),
	}
}

// UpdateHosts replaces the watched host list (expanding apex domains via
// commonCloudHostnames) and triggers a non-blocking refresh if Start has been
// called.
func (c *dnsCache) UpdateHosts(hosts []string) {
	expanded := commonCloudHostnames(hosts)

	c.mu.Lock()
	c.hosts = expanded
	started := c.started
	c.mu.Unlock()

	if started {
		select {
		case c.refreshCh <- struct{}{}:
		default:
		}
	}
}

// isValidLookupHost performs basic sanity checks on a hostname before DNS lookup.
func isValidLookupHost(host string) bool {
	if host == "" || len(host) > maxHostLen {
		return false
	}
	return !strings.ContainsAny(host, " \t\r\n/\\")
}

// Refresh concurrently resolves all watched hosts using a bounded worker pool
// and atomically swaps the IP->hostname map.
func (c *dnsCache) Refresh(ctx context.Context) {
	c.mu.RLock()
	hosts := make([]string, len(c.hosts))
	copy(hosts, c.hosts)
	c.mu.RUnlock()

	next := make(map[string]string)
	if len(hosts) == 0 {
		c.mu.Lock()
		c.ipToHost = next
		c.mu.Unlock()
		return
	}

	jobs := make(chan string, len(hosts))
	for _, h := range hosts {
		if isValidLookupHost(h) {
			jobs <- h
		}
	}
	close(jobs)

	workers := dnsCacheWorkers
	if len(hosts) < workers {
		workers = len(hosts)
	}

	var (
		nextMu sync.Mutex
		wg     sync.WaitGroup
	)
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for host := range jobs {
				if ctx.Err() != nil {
					return
				}
				hctx, cancel := context.WithTimeout(ctx, dnsResolveTimeout)
				ips, err := c.resolveFn(hctx, host)
				cancel()
				if err != nil || len(ips) == 0 {
					continue
				}
				nextMu.Lock()
				for _, rawIP := range ips {
					parsed := net.ParseIP(strings.TrimSpace(rawIP))
					if parsed == nil {
						continue
					}
					next[parsed.String()] = host
				}
				nextMu.Unlock()
			}
		}()
	}
	wg.Wait()

	if ctx.Err() != nil {
		return
	}

	c.mu.Lock()
	c.ipToHost = next
	c.mu.Unlock()
}

// Lookup returns the canonical watched hostname for ip if known.
func (c *dnsCache) Lookup(ip string) (string, bool) {
	if ip == "" {
		return "", false
	}
	if parsed := net.ParseIP(ip); parsed != nil {
		ip = parsed.String()
	}

	c.mu.RLock()
	host, ok := c.ipToHost[ip]
	c.mu.RUnlock()
	return host, ok
}

// Start runs an immediate async Refresh and then refreshes periodically every
// interval (or on UpdateHosts notifications) until ctx is cancelled.
func (c *dnsCache) Start(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = defaultDNSRefreshInterval
	}

	c.mu.Lock()
	c.started = true
	c.mu.Unlock()

	go func() {
		c.Refresh(ctx)

		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.Refresh(ctx)
			case <-c.refreshCh:
				c.Refresh(ctx)
			}
		}
	}()
}
