// Command loadtest drives a gateway at a fixed request rate (open loop) and prints a summary.
// The token comes from GATEWAY_TOKEN and is never printed.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type config struct {
	url, failURL      string
	rps               int
	duration          time.Duration
	failAt, recoverAt time.Duration
}

type result struct {
	at      time.Duration // send time since start
	status  int           // 0 = transport error
	target  string
	latency time.Duration
}

type summary struct {
	sent               int
	rps                float64
	byStatus           map[int]int
	byTarget           map[string]int
	p50, p95, p99, max time.Duration
	bucket             time.Duration
	buckets            []map[string]int // "target/status" -> count, per bucket
}

func pct(sorted []time.Duration, p int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := (len(sorted)*p + 99) / 100 // nearest rank
	return sorted[i-1]
}

func label(r result) string {
	t := r.target
	if t == "" {
		t = "-"
	}
	return fmt.Sprintf("%s/%d", t, r.status)
}

// summarize is pure; elapsed is the run length used for the achieved rate.
func summarize(rs []result, bucket, elapsed time.Duration) summary {
	s := summary{sent: len(rs), byStatus: map[int]int{}, byTarget: map[string]int{}, bucket: bucket}
	var lat []time.Duration
	for _, r := range rs {
		s.byStatus[r.status]++
		if r.target != "" {
			s.byTarget[r.target]++
		}
		if r.status == 200 {
			lat = append(lat, r.latency)
		}
		b := int(r.at / bucket)
		for len(s.buckets) <= b {
			s.buckets = append(s.buckets, map[string]int{})
		}
		s.buckets[b][label(r)]++
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	s.p50, s.p95, s.p99 = pct(lat, 50), pct(lat, 95), pct(lat, 99)
	if len(lat) > 0 {
		s.max = lat[len(lat)-1]
	}
	if elapsed > 0 {
		s.rps = float64(len(rs)) / elapsed.Seconds()
	}
	return s
}

func sortedKeys[K ~int | ~string, V any](m map[K]V) []K {
	ks := make([]K, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i] < ks[j] })
	return ks
}

func (s summary) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "requests sent: %d (achieved %.1f req/s)\n", s.sent, s.rps)
	b.WriteString("by status:")
	for _, k := range sortedKeys(s.byStatus) {
		fmt.Fprintf(&b, " %d=%d", k, s.byStatus[k])
	}
	b.WriteString("\nby target:")
	for _, k := range sortedKeys(s.byTarget) {
		fmt.Fprintf(&b, " %s=%d", k, s.byTarget[k])
	}
	fmt.Fprintf(&b, "\nlatency of 200s: p50 %v p95 %v p99 %v max %v\n", s.p50, s.p95, s.p99, s.max)
	for i, m := range s.buckets {
		fmt.Fprintf(&b, "%3ds-%3ds:", i*int(s.bucket.Seconds()), (i+1)*int(s.bucket.Seconds()))
		for _, k := range sortedKeys(m) {
			fmt.Fprintf(&b, " %s=%d", k, m[k])
		}
		b.WriteString("\n")
	}
	return b.String()
}

func control(ctx context.Context, c *http.Client, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("control %s: status %d", url, resp.StatusCode)
	}
	return nil
}

func one(ctx context.Context, c *http.Client, cfg config, token string, n int, at time.Duration) result {
	body, _ := json.Marshal(map[string]any{"feature": "explain", "system": "You are a load test.", "user": fmt.Sprintf("request %d", n), "max_tokens": 20})
	r := result{at: at}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.url+"/v1/complete", bytes.NewReader(body))
	if err != nil {
		return r
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	start := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		r.latency = time.Since(start)
		return r
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	r.latency, r.status = time.Since(start), resp.StatusCode
	var env struct {
		Data struct {
			Target string `json:"target"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &env) == nil {
		r.target = env.Data.Target
	}
	return r
}

func run(ctx context.Context, cfg config, token string) (summary, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	start := time.Now()
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		rs  []result
		cwg sync.WaitGroup
	)
	ctlErr := make(chan error, 2)
	if cfg.failURL != "" {
		for _, c := range []struct {
			at   time.Duration
			path string
		}{{cfg.failAt, "/control/fail"}, {cfg.recoverAt, "/control/recover"}} {
			cwg.Add(1)
			time.AfterFunc(c.at, func() {
				defer cwg.Done()
				if err := control(ctx, client, cfg.failURL+c.path); err != nil {
					ctlErr <- err
				}
			})
		}
	}
	tick := time.NewTicker(time.Second / time.Duration(cfg.rps))
	defer tick.Stop()
	deadline := time.After(cfg.duration)
loop:
	for n := 0; ; n++ {
		select {
		case <-ctx.Done():
			break loop
		case <-deadline:
			break loop
		case <-tick.C:
			at := time.Since(start)
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := one(ctx, client, cfg, token, n, at)
				mu.Lock()
				rs = append(rs, r)
				mu.Unlock()
			}()
		}
	}
	wg.Wait()
	cwg.Wait()
	close(ctlErr)
	s := summarize(rs, 5*time.Second, cfg.duration)
	return s, <-ctlErr
}

func mainRun(args []string, getenv func(string) string, out io.Writer) error {
	var cfg config
	fs := flag.NewFlagSet("loadtest", flag.ContinueOnError)
	fs.StringVar(&cfg.url, "url", "http://gateway:8080", "gateway base URL")
	fs.IntVar(&cfg.rps, "rps", 50, "requests per second")
	fs.DurationVar(&cfg.duration, "duration", 60*time.Second, "run length")
	fs.StringVar(&cfg.failURL, "fail-url", "", "fake provider base URL to toggle failing")
	fs.DurationVar(&cfg.failAt, "fail-at", 0, "when to start failing (with -fail-url)")
	fs.DurationVar(&cfg.recoverAt, "recover-at", 0, "when to recover (with -fail-url)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	token := getenv("GATEWAY_TOKEN")
	if token == "" {
		return fmt.Errorf("GATEWAY_TOKEN is required")
	}
	if cfg.rps < 1 || cfg.duration <= 0 {
		return fmt.Errorf("-rps must be >= 1 and -duration > 0")
	}
	s, err := run(context.Background(), cfg, token)
	fmt.Fprint(out, s.String())
	return err
}

func main() {
	if err := mainRun(os.Args[1:], os.Getenv, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "loadtest:", err)
		os.Exit(1)
	}
}
