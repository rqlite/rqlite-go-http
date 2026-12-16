package http

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultHTTPClient returns an HTTP client with a 5-second timeout.
func DefaultHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
	}
}

// NewHTTPTLSClientInsecure returns an HTTP client configured for simple TLS, but
// skipping server certificate verification. The client's timeout is
// set as 5 seconds.
func NewHTTPTLSClientInsecure() (*http.Client, error) {
	return tlsClient(&tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true,
	}), nil
}

// NewHTTPTLSClient returns an HTTP client configured for simple TLS, using the
// provided CA certificate.
func NewHTTPTLSClient(caCertPath string) (*http.Client, error) {
	pool, err := loadCertPool(caCertPath)
	if err != nil {
		return nil, err
	}
	return tlsClient(&tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    pool,
	}), nil
}

// NewHTTPMutualTLSClient returns an HTTP client configured for mutual TLS.
// It accepts paths for the client cert, client key, and trusted CA.
func NewHTTPMutualTLSClient(clientCertPath, clientKeyPath, caCertPath string) (*http.Client, error) {
	pool, err := loadCertPool(caCertPath)
	if err != nil {
		return nil, err
	}
	cert, err := tls.LoadX509KeyPair(clientCertPath, clientKeyPath)
	if err != nil {
		return nil, err
	}
	return tlsClient(&tls.Config{
		MinVersion:   tls.VersionTLS12,
		RootCAs:      pool,
		Certificates: []tls.Certificate{cert},
	}), nil
}

func loadCertPool(caCertPath string) (*x509.CertPool, error) {
	asn1Data, err := os.ReadFile(caCertPath)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(asn1Data) {
		return nil, fmt.Errorf("failed to append CA certs from PEM")
	}
	return pool, nil
}

func tlsClient(cfg *tls.Config) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = cfg
	return &http.Client{
		Transport: transport,
		Timeout:   5 * time.Second,
	}
}

// StatementError describes why a statement failed.
//
// It is the decoded form of the "error_v2" object returned by rqlite v10.6.0
// and later. When the response comes from an older rqlite, or the legacy error
// format was requested, only Message is set, taken from the "error" field.
type StatementError struct {
	// Message is the error message reported by rqlite.
	Message string `json:"message"`

	// SQLite holds the result codes reported by SQLite. It is nil if the failure
	// did not originate in SQLite, for example a timeout.
	SQLite *SQLiteError `json:"sqlite,omitempty"`
}

// Error implements the error interface.
func (e *StatementError) Error() string {
	return e.Message
}

// SQLiteError holds the result codes SQLite reported for a failed statement.
// See https://www.sqlite.org/rescode.html for their meaning.
type SQLiteError struct {
	Code         int `json:"code,omitempty"`
	ExtendedCode int `json:"extended_code,omitempty"`
	SystemErrno  int `json:"system_errno,omitempty"`
}

// legacyError captures the deprecated "error" field of a statement result,
// which rqlite sends before v10.6.0 or when the v1 error format is requested.
// It is embedded alongside a result during decoding so both forms are read
// in a single pass.
type legacyError struct {
	Message string `json:"error"`
}

// merge returns the structured error if present, otherwise an error built
// from the legacy message, or nil if the statement succeeded.
func (l legacyError) merge(structured *StatementError) *StatementError {
	if structured != nil {
		return structured
	}
	if l.Message != "" {
		return &StatementError{Message: l.Message}
	}
	return nil
}

// statementError wraps the error of the statement at index i so that the
// returned error names the statement, while errors.As still reaches the
// underlying *StatementError.
func statementError(i int, e *StatementError) error {
	return fmt.Errorf("statement %d: %w", i, e)
}

// ExecuteResponse represents the JSON returned by /db/execute.
type ExecuteResponse struct {
	Results        []ExecuteResult `json:"results"`
	Time           float64         `json:"time,omitempty"`
	Error          string          `json:"error,omitempty"`
	SequenceNumber int64           `json:"sequence_number,omitempty"`
	RaftIndex      int64           `json:"raft_index,omitempty"`
}

