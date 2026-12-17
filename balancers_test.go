package http

import (
	"net/url"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Test_LoopbackBalancer checks that each iteration yields the configured URL
// exactly once, even after MarkBad is called.
func Test_LoopbackBalancer(t *testing.T) {
	lb, err := NewLoopbackBalancer("https://one/prefix?pretty")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		hosts := slices.Collect(lb.Hosts())
		if len(hosts) != 1 || hosts[0].String() != "https://one/prefix?pretty" {
			t.Fatalf("unexpected hosts: %v", hosts)
		}
		lb.MarkBad(hosts[0])
	}
}

// Test_Balancer_Validation checks that constructors reject negative cooldowns,
// empty host lists, duplicate addresses, and invalid URLs.
func Test_Balancer_Validation(t *testing.T) {
	urls := []string{"http://one"}
	if _, err := NewRoundRobinBalancer(urls, -time.Second); err == nil {
		t.Fatal("round-robin balancer accepted negative cooldown")
	}
	if _, err := NewRandomBalancer(urls, -time.Second); err == nil {
		t.Fatal("random balancer accepted negative cooldown")
	}

	for _, tc := range []struct {
		name string
		urls []string
	}{
		{"empty", nil},
		{"duplicate", []string{"http://one", "http://one"}},
		{"relative", []string{"one"}},
		{"missing host", []string{"http:///path"}},
		{"invalid scheme", []string{"ftp://one"}},
		{"invalid URL", []string{"http://%"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewRoundRobinBalancer(tc.urls, 0); err == nil {
				t.Error("expected round-robin balancer to return an error")
			}
			if _, err := NewRandomBalancer(tc.urls, 0); err == nil {
				t.Error("expected random balancer to return an error")
			}
			if len(tc.urls) == 1 {
				if _, err := NewLoopbackBalancer(tc.urls[0]); err == nil {
					t.Error("expected loopback balancer to return an error")
				}
			}
		})
	}
}

// Test_RoundRobinOrder verifies that each call to Hosts advances the starting
// host by one, even when the previous iteration ended early.
func Test_RoundRobinOrder(t *testing.T) {
	lb, err := NewRoundRobinBalancer([]string{"http://one", "http://two", "http://three"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	for u := range lb.Hosts() {
		if u.Host != "one" {
			t.Fatalf("first host = %s", u)
		}
		break
	}
	for _, want := range [][]string{{"two", "three", "one"}, {"three", "one", "two"}, {"one", "two", "three"}} {
		var got []string
		for u := range lb.Hosts() {
			got = append(got, u.Host)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

// Test_Balancer_Cooldown verifies that both balancers exclude marked hosts
// until the default or configured cooldown expires.
func Test_Balancer_Cooldown(t *testing.T) {
	for _, cooldown := range []time.Duration{0, 2 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			balancers := testBalancers(t, cooldown)
			for _, lb := range balancers {
				lb.MarkBad(&url.URL{Scheme: "http", Host: "unknown"})
				if len(lb.Bad()) != 0 {
					t.Fatal("unknown host marked bad")
				}
				seen := make(map[string]bool)
				for u := range lb.Hosts() {
					if seen[u.Host] {
						t.Fatalf("repeated host %s", u)
					}
					seen[u.Host] = true
					// MarkBad must be safe to call from inside the iterator.
					lb.MarkBad(u)
				}
				if len(seen) != 3 || len(lb.Bad()) != 3 || len(lb.Healthy()) != 0 {
					t.Fatalf("seen=%v bad=%v", seen, lb.Bad())
				}
			}
			delay := cooldown
			if delay == 0 {
				delay = 10 * time.Second
			}
			time.Sleep(delay - time.Nanosecond)
			for _, lb := range balancers {
				for u := range lb.Hosts() {
					t.Fatalf("returned host %s before cooldown expired", u)
				}
			}
			time.Sleep(time.Nanosecond)
			for _, lb := range balancers {
				if len(slices.Collect(lb.Hosts())) != 3 || len(lb.Bad()) != 0 || len(lb.Healthy()) != 3 {
					t.Fatalf("hosts did not recover: %v", lb.Bad())
				}
			}
		})
	}
}

// Test_Balancer_Snapshot checks that a host whose cooldown expires during
// iteration becomes eligible only on the next call to Hosts.
func Test_Balancer_Snapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, lb := range testBalancers(t, time.Second) {
			bad := lb.Healthy()[0]
			lb.MarkBad(bad)
			var got []string
			for u := range lb.Hosts() {
				if u.String() == bad.String() {
					t.Fatal("restored host joined in-flight request")
				}
				got = append(got, u.Host)
				time.Sleep(time.Second)
			}
			slices.Sort(got)
			if !slices.Equal(got, []string{"three", "two"}) || len(slices.Collect(lb.Hosts())) != 3 {
				t.Fatalf("unexpected snapshot: %v", got)
			}
		}
	})
}

// Test_Balancer_Concurrent checks that concurrent iterators yield each healthy
// host exactly once while other goroutines mark a host bad.
func Test_Balancer_Concurrent(t *testing.T) {
	for name, lb := range testBalancers(t, time.Hour) {
		t.Run(name, func(t *testing.T) {
			var wg sync.WaitGroup
			for range 16 {
				wg.Go(func() {
					for range 50 {
						seen := make(map[string]bool)
						for u := range lb.Hosts() {
							if seen[u.Host] {
								t.Errorf("repeated host %s", u)
							}
							seen[u.Host] = true
							if u.Host == "one" {
								lb.MarkBad(u)
							}
						}
						if !seen["two"] || !seen["three"] {
							t.Errorf("missing hosts: %v", seen)
						}
					}
				})
			}
			wg.Wait()
		})
	}
}

type poolBalancer interface {
	LoadBalancer
	Healthy() []*url.URL
	Bad() []*url.URL
}

func testBalancers(t *testing.T, cooldown time.Duration) map[string]poolBalancer {
	t.Helper()
	urls := []string{"http://one", "http://two", "http://three"}
	rr, err := NewRoundRobinBalancer(urls, cooldown)
	if err != nil {
		t.Fatal(err)
	}
	random, err := NewRandomBalancer(urls, cooldown)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]poolBalancer{"round robin": rr, "random": random}
}
