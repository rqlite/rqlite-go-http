# Developing rqlite-go-http

This is a thin, concurrent Go client for the [rqlite HTTP API](https://rqlite.io/docs/api/).
The root package is `http`. External callers import `github.com/rqlite/rqlite-go-http`
as `rqlitehttp` to distinguish it from `net/http`. The module targets Go 1.25.1
and uses only the standard library. Keep public examples in `README.md` and
`example/main.go` in sync with API changes.

## Changing an endpoint

- In `http.go`, follow the path constants and `Client` methods. Use the request
  helpers that call `doRequest` so the caller's context, HTTP client, base URL
  path and query, Basic Auth, and host selection apply consistently.
- Check all three SQL paths when changing shared behavior. `Execute` handles
  writes, `Query` handles reads, and `Request` supports mixed batches. Each
  `*Single` method builds one statement and calls its batch method with nil options.
- In `statements.go`, `SQLStatements` encodes a batch as a JSON array. Each
  element is a bare SQL string, `[sql, arg1, arg2]`, or `[sql, {name: value}]`.
  `NewSQLStatement` treats a sole `map[string]any` argument as named parameters.
- In `options.go`, add exported fields with tags like `uvalue:"raft_index,omitempty"`.
  `makeURLValues` accepts nil options, formats durations and read consistency
  levels specially, and silently skips unsupported kinds. Test both the encoded
  value and omission at the zero value.

## Decoding SQL responses

- Preserve `json.Number` for numbers in rows, including inside custom
  `UnmarshalJSON` methods. Use `decodeUseNumber` to avoid losing precision.
- For `Query` and `Request`, cover both default (`columns`, `values`) and
  associative (`rows`, map-valued `types`) results. `decodeResults` tries the
  default slice first, so even an associative request can yield a default
  slice for error-only results. The typed getters panic on a mismatched type.
- HTTP and decoding failures return Go errors. An HTTP 200 can still carry a
  database error. `resp.Err()` checks the top-level error first, then wraps the
  first failed statement with its zero-based index. Preserve `errors.As` access
  to `*StatementError`. With `PromoteErrors(true)`, return **both** the decoded
  response and `resp.Err()`.
- Accept legacy `error` strings and structured `error_v2` objects on every result
  type. Prefer the structured error when both appear. SQLite codes are optional.

## Retries, streaming, and concurrency

- `NewClient` uses a single-host loopback balancer. In `doRequest`, balancers
  implementing `MarkBad` enable body buffering for replay and failover on
  `http.Client.Do` errors. HTTP status codes are handled by endpoint methods.
  Be careful extending retries because a write may already have taken effect.
- Keep `Load` and `Boot` streaming for non-retrying clients. `Load` reads up to
  13 bytes to detect SQLite and puts them back with `io.MultiReader`. Close
  response bodies in the client except on successful `Backup`, where the caller
  owns the returned `io.ReadCloser`.
- Keep shared state safe for concurrent use. In `balancers.go`, round-robin and
  random balancers run background checks only with a checker and a positive
  interval. Run callbacks outside locks. Keep `Close` idempotent and wait for
  workers to exit. `Client.Close` delegates to `LoadBalancerCloser`.

## Verification

Use same-package, table-driven tests in the matching `*_test.go` file. Use
`httptest.NewServer` in `http_test.go` to check the method, path, query, headers,
body, and decoded response. `testdata/simple.db` is the binary load fixture.

Run the checks from `.circleci/config.yml` at the module root. `gofmt -l .`
should print nothing.

```sh
gofmt -l .
go vet ./...
go test -v ./...
go test -v -race ./...
```

Leave `RQLITE_GO_HTTP_E2E_HOST` unset for unit tests. The `Test_EndToEnd*`
tests in `e2e_test.go` **drop and recreate tables**. Use a disposable rqlite
node with structured error support (v10.6.0 or later). Supply only the host,
since the tests construct `http://<host>:4001`. CircleCI uses `rqlite/rqlite:latest`.

```sh
RQLITE_GO_HTTP_E2E_HOST=localhost go test -v -count=1 -run '^Test_EndToEnd' ./...
```

## Git pushes

Never push to a remote `master` branch unless I explicitly ask you to push to `master` for that specific push. Check the destination branch before pushing. A general request such as “push it” or “push them” does not authorize a push to `master`, even when it is the current branch or configured upstream. If the destination would be `master` and I have not explicitly named it, stop and ask which branch to push to.