// Err returns the first error in the response, or nil if the request and every
// statement succeeded. A request-level error is returned as is. A statement-level
// error is a *StatementError wrapped with the index of the failed statement, so
// use errors.As to retrieve it.
func (er *ExecuteResponse) Err() error {
	return executeResponseError(er.Error, er.Results)
}

// LoadResponse represents the JSON returned by /db/load. A successful
// binary restore can have no statement results.
type LoadResponse struct {
	Results []ExecuteResult `json:"results"`
	Time    float64         `json:"time,omitempty"`
	Error   string          `json:"error,omitempty"`
}

// Err returns the request error or the first statement error, as in
// ExecuteResponse.Err. It returns nil if the load succeeded.
func (lr *LoadResponse) Err() error {
	return executeResponseError(lr.Error, lr.Results)
}

func executeResponseError(message string, results []ExecuteResult) error {
	if message != "" {
		return errors.New(message)
	}
	for i, result := range results {
		if result.Error != nil {
			return statementError(i, result.Error)
		}
	}
	return nil
}

// ExecuteResult is a statement result in an ExecuteResponse or LoadResponse.
type ExecuteResult struct {
	LastInsertID int64   `json:"last_insert_id"`
	RowsAffected int64   `json:"rows_affected"`
	Time         float64 `json:"time,omitempty"`

	// Statements with a RETURNING clause can return rows like a query.
	Columns []string `json:"columns,omitempty"`
	Types   []string `json:"types,omitempty"`
	Values  [][]any  `json:"values,omitempty"`

	// Error is set if the statement failed.
	Error *StatementError `json:"error_v2,omitempty"`
}

// UnmarshalJSON implements json.Unmarshaler, accepting both the legacy and
// structured error fields.
func (r *ExecuteResult) UnmarshalJSON(data []byte) error {
	type Alias ExecuteResult
	aux := struct {
		*Alias
		legacyError
	}{Alias: (*Alias)(r)}
	if err := decodeUseNumber(data, &aux); err != nil {
		return err
	}
	r.Error = aux.merge(r.Error)
	return nil
}

// QueryResults is a placeholder for either []QueryResult or []QueryResultAssoc.
type QueryResults any

// QueryResponse represents the JSON returned by /db/query.
//
// To access the results, type assert QueryResponse.Results to either []QueryResult or
// []QueryResultAssoc checking the type at runtime, or if you know the type in advance,
// use GetQueryResults or GetQueryResultsAssoc.
type QueryResponse struct {
	Results   QueryResults `json:"results"`
	Time      float64      `json:"time,omitempty"`
	Error     string       `json:"error,omitempty"`
	RaftIndex int64        `json:"raft_index,omitempty"`
}

// QueryResult is an element of QueryResponse.Results. This is the default form
// returned by rqlite.
type QueryResult struct {
	Columns []string `json:"columns"`
	Types   []string `json:"types"`
	Values  [][]any  `json:"values"`
	Time    float64  `json:"time,omitempty"`

	// Error is set if the statement failed.
	Error *StatementError `json:"error_v2,omitempty"`
}

// UnmarshalJSON implements json.Unmarshaler, accepting both the legacy and
// structured error fields.
func (r *QueryResult) UnmarshalJSON(data []byte) error {
	type Alias QueryResult
	aux := struct {
		*Alias
		legacyError
	}{Alias: (*Alias)(r)}
	if err := decodeUseNumber(data, &aux); err != nil {
		return err
	}
	r.Error = aux.merge(r.Error)
	return nil
}

