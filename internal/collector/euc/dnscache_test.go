package euc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCommonCloudHostnames(t *testing.T) {
	t.Parallel()

	got := commonCloudHostnames([]string{
		"OpenAI.com.",
		"anthropic.com",
		"api.openai.com", // duplicate after expansion
		"custom.ai.internal",
		"",
	})

	wantSet := map[string]bool{
		"openai.com":            true,
		"api.openai.com":        true,
		"platform.openai.com":   true,
		"auth.openai.com":       true,
		"anthropic.com":         true,
		"api.anthropic.com":     true,
		"console.anthropic.com": true,
		"custom.ai.internal":    true,
	}

	if len(got) != len(wantSet) {
		t.Fatalf("commonCloudHostnames returned %d items (%v), want %d", len(got), got, len(wantSet))
	}
	for _, h := range got {
		if !wantSet[h] {
			t.Errorf("unexpected host %q in result", h)
		}
	}
}

func TestDNSCache_LookupAndRefresh(t *testing.T) {
	t.Parallel()

	records := map[string][]string{
		"api.openai.com":    {"104.18.7.192", "2606:4700::6812:7c0"},
		"api.anthropic.com": {"160.79.104.10"},
	}

	dc := newDNSCache(func(ctx context.Context, host string) ([]string, error) {
		if ips, ok := records[host]; ok {
			return ips, nil
		}
		return nil, errors.New("nxdomain")
	})

	dc.UpdateHosts([]string{"openai.com", "anthropic.com"})
	dc.Refresh(context.Background())

	tests := []struct {
		ip       string
		wantHost string
		wantOK   bool
	}{
		{"104.18.7.192", "api.openai.com", true},
		{"2606:4700::6812:7c0", "api.openai.com", true},
		{"2606:4700:0000:0000:0000:0000:6812:07c0", "api.openai.com", true}, // canonicalized IPv6
		{"160.79.104.10", "api.anthropic.com", true},
		{"8.8.8.8", "", false},
		{"", "", false},
	}

	for _, tc := range tests {
		host, ok := dc.Lookup(tc.ip)
		if ok != tc.wantOK || host != tc.wantHost {
			t.Errorf("Lookup(%q) = (%q, %v); want (%q, %v)", tc.ip, host, ok, tc.wantHost, tc.wantOK)
		}
	}
}

func TestDNSCache_UpdateHostsReplaces(t *testing.T) {
	t.Parallel()

	dc := newDNSCache(func(ctx context.Context, host string) ([]string, error) {
		switch host {
		case "api.openai.com":
			return []string{"1.1.1.1"}, nil
		case "api.cohere.com":
			return []string{"2.2.2.2"}, nil
		default:
			return nil, errors.New("not found")
		}
	})

	dc.UpdateHosts([]string{"openai.com"})
	dc.Refresh(context.Background())
	if h, ok := dc.Lookup("1.1.1.1"); !ok || h != "api.openai.com" {
		t.Fatalf("expected 1.1.1.1 -> api.openai.com, got (%q, %v)", h, ok)
	}

	// Replace with cohere.com only; 1.1.1.1 must be evicted.
	dc.UpdateHosts([]string{"cohere.com"})
	dc.Refresh(context.Background())

	if _, ok := dc.Lookup("1.1.1.1"); ok {
		t.Errorf("expected 1.1.1.1 to be evicted after UpdateHosts")
	}
	if h, ok := dc.Lookup("2.2.2.2"); !ok || h != "api.cohere.com" {
		t.Errorf("expected 2.2.2.2 -> api.cohere.com, got (%q, %v)", h, ok)
	}
}

func TestDNSCache_StartAndConcurrentRace(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	dc := newDNSCache(func(ctx context.Context, host string) ([]string, error) {
		calls.Add(1)
		return []string{"10.0.0.1"}, nil
	})
	dc.UpdateHosts([]string{"api.openai.com"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dc.Start(ctx, 20*time.Millisecond)

	// Wait for initial async refresh to populate.
	deadline := time.After(2 * time.Second)
	for {
		if _, ok := dc.Lookup("10.0.0.1"); ok {
			break
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for Start initial Refresh")
		case <-time.After(5 * time.Millisecond):
		}
	}

	// Exercise concurrent UpdateHosts, Refresh, and Lookup under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				dc.Lookup("10.0.0.1")
				if j%5 == 0 {
					dc.UpdateHosts([]string{fmt.Sprintf("host-%d.example.com", id)})
				}
			}
		}(i)
	}
	wg.Wait()

	if calls.Load() == 0 {
		t.Error("expected resolver to be called")
	}
}
