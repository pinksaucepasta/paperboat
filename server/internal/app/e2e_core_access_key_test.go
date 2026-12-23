package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// assertAccessKey opens a private temporary tunnel with an access key through the real edge: nothing without a key, the page with
// one, nothing again within the 10 s an answer is kept once the key is deleted. It logs what a key costs a request: the
// first with a key (the edge and the machine each ask the server), the ones a kept answer serves, a link open to anyone,
// and 100 requests a second.
func (e *e2eCore) assertAccessKey() {
	const (
		port, marker = "8083", "access-key-ok"
		rate, during = 100, 5 * time.Second
	)
	machine := e.machines[1]
	var leased struct{ ID string }
	var private, open string
	var client *http.Client
	type key struct{ ID, Secret string }
	var keys []key
	get := func(host, secret string) (int, string, time.Duration, error) {
		request, err := http.NewRequest(http.MethodGet, "https://"+host+"/", nil)
		if err != nil {
			return 0, "", 0, err
		}
		if secret != "" {
			request.Header.Set("Paperboat-Access-Token", secret)
		}
		start := time.Now()
		response, err := client.Do(request)
		if err != nil {
			return 0, "", 0, err
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(response.Body, 4096))
		return response.StatusCode, string(raw), time.Since(start), err
	}
	served := func(host, secret string) (time.Duration, error) {
		status, body, took, err := get(host, secret)
		if err == nil && (status != http.StatusOK || !strings.Contains(body, marker)) {
			err = fmt.Errorf("%d: %s", status, lastBytes(body, 200))
		}
		return took, err
	}
	quantile := func(took []time.Duration, q float64) time.Duration {
		slices.Sort(took)
		return took[int(q*float64(len(took)-1))].Round(100 * time.Microsecond)
	}

	e.step("access key: a private temporary tunnel is closed without a key", func() error {
		var err error
		if client, err = e.clientTrusting(filepath.Join(e.work, "pebble-roots.pem"), func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(e.gateway, "443"))
		}); err != nil {
			return err
		}
		client.Transport.(*http.Transport).MaxIdleConnsPerHost = rate
		if err := e.serveMarker(machine, port, marker); err != nil {
			return err
		}
		out, err := e.createPublication(machine, []string{"tunnel", port, "--private", "--background", "--ttl", "30m", "--json"})
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(out), &leased); err != nil || leased.ID == "" {
			return fmt.Errorf("pb preview printed no id: %v: %s", err, lastBytes(out, 400))
		}
		private = publicHostname(out)
		for i := range 6 {
			out, err := e.pb(machine, "tunnel", "key", "create", leased.ID, fmt.Sprintf("script %d", i), "--json")
			if err != nil {
				return err
			}
			var made key
			if err := json.Unmarshal([]byte(out), &made); err != nil || made.Secret == "" {
				return fmt.Errorf("pb preview key create printed no key: %v", err)
			}
			keys = append(keys, made)
		}
		if err := waitFor(2*time.Minute, func() error { _, err := served(private, keys[0].Secret); return err }); err != nil {
			return fmt.Errorf("the private link with a key: %w", err)
		}
		for _, wrong := range []string{"", keys[0].Secret + "x"} {
			if status, body, _, err := get(private, wrong); err != nil || status != http.StatusNotFound || strings.Contains(body, marker) {
				return fmt.Errorf("without a right key: %d %v: %s", status, err, lastBytes(body, 200))
			}
		}
		if out, err = e.createPublication(machine, []string{"tunnel", port, "--background", "--ttl", "30m", "--json"}); err != nil {
			return err
		}
		open = publicHostname(out)
		if err := waitFor(2*time.Minute, func() error { _, err := served(open, ""); return err }); err != nil {
			return fmt.Errorf("the link open to anyone: %w", err)
		}
		return nil
	})
	e.step("access key: what it costs a request", func() error {
		var first, kept, public []time.Duration
		for _, key := range keys[1:] {
			took, err := served(private, key.Secret)
			if err != nil {
				return err
			}
			first = append(first, took)
			for range 20 {
				if took, err = served(private, key.Secret); err != nil {
					return err
				}
				kept = append(kept, took)
				if took, err = served(open, ""); err != nil {
					return err
				}
				public = append(public, took)
			}
		}
		e.t.Logf("access key: median request: first with a key %s, with a kept answer %s, a link open to anyone %s", quantile(first, .5), quantile(kept, .5), quantile(public, .5))
		return nil
	})
	e.step("access key: 100 requests a second", func() error {
		var mu sync.Mutex
		var took []time.Duration
		var failed []error
		var wait sync.WaitGroup
		tick := time.NewTicker(time.Second / rate)
		defer tick.Stop()
		for range int(during.Seconds()) * rate {
			<-tick.C
			wait.Go(func() {
				d, err := served(private, keys[1].Secret)
				mu.Lock()
				defer mu.Unlock()
				if took = append(took, d); err != nil {
					failed = append(failed, err)
				}
			})
		}
		wait.Wait()
		e.t.Logf("access key: %d requests at %d a second: median %s, 99%% within %s, %d failed", len(took), rate, quantile(took, .5), quantile(took, .99), len(failed))
		if len(failed) > 0 {
			return fmt.Errorf("%d of %d requests failed, the first: %w", len(failed), len(took), failed[0])
		}
		return nil
	})
	e.step("access key: a deleted key stops within 10 s", func() error {
		if _, err := e.pb(machine, "tunnel", "key", "delete", leased.ID, keys[1].ID, "--yes", "--json"); err != nil {
			return err
		}
		deleted := time.Now()
		for {
			status, body, _, err := get(private, keys[1].Secret)
			if err == nil && status == http.StatusNotFound {
				e.t.Logf("access key: refused %s after it was deleted", time.Since(deleted).Round(100*time.Millisecond))
				return nil
			}
			if time.Since(deleted) > 11*time.Second {
				return fmt.Errorf("still answered %d %v: %s", status, err, lastBytes(body, 200))
			}
			time.Sleep(200 * time.Millisecond)
		}
	})
}