// QueryResultAssoc is an element of QueryResponse.Results, but in an associative form.
// This is returned by rqlite when the "associative" form is requested.
type QueryResultAssoc struct {
	Types map[string]string `json:"types"`
	Rows  []map[string]any  `json:"rows"`
	Time  float64           `json:"time,omitempty"`

	// Error is set if the statement failed.
	Error *StatementError `json:"error_v2,omitempty"`
}

// UnmarshalJSON implements json.Unmarshaler, accepting both the legacy and
// structured error fields.
func (r *QueryResultAssoc) UnmarshalJSON(data []byte) error {
	type Alias QueryResultAssoc
	aux := struct {
		*Alias
		legacyError
	}{Alias: (*Alias)(r)}
	if err := decodeUseNumber(data, &aux); err != nil {
		return err
	}
	r.Error = aux.merge(r.Error)
	return nil
}

// Err returns the first error in the response, or nil if the request and every
// statement succeeded. A request-level error is returned as is. A statement-level
// error is a *StatementError wrapped with the index of the failed statement, so
// use errors.As to retrieve it.
func (qr *QueryResponse) Err() error {
	if qr.Error != "" {
		return errors.New(qr.Error)
	}
	switch v := qr.Results.(type) {
	case []QueryResult:
		for i, result := range v {
			if result.Error != nil {
				return statementError(i, result.Error)
			}
		}
	case []QueryResultAssoc:
		for i, result := range v {
			if result.Error != nil {
				return statementError(i, result.Error)
			}
		}
	}
	return nil
}

// GetQueryResults returns the results as a slice of QueryResult. This can be convenient
// when the caller knows the type of the results in advance. If the results are not a
// slice of QueryResult, a panic will occur.
func (qr *QueryResponse) GetQueryResults() []QueryResult {
	return qr.Results.([]QueryResult)
}

// GetQueryResultsAssoc returns the results as a slice of QueryResultAssoc. This can be
// convenient when the caller knows the type of the results in advance. If the results
// are not a slice of QueryResultAssoc, a panic will occur.
func (qr *QueryResponse) GetQueryResultsAssoc() []QueryResultAssoc {
	return qr.Results.([]QueryResultAssoc)
}

// UnmarshalJSON implements the json.Unmarshaler interface for QueryResponse.
func (qr *QueryResponse) UnmarshalJSON(data []byte) error {
	return qr.decode(data, false)
}

func (qr *QueryResponse) decode(data []byte, associative bool) error {
	type Alias QueryResponse
	aux := &struct {
		Results json.RawMessage `json:"results"`
		*Alias
	}{Alias: (*Alias)(qr)}
	if err := decodeUseNumber(data, aux); err != nil {
		return err
	}
	results, err := decodeResults[QueryResult, QueryResultAssoc](aux.Results, associative)
	if err != nil {
		return err
	}
	qr.Results = results
	return nil
}

// RequestResponse represents the JSON returned by /db/request.
type RequestResponse struct {
	Results   any     `json:"results"`
	Time      float64 `json:"time,omitempty"`
	Error     string  `json:"error,omitempty"`
	RaftIndex int64   `json:"raft_index,omitempty"`
}

// RequestResult is an element of RequestResponse.Results.
// It may include either Query-like results, Execute-like results, or both.
type RequestResult struct {
	// Same fields as QueryResult plus ExecuteResult fields.
	// If read-only, LastInsertID and RowsAffected would be empty;
	// if write-only, Columns and Values would be empty.
	Columns      []string `json:"columns"`
	Types        []string `json:"types"`
	Values       [][]any  `json:"values"`
	LastInsertID *int64   `json:"last_insert_id"`
	RowsAffected *int64   `json:"rows_affected"`
	Time         float64  `json:"time,omitempty"`

	// Error is set if the statement failed.
	Error *StatementError `json:"error_v2,omitempty"`
}

