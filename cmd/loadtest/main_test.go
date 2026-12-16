package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSummarize(t *testing.T) {
	var rs []result
	for i := 1; i <= 100; i++ {
		rs = append(rs, result{at: time.Duration(i-1) * 100 * time.Millisecond, status: 200, target: "a", latency: time.Duration(i) * time.Millisecond})
	}
	rs = append(rs, result{at: 6 * time.Second, status: 503}, result{at: 7 * time.Second, status: 0})
	s := summarize(rs, 5*time.Second, 10*time.Second)
	if s.sent != 102 || s.byStatus[200] != 100 || s.byStatus[503] != 1 || s.byStatus[0] != 1 || s.byTarget["a"] != 100 {
		t.Fatalf("counts: %+v", s)
	}
	if s.p50 != 50*time.Millisecond || s.p95 != 95*time.Millisecond || s.p99 != 99*time.Millisecond || s.max != 100*time.Millisecond {
		t.Fatalf("percentiles: %v %v %v %v", s.p50, s.p95, s.p99, s.max)
	}
	if s.rps != 10.2 {
		t.Fatalf("rps %v", s.rps)
	}
	if len(s.buckets) != 2 || s.buckets[0]["a/200"] != 50 || s.buckets[1]["a/200"] != 50 || s.buckets[1]["-/503"] != 1 {
		t.Fatalf("buckets: %+v", s.buckets)
	}
	if out := s.String(); !strings.Contains(out, "p99") || !strings.Contains(out, "a/200") {
		t.Fatalf("printout: %s", out)
	}
}

func TestRunAgainstFake(t *testing.T) {
	var got, bad atomic.Int64
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Add(1)
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Path != "/v1/complete" {
			bad.Add(1)
		}
		_, _ = w.Write([]byte(`{"data":{"target":"fake_a"}}`))
	}))
	defer gw.Close()
	var mu sync.Mutex
	var ctl []string
	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ctl = append(ctl, r.URL.Path)
		mu.Unlock()
		w.WriteHeader(204)
	}))
	defer fail.Close()
	cfg := config{url: gw.URL, rps: 20, duration: time.Second, failURL: fail.URL, failAt: 200 * time.Millisecond, recoverAt: 600 * time.Millisecond}
	s, err := run(context.Background(), cfg, "tok")
	if err != nil {
		t.Fatal(err)
	}
	if n := got.Load(); n < 15 || n > 25 {
		t.Fatalf("requests: %d", n)
	}
	if bad.Load() != 0 || s.byStatus[200] != int(got.Load()) {
		t.Fatalf("bad %d summary %+v", bad.Load(), s)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ctl) != 2 || ctl[0] != "/control/fail" || ctl[1] != "/control/recover" {
		t.Fatalf("control calls: %v", ctl)
	}
}

func TestMainRunRequiresToken(t *testing.T) {
	if err := mainRun([]string{"-duration", "1s"}, func(string) string { return "" }, &strings.Builder{}); err == nil {
		t.Fatal("expected error without token")
	}
}

func TestMainRunRejectsBadFlags(t *testing.T) {
	env := func(string) string { return "tok" }
	if err := mainRun([]string{"-rps", "0"}, env, &strings.Builder{}); err == nil {
		t.Fatal("expected error for rps 0")
	}
	if err := mainRun([]string{"-bogus"}, env, &strings.Builder{}); err == nil {
		t.Fatal("expected flag error")
	}
}
