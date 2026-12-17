# Load balancer redesign

The balancer chooses eligible nodes. The HTTP client decides whether a
request can safely be repeated. A failed write can affect a node's health
without triggering a second write.

## 1. Give each request a fresh iterator

Replace Next and the optional badHostMarker assertion with one interface.

```go
type LoadBalancer interface {
    Hosts() iter.Seq[*url.URL]
    MarkBad(host *url.URL)
}
```

Each call to Hosts yields each eligible node at most once. The client can
stop after the first success. A node that recovers mid-request can be
selected by the next request. Custom balancers will need to adopt the new
interface.

## 2. Share host management

Use one private host pool for round-robin and random selection. Validate
URLs, reject duplicates and track when each excluded node becomes eligible
again. Take a snapshot under a lock, then release the lock before yielding
hosts or calling user code.

## 3. Keep selection policies small

- Loopback always yields its one node. MarkBad does nothing.
- Round-robin rotates the starting node once per request.
- Random shuffles eligible nodes once per request.

## 4. Make exclusion temporary

Start with a configurable cooldown, provisionally 10 seconds. MarkBad sets
a retry time. Hosts checks it on demand, so recovery needs no background
goroutine. If all nodes are cooling down, fail promptly.

Use cooldown alone. Remove HostChecker and the background workers.
Keep Client.Close compatible with custom balancers that need cleanup.

## 5. Simplify Client.doRequest

- Check the caller's context before each attempt and after transport
  failures. Cancellation and caller deadlines leave host health unchanged.
- Mark a host unavailable for clear connection failures such as refusal.
  HTTP responses and per-attempt timeouts leave host health unchanged.
- Retry only GET and /db/query. Return the original error immediately for
  possible writes, including /db/request. Keep Load and Boot streaming.
- If the iterator yields no hosts, return ErrNoHostsAvailable. If all read
  attempts fail, wrap both ErrNoHostsAvailable and the last transport error.

## Verification

Write focused tests before each change. Cover ordering, early exit, no
repeats, exhaustion, cooldown expiry, concurrent requests, cancellation
and a lost response after a committed write. Use a controllable clock for
cooldown tests. Run formatting, vet, unit tests and the race detector.