// UnmarshalJSON implements json.Unmarshaler, accepting both the legacy and
// structured error fields.
func (r *RequestResult) UnmarshalJSON(data []byte) error {
	type Alias RequestResult
	aux := struct {
		*Alias
		legacyError
	}{Alias: (*Alias)(r)}
	if err := decodeUseNumber(data, &aux); err != nil {
		return err
	}
	r.Error = aux.merge(r.Error)
	return nil
}

// RequestResultAssoc is an element of RequestResponse.Results, but in an associative form.
// It may include Query-like results, Execute-like results, or both.
type RequestResultAssoc struct {
	Types        map[string]string `json:"types"`
	Rows         []map[string]any  `json:"rows"`
	LastInsertID *int64            `json:"last_insert_id"`
	RowsAffected *int64            `json:"rows_affected"`
	Time         float64           `json:"time,omitempty"`

	// Error is set if the statement failed.
	Error *StatementError `json:"error_v2,omitempty"`
}

// UnmarshalJSON implements json.Unmarshaler, accepting both the legacy and
// structured error fields.
func (r *RequestResultAssoc) UnmarshalJSON(data []byte) error {
	type Alias RequestResultAssoc
	aux := struct {
		*Alias
		legacyError
	}{Alias: (*Alias)(r)}
	if err := decodeUseNumber(data, &aux); err != nil {
		return err
	}
	r.Error = aux.merge(r.Error)
	return nil
}

// GetRequestResults returns the results as a slice of RequestResult. This can be convenient
// when the caller does not know the type of the results in advance. If the results are not
// a slice of RequestResult, a panic will occur.
func (rr *RequestResponse) GetRequestResults() []RequestResult {
	return rr.Results.([]RequestResult)
}

// GetRequestResultsAssoc returns the results as a slice of RequestResultAssoc. This can be
// convenient when the caller does not know the type of the results in advance. If the results
// are not a slice of RequestResultAssoc, a panic will occur.
func (rr *RequestResponse) GetRequestResultsAssoc() []RequestResultAssoc {
	return rr.Results.([]RequestResultAssoc)
}

// Err returns the first error in the response, or nil if the request and every
// statement succeeded. A request-level error is returned as is. A statement-level
// error is a *StatementError wrapped with the index of the failed statement, so
// use errors.As to retrieve it.
func (rr *RequestResponse) Err() error {
	if rr.Error != "" {
		return errors.New(rr.Error)
	}
	switch v := rr.Results.(type) {
	case []RequestResult:
		for i, result := range v {
			if result.Error != nil {
				return statementError(i, result.Error)
			}
		}
	case []RequestResultAssoc:
		for i, result := range v {
			if result.Error != nil {
				return statementError(i, result.Error)
			}
		}
	}
	return nil
}

// UnmarshalJSON implements the json.Unmarshaler interface for RequestResponse.
func (rr *RequestResponse) UnmarshalJSON(data []byte) error {
	return rr.decode(data, false)
}

func (rr *RequestResponse) decode(data []byte, associative bool) error {
	type Alias RequestResponse
	aux := &struct {
		Results json.RawMessage `json:"results"`
		*Alias
	}{Alias: (*Alias)(rr)}
	if err := decodeUseNumber(data, aux); err != nil {
		return err
	}
	results, err := decodeResults[RequestResult, RequestResultAssoc](aux.Results, associative)
	if err != nil {
		return err
	}
	rr.Results = results
	return nil
}

// decodeUseNumber JSON-decodes data into out using json.Number for numeric values.
func decodeUseNumber(data []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(out)
}

// Write-only and error-only results fit both shapes. Honor an explicit
// associative request, otherwise infer the shape for standalone JSON decoding.
func decodeResults[Default, Assoc any](data json.RawMessage, associative bool) (any, error) {
	var assoc []Assoc
	if associative {
		if len(data) == 0 {
			return assoc, nil
		}
		err := decodeUseNumber(data, &assoc)
		return assoc, err
	}
	if len(data) == 0 {
		return nil, nil
	}
	var def []Default
	if err := decodeUseNumber(data, &def); err == nil {
		return def, nil
	}
	if err := decodeUseNumber(data, &assoc); err == nil {
		return assoc, nil
	}
	return nil, fmt.Errorf("unable to unmarshal results into either []%T or []%T", *new(Default), *new(Assoc))
}

