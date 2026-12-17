package http

import (
	"errors"
	"fmt"
	"iter"
	"math/rand/v2"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultCooldown is the time a failed host is skipped when the configured cooldown is zero.
const DefaultCooldown = 10 * time.Second

var (
	// ErrNoHostsAvailable is returned when no hosts are available.
	ErrNoHostsAvailable = errors.New("no hosts available")

	// ErrDuplicateAddresses is returned when duplicate addresses are provided
	// to a balancer.
	ErrDuplicateAddresses = errors.New("duplicate addresses provided")

	// ErrNoURLSupplied is returned when no host URLs are supplied.
	ErrNoURLSupplied = errors.New("no host URLs supplied")
)

func parseHost(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf("expected an HTTP or HTTPS URL with a host, got %q", u.Redacted())
	}
	return u, nil
}

// LoopbackBalancer always selects the same node.
type LoopbackBalancer struct {
	u *url.URL
}

// NewLoopbackBalancer returns a new LoopbackBalancer.
func NewLoopbackBalancer(address string) (*LoopbackBalancer, error) {
	u, err := parseHost(address)
	if err != nil {
		return nil, err
	}
	return &LoopbackBalancer{u: u}, nil
}

// Hosts yields the configured URL once.
func (lb *LoopbackBalancer) Hosts() iter.Seq[*url.URL] {
	return func(yield func(*url.URL) bool) {
		yield(lb.u)
	}
}

// MarkBad has no effect on a single-node client.
func (lb *LoopbackBalancer) MarkBad(*url.URL) {}

type host struct {
	url        *url.URL
	retryAfter time.Time
}

type hostPool struct {
	mu       sync.RWMutex
	hosts    []host
	index    map[string]int
	cooldown time.Duration
}

func newHostPool(urls []string, cooldown time.Duration) (*hostPool, error) {
	if len(urls) == 0 {
		return nil, ErrNoURLSupplied
	}
	if cooldown < 0 {
		return nil, errors.New("cooldown cannot be negative")
	}
	if cooldown == 0 {
		cooldown = DefaultCooldown
	}
	p := &hostPool{
		hosts:    make([]host, len(urls)),
		index:    make(map[string]int, len(urls)),
		cooldown: cooldown,
	}
	for i, address := range urls {
		u, err := parseHost(address)
		if err != nil {
			return nil, err
		}
		key := u.String()
		if _, ok := p.index[key]; ok {
			return nil, ErrDuplicateAddresses
		}
		p.index[key] = i
		p.hosts[i].url = u
	}
	return p, nil
}

// MarkBad excludes u from new requests for one cooldown period.
// An unknown URL is ignored.
func (p *hostPool) MarkBad(u *url.URL) {
	if u == nil {
		return
	}
	i, ok := p.index[u.String()]
	if !ok {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hosts[i].retryAfter = time.Now().Add(p.cooldown)
}

// Healthy returns the currently eligible URLs in configuration order.
func (p *hostPool) Healthy() []*url.URL {
	return p.snapshot(false)
}

// Bad returns the URLs still in cooldown.
func (p *hostPool) Bad() []*url.URL {
	return p.snapshot(true)
}

// Take one snapshot so a cooldown expiring during a request cannot extend
// its iteration. Callers can mark hosts bad without holding the pool lock.
func (p *hostPool) snapshot(bad bool) []*url.URL {
	p.mu.RLock()
	defer p.mu.RUnlock()
	now := time.Now()
	hosts := make([]*url.URL, 0, len(p.hosts))
	for _, h := range p.hosts {
		if now.Before(h.retryAfter) == bad {
			hosts = append(hosts, h.url)
		}
	}
	return hosts
}

// RoundRobinBalancer rotates the first eligible host for each request.
type RoundRobinBalancer struct {
	*hostPool
	next atomic.Uint64
}

// NewRoundRobinBalancer creates a round-robin balancer. A zero cooldown
// selects DefaultCooldown.
func NewRoundRobinBalancer(urls []string, cooldown time.Duration) (*RoundRobinBalancer, error) {
	p, err := newHostPool(urls, cooldown)
	if err != nil {
		return nil, err
	}
	return &RoundRobinBalancer{hostPool: p}, nil
}

// Hosts yields each eligible host once in round-robin order.
func (b *RoundRobinBalancer) Hosts() iter.Seq[*url.URL] {
	hosts := b.Healthy()
	if len(hosts) == 0 {
		return slices.Values(hosts)
	}
	start := int((b.next.Add(1) - 1) % uint64(len(hosts)))
	return func(yield func(*url.URL) bool) {
		for i := range hosts {
			if !yield(hosts[(start+i)%len(hosts)]) {
				return
			}
		}
	}
}

// RandomBalancer chooses a random ordering for each request.
type RandomBalancer struct {
	*hostPool
}

// NewRandomBalancer creates a random balancer. A zero cooldown selects
// DefaultCooldown.
func NewRandomBalancer(urls []string, cooldown time.Duration) (*RandomBalancer, error) {
	p, err := newHostPool(urls, cooldown)
	if err != nil {
		return nil, err
	}
	return &RandomBalancer{hostPool: p}, nil
}

// Hosts yields each eligible host once in random order.
func (b *RandomBalancer) Hosts() iter.Seq[*url.URL] {
	hosts := b.Healthy()
	rand.Shuffle(len(hosts), func(i, j int) { hosts[i], hosts[j] = hosts[j], hosts[i] })
	return slices.Values(hosts)
}