const (
	executePath = "/db/execute"
	queryPath   = "/db/query"
	requestPath = "/db/request"
	backupPath  = "/db/backup"
	loadPath    = "/db/load"
	bootPath    = "/boot"
	statusPath  = "/status"
	expvarPath  = "/debug/vars"
	nodesPath   = "/nodes"
	readyPath   = "/readyz"
	removePath  = "/remove"
)

// LoadBalancer is the interface load balancers must support.
type LoadBalancer interface {
	// Next returns the next URL to use for the request.
	Next() (*url.URL, error)
}

type badHostMarker interface {
	MarkBad(*url.URL)
}

// LoadBalancerCloser is implemented by load balancers that need to release
// resources (e.g. background health-check goroutines) when they are no longer
// in use.
type LoadBalancerCloser interface {
	Close() error
}

// Client is the main type through which rqlite is accessed.
type Client struct {
	lb         LoadBalancer
	httpClient *http.Client

	promoteErrors atomic.Bool

	mu            sync.RWMutex
	basicAuthUser string
	basicAuthPass string
}

func NewClient(baseURL string, httpClient *http.Client) (*Client, error) {
	lb, err := NewLoopbackBalancer(baseURL)
	if err != nil {
		return nil, err
	}
	return NewClientWithLoadBalancer(lb, httpClient)
}

// NewClientWithLoadBalancer creates a new Client that uses the given load balancer.
// If httpClient is nil, the default HTTP client is used.
func NewClientWithLoadBalancer(lb LoadBalancer, httpClient *http.Client) (*Client, error) {
	if lb == nil {
		return nil, fmt.Errorf("load balancer cannot be nil")
	}

	cl := &Client{
		lb:         lb,
		httpClient: httpClient,
	}
	if cl.httpClient == nil {
		cl.httpClient = DefaultHTTPClient()
	}
	return cl, nil
}

// NewRoundRobinClient creates a new Client that automatically selects
// nodes in round-robin order and suppports health checking for hosts marked bad.
func NewRoundRobinClient(baseURLs []string, chckFn HostChecker, d time.Duration, httpClient *http.Client) (*Client, error) {
	lb, err := NewRoundRobinBalancer(baseURLs, chckFn, d)
	if err != nil {
		return nil, err
	}
	return NewClientWithLoadBalancer(lb, httpClient)
}

// SetBasicAuth configures the client to use Basic Auth for all subsequent requests.
// Pass empty strings to disable Basic Auth.
func (c *Client) SetBasicAuth(username, password string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.basicAuthUser = username
	c.basicAuthPass = password
}

// PromoteErrors enables or disables the promotion of statement-level errors to Go errors.
//
// By default an operation on the client only returns an error if there is a failure at
// the HTTP level and it is up to the caller to inspect the response body for statement-level
// errors, for example by calling Err on the response.
//
// However if this method is called with true, then the client will also return the
// result of calling Err on the response, alongside the response itself. Use errors.As
// to retrieve the *StatementError from the returned error.
func (c *Client) PromoteErrors(b bool) {
	c.promoteErrors.Store(b)
}

// ExecuteSingle performs a single write operation (INSERT, UPDATE, DELETE) using /db/execute.
// args should be a single map of named parameters, or a slice of positional parameters.
// It is the caller's responsibility to ensure the correct number and type of parameters.
func (c *Client) ExecuteSingle(ctx context.Context, statement string, args ...any) (*ExecuteResponse, error) {
	stmt, err := NewSQLStatement(statement, args...)
	if err != nil {
		return nil, err
	}
	return c.Execute(ctx, SQLStatements{stmt}, nil)
}

// Execute executes one or more SQL statements (INSERT, UPDATE, DELETE) using /db/execute.
// opts may be nil, in which case default options are used.
func (c *Client) Execute(ctx context.Context, statements SQLStatements, opts *ExecuteOptions) (*ExecuteResponse, error) {
	body, err := statements.MarshalJSON()
	if err != nil {
		return nil, err
	}
	queryParams, err := makeURLValues(opts)
	if err != nil {
		return nil, err
	}

	resp, err := c.doJSONPostRequest(ctx, executePath, queryParams, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code: %d, body: %s", resp.StatusCode, respBody)
	}

	var executeResp ExecuteResponse
	execRespDec := json.NewDecoder(bytes.NewReader(respBody))
	execRespDec.UseNumber()
	if err := execRespDec.Decode(&executeResp); err != nil {
		return nil, err
	}

	if c.promoteErrors.Load() {
		return &executeResp, executeResp.Err()
	}
	return &executeResp, nil
}

// QuerySingle performs a single read operation (SELECT) using /db/query.
// args should be a single map of named parameters, or a slice of positional parameters.
// It is the caller's responsibility to ensure the correct number and type of parameters.
func (c *Client) QuerySingle(ctx context.Context, statement string, args ...any) (*QueryResponse, error) {
	stmt, err := NewSQLStatement(statement, args...)
	if err != nil {
		return nil, err
	}
	return c.Query(ctx, SQLStatements{stmt}, nil)
}

// Query performs a read operation (SELECT) using /db/query. opts may be nil, in which case default
// options are used.
func (c *Client) Query(ctx context.Context, statements SQLStatements, opts *QueryOptions) (*QueryResponse, error) {
	body, err := statements.MarshalJSON()
	if err != nil {
		return nil, err
	}
	queryParams, err := makeURLValues(opts)
	if err != nil {
		return nil, err
	}

	resp, err := c.doJSONPostRequest(ctx, queryPath, queryParams, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code: %d, body: %s", resp.StatusCode, respBody)
	}

	var queryResponse QueryResponse
	if err := queryResponse.decode(respBody, queryParams.Has("associative")); err != nil {
		return nil, err
	}
	if c.promoteErrors.Load() {
		return &queryResponse, queryResponse.Err()
	}
	return &queryResponse, nil
}

// RequestSingle sends a single statement, which can be either a read or write.
// args should be a single map of named parameters, or a slice of positional
// parameters. It is the caller's responsibility to ensure the correct number and
// type of parameters.
func (c *Client) RequestSingle(ctx context.Context, statement string, args ...any) (*RequestResponse, error) {
	stmt, err := NewSQLStatement(statement, args...)
	if err != nil {
		return nil, err
	}
	return c.Request(ctx, SQLStatements{stmt}, nil)
}

// Request sends both read and write statements in a single request using /db/request.
// opts may be nil, in which case default options are used.
func (c *Client) Request(ctx context.Context, statements SQLStatements, opts *RequestOptions) (*RequestResponse, error) {
	body, err := statements.MarshalJSON()
	if err != nil {
		return nil, err
	}
	reqParams, err := makeURLValues(opts)
	if err != nil {
		return nil, err
	}

	resp, err := c.doJSONPostRequest(ctx, requestPath, reqParams, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code: %d, body: %s", resp.StatusCode, respBody)
	}

	var reqResp RequestResponse
	if err := reqResp.decode(respBody, reqParams.Has("associative")); err != nil {
		return nil, err
	}
	if c.promoteErrors.Load() {
		return &reqResp, reqResp.Err()
	}
	return &reqResp, nil
}

// Backup requests a copy of the SQLite database from the node. opts may be nil, in which case
// default options are used. The caller is responsible for closing the returned io.ReadCloser
// when done with it.
func (c *Client) Backup(ctx context.Context, opts *BackupOptions) (io.ReadCloser, error) {
	reqParams, err := makeURLValues(opts)
	if err != nil {
		return nil, err
	}

	resp, err := c.doGetRequest(ctx, backupPath, reqParams)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}
	return resp.Body, nil
}

// Load streams data from r into the node, to load or restore data. Load automatically
// detects the format of the data, and can handle both plain text and SQLite binary data.
// opts may be nil, in which case default options are used.
// Check LoadResponse.Err for database errors. With PromoteErrors enabled,
// Load returns the response and its database error together.
func (c *Client) Load(ctx context.Context, r io.Reader, opts *LoadOptions) (*LoadResponse, error) {
	params, err := makeURLValues(opts)
	if err != nil {
		return nil, err
	}

	first13 := make([]byte, 13)
	n, err := io.ReadFull(r, first13)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	prefix := first13[:n]

	var resp *http.Response
	if validSQLiteData(prefix) {
		resp, err = c.doOctetStreamPostRequest(ctx, loadPath, params, io.MultiReader(bytes.NewReader(prefix), r))
	} else {
		resp, err = c.doPlainPostRequest(ctx, loadPath, params, io.MultiReader(bytes.NewReader(prefix), r))
	}
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("unexpected status code: %d, body: %s", resp.StatusCode, body)
	}

	// Some successful loads have an empty body.
	var result LoadResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil && err != io.EOF {
		return nil, err
	}
	if c.promoteErrors.Load() {
		return &result, result.Err()
	}
	return &result, nil
}

// Boot streams a raw SQLite file into a single-node system, effectively initializing
// the underlying SQLite database from scratch. It is an error to call this on anything
// but a single-node system.
func (c *Client) Boot(ctx context.Context, r io.Reader) error {
	resp, err := c.doOctetStreamPostRequest(ctx, bootPath, nil, r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("unexpected status code: %d, body: %s", resp.StatusCode, body)
	}
	return nil
}

// RemoveNode removes a node from the cluster. The node is identified by its ID.
func (c *Client) RemoveNode(ctx context.Context, id string) error {
	body, err := json.Marshal(map[string]string{"id": id})
	if err != nil {
		return err
	}
	resp, err := c.doRequest(ctx, http.MethodDelete, removePath, "application/json", nil, bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status code: %d, body: %s", resp.StatusCode, respBody)
	}
	return nil
}

// Status returns the status of the node.
func (c *Client) Status(ctx context.Context) (json.RawMessage, error) {
	resp, err := c.doGetRequest(ctx, statusPath, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code: %d, body: %s", resp.StatusCode, string(b))
	}
	return b, nil
}

// Expvar returns the Go expvar data from the node.
func (c *Client) Expvar(ctx context.Context) (json.RawMessage, error) {
	resp, err := c.doGetRequest(ctx, expvarPath, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code: %d, body: %s", resp.StatusCode, string(b))
	}
	return b, nil
}

// Nodes returns the list of known nodes in the cluster.
func (c *Client) Nodes(ctx context.Context, opts *NodeOptions) (json.RawMessage, error) {
	params, err := makeURLValues(opts)
	if err != nil {
		return nil, err
	}

	resp, err := c.doGetRequest(ctx, nodesPath, params)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code: %d, body: %s", resp.StatusCode, string(b))
	}
	return b, nil
}

// Ready returns the readiness of the node.
func (c *Client) Ready(ctx context.Context, opts *ReadyOptions) ([]byte, error) {
	params, err := makeURLValues(opts)
	if err != nil {
		return nil, err
	}
	resp, err := c.doGetRequest(ctx, readyPath, params)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code: %d, body: %s", resp.StatusCode, string(b))
	}
	return b, nil
}

// Version returns the version of software running on the node.
func (c *Client) Version(ctx context.Context) (string, error) {
	resp, err := c.doGetRequest(ctx, statusPath, nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	version := resp.Header.Get("X-RQLITE-VERSION")
	if version == "" {
		version = "unknown"
	}
	return version, nil
}

// Close closes the client and should be called when the client is no longer needed.
func (c *Client) Close() error {
	if closer, ok := c.lb.(LoadBalancerCloser); ok {
		return closer.Close()
	}
	return nil
}

func (c *Client) doGetRequest(ctx context.Context, path string, values url.Values) (*http.Response, error) {
	return c.doRequest(ctx, http.MethodGet, path, "", values, nil)
}

func (c *Client) doJSONPostRequest(ctx context.Context, path string, values url.Values, body io.Reader) (*http.Response, error) {
	return c.doRequest(ctx, http.MethodPost, path, "application/json", values, body)
}

func (c *Client) doOctetStreamPostRequest(ctx context.Context, path string, values url.Values, body io.Reader) (*http.Response, error) {
	return c.doRequest(ctx, http.MethodPost, path, "application/octet-stream", values, body)
}

func (c *Client) doPlainPostRequest(ctx context.Context, path string, values url.Values, body io.Reader) (*http.Response, error) {
	return c.doRequest(ctx, http.MethodPost, path, "text/plain", values, body)
}

// doRequest builds and executes an HTTP request, returning the response.
func (c *Client) doRequest(ctx context.Context, method, path string, contentType string, values url.Values, body io.Reader) (*http.Response, error) {
	if ctx == nil {
		return nil, errors.New("nil context")
	}
	marker, retryable := c.lb.(badHostMarker)
	// A lost response can mean a write already committed. Only replay reads.
	// The unified /db/request endpoint can contain writes.
	retryable = retryable && (method == http.MethodGet || path == queryPath)

	// If the balancer can replace a failing host we may need to retry, which
	// means the body must be replayable. Otherwise stream it through directly
	// so callers like Load/Boot don't have to fit the whole upload in memory.
	var bodyBytes []byte
	if retryable && body != nil {
		var err error
		bodyBytes, err = io.ReadAll(body)
		if err != nil {
			return nil, err
		}
		body = nil
	}

	var lastErr error
	var failed map[string]bool
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		baseURL, err := c.lb.Next()
		if err != nil {
			if lastErr != nil {
				return nil, fmt.Errorf("%w: %w", err, lastErr)
			}
			return nil, err
		}
		// A health check can restore a failed host while this request is
		// still retrying. Stop if the balancer starts repeating hosts.
		if failed != nil && failed[baseURL.String()] {
			return nil, fmt.Errorf("%w: %w", ErrNoHostsAvailable, lastErr)
		}
		fullURL := baseURL.JoinPath(path)
		currValues := fullURL.Query()
		maps.Copy(currValues, values)
		fullURL.RawQuery = currValues.Encode()

		var reqBody io.Reader
		if bodyBytes != nil {
			reqBody = bytes.NewReader(bodyBytes)
		} else if body != nil {
			reqBody = body
		}
		req, err := http.NewRequestWithContext(ctx, method, fullURL.String(), reqBody)
		if err != nil {
			return nil, err
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		c.applyBasicAuth(req)

		resp, err := c.httpClient.Do(req)
		if err == nil {
			return resp, nil
		}

		// A caller cancellation says nothing about the health of the host.
		// A per-attempt transport timeout can still allow failover.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		lastErr = err
		if !retryable {
			return nil, err
		}
		if failed == nil {
			failed = make(map[string]bool)
		}
		failed[baseURL.String()] = true
		marker.MarkBad(baseURL)
	}
}

func (c *Client) applyBasicAuth(req *http.Request) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.basicAuthUser != "" || c.basicAuthPass != "" {
		req.SetBasicAuth(c.basicAuthUser, c.basicAuthPass)
	}
}

func validSQLiteData(b []byte) bool {
	return len(b) >= 13 && string(b[0:13]) == "SQLite format"
}
