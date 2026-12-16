package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func Test_NewClient(t *testing.T) {
	client, err := NewClient("http://localhost:4001", nil)
	if err != nil {
		t.Fatalf("Expected nil error, got %v", err)
	}
	if client == nil {
		t.Error("Expected client to be non-nil")
	}
	if err := client.Close(); err != nil {
		t.Errorf("Expected nil error, got %v", err)
	}
}

func Test_BasicAuth(t *testing.T) {
	username := "user"
	password := "pass"

	authExp := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			t.Fatalf("Unexpected path: %s", r.URL.Path)
		}

		user, pass, ok := r.BasicAuth()
		if !authExp {
			if ok {
				t.Fatalf("basic auth should not be set")
			}
			return
		}

		if !ok {
			t.Fatalf("Expected BasicAuth to be set")
		}
		if exp, got := username, user; exp != got {
			t.Fatalf("Expected user to be '%s', got %s", exp, got)
		}
		if exp, got := password, pass; exp != got {
			t.Fatalf("Expected pass to be '%s', got %s", exp, got)
		}

		w.WriteHeader(http.StatusOK)
		w.Write([]byte("{}"))
	}))

	client, err := NewClient(ts.URL, nil)
	if err != nil {
		t.Fatalf("Expected nil error, got %v", err)
	}
	defer client.Close()
	if _, err := client.Status(context.Background()); err != nil {
		t.Fatalf("Expected nil error, got %v", err)
	}

	client.SetBasicAuth(username, password)
	authExp = true
	if _, err := client.Status(context.Background()); err != nil {
		t.Fatalf("Expected nil error, got %v", err)
	}

	client.SetBasicAuth("", "")
	authExp = false
	if _, err := client.Status(context.Background()); err != nil {
		t.Fatalf("Expected nil error, got %v", err)
	}

	if err := client.Close(); err != nil {
		t.Fatalf("Expected nil error, got %v", err)
	}
}

func Test_Execute(t *testing.T) {
	for _, tt := range []struct {
		name         string
		statements   SQLStatements
		opts         *ExecuteOptions
		expURLValues url.Values
		respBody     string
	}{
		{
			name:       "single CREATE TABLE statement",
			statements: NewSQLStatementsFromStrings([]string{"CREATE TABLE foo (id INTEGER PRIMARY KEY, name TEXT)"}),
			opts:       nil,
			respBody:   `{"results": [{"last_insert_id": 123, "rows_affected": 456}]}`,
		},
		{
			name:         "single CREATE TABLE statement with options",
			statements:   NewSQLStatementsFromStrings([]string{"CREATE TABLE foo (id INTEGER PRIMARY KEY, name TEXT)"}),
			opts:         &ExecuteOptions{Transaction: true, Timeout: mustParseDuration("1s")},
			respBody:     `{"results": [{"last_insert_id": 123, "rows_affected": 456}]}`,
			expURLValues: url.Values{"transaction": []string{"true"}, "timeout": []string{"1s"}},
		},
		{
			name:       "two CREATE TABLE statements",
			statements: NewSQLStatementsFromStrings([]string{"CREATE TABLE foo (id INTEGER PRIMARY KEY, name TEXT)", "CREATE TABLE bar (id INTEGER PRIMARY KEY, name TEXT)"}),
			opts:       nil,
			respBody:   `{"results": [{"last_insert_id": 123, "rows_affected": 456}, {"last_insert_id": 789, "rows_affected": 101112}]}`,
		},
		{
			name:         "single INSERT statement with positional arguments",
			statements:   SQLStatements{&SQLStatement{SQL: "INSERT INTO foo VALUES(?, ?)", PositionalParams: []any{"name", json.Number("123")}}},
			opts:         nil,
			respBody:     `{"results": [{"last_insert_id": 123, "rows_affected": 456}]}`,
			expURLValues: nil,
		},
		{
			name:         "single INSERT statement with named arguments",
			statements:   SQLStatements{&SQLStatement{SQL: "INSERT INTO foo VALUES(:name, :age)", NamedParams: map[string]any{"name": "name", "age": json.Number("123")}}},
			opts:         nil,
			respBody:     `{"results": [{"last_insert_id": 123, "rows_affected": 456}]}`,
			expURLValues: nil,
		},
		{
			name:         "single INSERT statement with raft_index enabled",
			statements:   SQLStatements{&SQLStatement{SQL: "INSERT INTO foo VALUES(?, ?)", PositionalParams: []any{"name", json.Number("123")}}},
			opts:         &ExecuteOptions{RaftIndex: true},
			respBody:     `{"results": [{"last_insert_id": 123, "rows_affected": 456}], "raft_index": 6}`,
			expURLValues: url.Values{"raft_index": []string{"true"}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/db/execute" {
					t.Fatalf("Unexpected path: %s", r.URL.Path)
				}
				if r.Method != http.MethodPost {
					t.Fatalf("Expected POST, got %s", r.Method)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatalf("Unexpected error reading body: %v", err)
				}
				defer r.Body.Close()

				var gotStmts SQLStatements
				if err := json.Unmarshal(body, &gotStmts); err != nil {
					t.Fatalf("Unexpected error unmarshalling body: %v", err)
				}
				if !reflect.DeepEqual(tt.statements, gotStmts) {
					t.Fatalf("Expected '%v' in request body, got '%v'", tt.statements, gotStmts)
				}

				if tt.expURLValues != nil {
					values, err := url.ParseQuery(r.URL.RawQuery)
					if err != nil {
						t.Fatalf("Unexpected error parsing query string: %s", r.URL.RawQuery)
					}
					if !reflect.DeepEqual(tt.expURLValues, values) {
						t.Fatalf("Expected %v, got %v", tt.expURLValues, r.URL.Query())
					}
				}

				w.WriteHeader(http.StatusOK)
				w.Write([]byte(tt.respBody))
			}))
			defer ts.Close()

			client, err := NewClient(ts.URL, nil)
			if err != nil {
				t.Fatalf("Expected nil error, got %v", err)
			}
			defer client.Close()
			gotER, err := client.Execute(context.Background(), tt.statements, tt.opts)
			if err != nil {
				t.Fatalf("Expected nil error, got %v", err)
			}
			expER := mustUnmarshalExecuteResponse(tt.respBody)

			if !reflect.DeepEqual(expER, *gotER) {
				t.Fatalf("Expected %+v, got %+v", expER, gotER)
			}
		})
	}
}

func Test_Query(t *testing.T) {
	tests := []struct {
		name         string
		statements   SQLStatements
		opts         QueryOptions
		expURLValues url.Values
		respBody     string
	}{
		{
			name:         "simple SELECT query",
			statements:   NewSQLStatementsFromStrings([]string{"SELECT * FROM foo"}),
			opts:         QueryOptions{},
			expURLValues: nil,
			respBody:     `{"results": [{"columns": ["id", "name"], "values": [[1, "Alice"], [2, "Bob"]]}], "time": 0.456}`,
		},
		{
			name:       "SELECT query with options",
			statements: NewSQLStatementsFromStrings([]string{"SELECT name FROM bar"}),
			opts: QueryOptions{
				Pretty:  true,
				Timeout: mustParseDuration("2s"),
			},
			expURLValues: url.Values{
				"pretty":  []string{"true"},
				"timeout": []string{"2s"},
			},
			respBody: `{"results": [{"columns": ["name"], "values": [["Charlie"]]}], "time": 0.789}`,
		},
		{
			name:         "multiple SELECT queries",
			statements:   NewSQLStatementsFromStrings([]string{"SELECT 1", "SELECT 2"}),
			opts:         QueryOptions{},
			expURLValues: nil,
			respBody:     `{"results": [{"columns": ["?column?"], "values": [[1]]}, {"columns": ["?column?"], "values": [[2]]}], "time": 1.234}`,
		},
		{
			name:       "SELECT query with raft_index enabled",
			statements: NewSQLStatementsFromStrings([]string{"SELECT * FROM foo"}),
			opts: QueryOptions{
				RaftIndex: true,
			},
			expURLValues: url.Values{
				"raft_index": []string{"true"},
			},
			respBody: `{"results": [{"columns": ["id", "name"], "values": [[1, "Alice"]]}], "raft_index": 10}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/db/query" {
					t.Fatalf("Unexpected path: %s", r.URL.Path)
				}
				if r.Method != http.MethodPost {
					t.Fatalf("Expected POST, got %s", r.Method)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatalf("Unexpected error reading body: %v", err)
				}
				defer r.Body.Close()

				var gotStmts SQLStatements
				if err := json.Unmarshal(body, &gotStmts); err != nil {
					t.Fatalf("Unexpected error unmarshalling body: %v", err)
				}
				if !reflect.DeepEqual(tt.statements, gotStmts) {
					t.Fatalf("Expected statements %+v, got %+v", tt.statements, gotStmts)
				}

				if tt.expURLValues != nil {
					values, err := url.ParseQuery(r.URL.RawQuery)
					if err != nil {
						t.Fatalf("Unexpected error parsing query string: %s", r.URL.RawQuery)
					}
					if !reflect.DeepEqual(tt.expURLValues, values) {
						t.Fatalf("Expected URL values %v, got %v", tt.expURLValues, values)
					}
				}

				w.WriteHeader(http.StatusOK)
				w.Write([]byte(tt.respBody))
			}))
			defer ts.Close()

			client, err := NewClient(ts.URL, nil)
			if err != nil {
				t.Fatalf("Expected nil error, got %v", err)
			}
			defer client.Close()
			gotQR, err := client.Query(context.Background(), tt.statements, &tt.opts)
			if err != nil {
				t.Fatalf("Expected nil error, got %v", err)
			}
			expQR := mustUnmarshalQueryResponse(tt.respBody)

			if !reflect.DeepEqual(expQR, *gotQR) {
				t.Fatalf("Expected %+v, got %+v", expQR, gotQR)
			}
		})
	}
}

func Test_QueryAssoc(t *testing.T) {
	tests := []struct {
		name         string
		statements   SQLStatements
		opts         QueryOptions
		expURLValues url.Values
		respBody     string
	}{
		{
			name:         "simple SELECT query",
			statements:   NewSQLStatementsFromStrings([]string{"SELECT * FROM foo"}),
			opts:         QueryOptions{},
			expURLValues: nil,
			respBody:     `{"results":[{"types":{"id":"integer","name":"text"},"rows":[{"id":1,"name":"fiona"}],"time":0.1}],"time":0.2}`,
		},
		{
			name:       "SELECT query with options",
			statements: NewSQLStatementsFromStrings([]string{"SELECT name FROM bar"}),
			opts: QueryOptions{
				Pretty:  true,
				Timeout: mustParseDuration("2s"),
			},
			expURLValues: url.Values{
				"pretty":      []string{"true"},
				"timeout":     []string{"2s"},
				"associative": []string{"true"},
			},
			respBody: `{"results":[{"types":{"id":"integer","name":"text"},"rows":[{"id":1,"name":"fiona"}],"time":0.1}],"time":0.2}`,
		},
		{
			name:         "multiple SELECT queries",
			statements:   NewSQLStatementsFromStrings([]string{"SELECT 1", "SELECT 2"}),
			opts:         QueryOptions{},
			expURLValues: nil,
			respBody:     `{"results":[{"types":{"id":"integer","name":"text"},"rows":[{"id":1,"name":"fiona"}],"time":0.1}],"time":0.2}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/db/query" {
					t.Fatalf("Unexpected path: %s", r.URL.Path)
				}
				if r.Method != http.MethodPost {
					t.Fatalf("Expected POST, got %s", r.Method)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatalf("Unexpected error reading body: %v", err)
				}
				defer r.Body.Close()

				var gotStmts SQLStatements
				if err := json.Unmarshal(body, &gotStmts); err != nil {
					t.Fatalf("Unexpected error unmarshalling body: %v", err)
				}
				if !reflect.DeepEqual(tt.statements, gotStmts) {
					t.Fatalf("Expected statements %+v, got %+v", tt.statements, gotStmts)
				}

				if tt.expURLValues != nil {
					values, err := url.ParseQuery(r.URL.RawQuery)
					if err != nil {
						t.Fatalf("Unexpected error parsing query string: %s", r.URL.RawQuery)
					}
					if !reflect.DeepEqual(tt.expURLValues, values) {
						t.Fatalf("Expected URL values %v, got %v", tt.expURLValues, values)
					}
				}

				w.WriteHeader(http.StatusOK)
				w.Write([]byte(tt.respBody))
			}))
			defer ts.Close()

			client, err := NewClient(ts.URL, nil)
			if err != nil {
				t.Fatalf("Expected nil error, got %v", err)
			}
			defer client.Close()
			tt.opts.Associative = true
			gotQR, err := client.Query(context.Background(), tt.statements, &tt.opts)
			if err != nil {
				t.Fatalf("Expected nil error, got %v", err)
			}
			expQR := mustUnmarshalQueryResponse(tt.respBody)

			if !reflect.DeepEqual(expQR, *gotQR) {
				t.Fatalf("Expected %+v, got %+v", expQR, gotQR)
			}
		})
	}
}

func Test_Request(t *testing.T) {
	statements := SQLStatements{
		{
			SQL:              "INSERT INTO foo(name) VALUES(?)",
			PositionalParams: []interface{}{"alice"},
		},
		{
			SQL:         "SELECT * FROM foo WHERE name=:name",
			NamedParams: map[string]interface{}{"name": "bob"},
		},
	}

	opts := RequestOptions{
		Transaction: true,
		Pretty:      true,
	}

	responseJSON := `{
		"results": [
			{
				"last_insert_id": 1,
				"rows_affected": 1,
				"time": 0.001
			},
			{
				"columns": ["id","name"],
				"types": ["integer","text"],
				"values": [[1,"alice"]],
				"time": 0.002
			}
		],
		"time": 0.003
	}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/db/request" {
			t.Errorf("expected path /db/request, got %s", r.URL.Path)
		}

		q := r.URL.Query()
		if _, ok := q["transaction"]; !ok {
			t.Error("expected ?transaction=... to be present, but not found")
		}
		if _, ok := q["pretty"]; !ok {
			t.Error("expected ?pretty=... to be present, but not found")
		}

		if r.Method != http.MethodPost {
			t.Errorf("expected POST method, got %s", r.Method)
		}

		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("failed reading body: %v", err)
		}

		var gotStmts SQLStatements
		if err := json.Unmarshal(bodyBytes, &gotStmts); err != nil {
			t.Fatalf("failed to unmarshal posted JSON: %v", err)
		}

		if !reflect.DeepEqual(statements, gotStmts) {
			t.Errorf("unexpected statements: expected: %v, got %v", statements, gotStmts)
		}

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(responseJSON))
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error from NewClient: %v", err)
	}
	resp, err := cl.Request(context.Background(), statements, &opts)
	if err != nil {
		t.Fatalf("unexpected error from Request: %v", err)
	}

	results, ok := resp.Results.([]RequestResult)
	if !ok {
		t.Fatalf("unexpected type for Results: %T", resp.Results)
	}
	if len(results) != 2 {
		t.Errorf("expected 2 results, got %d", len(results))
	}
	if resp.Time != 0.003 {
		t.Errorf("expected Time=0.003, got %f", resp.Time)
	}

	first := results[0]
	if first.LastInsertID == nil || *first.LastInsertID != 1 {
		t.Errorf("expected last_insert_id=1, got %v", first.LastInsertID)
	}
	if first.RowsAffected == nil || *first.RowsAffected != 1 {
		t.Errorf("expected rows_affected=1, got %v", first.RowsAffected)
	}
	if first.Time != 0.001 {
		t.Errorf("expected time=0.001, got %f", first.Time)
	}

	second := results[1]
	if len(second.Columns) != 2 || second.Columns[0] != "id" || second.Columns[1] != "name" {
		t.Errorf("expected columns=[\"id\",\"name\"], got %v", second.Columns)
	}
	if len(second.Values) != 1 || len(second.Values[0]) != 2 {
		t.Errorf("unexpected values: %v", second.Values)
	}
	if second.Time != 0.002 {
		t.Errorf("expected time=0.002, got %f", second.Time)
	}
}

func Test_RequestAssoc(t *testing.T) {
	statements := SQLStatements{
		{
			SQL:              "INSERT INTO foo(name) VALUES(?)",
			PositionalParams: []interface{}{"alice"},
		},
		{
			SQL:         "SELECT * FROM foo WHERE name=:name",
			NamedParams: map[string]interface{}{"name": "bob"},
		},
	}

	opts := RequestOptions{
		Transaction: true,
		Pretty:      true,
	}

	responseJSON := `{
		"results": [
			{
				"last_insert_id": 1,
				"rows_affected": 1,
				"time": 0.001
			},
			{
				"types": {"id": "integer", "name": "text"},
				"rows": [
					{ "id": 1, "name": "alice"}
				],
				"time": 0.002
			}
		],
		"time": 0.003
	}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/db/request" {
			t.Errorf("expected path /db/request, got %s", r.URL.Path)
		}

		q := r.URL.Query()
		if _, ok := q["transaction"]; !ok {
			t.Error("expected ?transaction=... to be present, but not found")
		}
		if _, ok := q["pretty"]; !ok {
			t.Error("expected ?pretty=... to be present, but not found")
		}

		if r.Method != http.MethodPost {
			t.Errorf("expected POST method, got %s", r.Method)
		}

		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("failed reading body: %v", err)
		}

		var gotStmts SQLStatements
		if err := json.Unmarshal(bodyBytes, &gotStmts); err != nil {
			t.Fatalf("failed to unmarshal posted JSON: %v", err)
		}

		if !reflect.DeepEqual(statements, gotStmts) {
			t.Errorf("unexpected statements: expected: %v, got %v", statements, gotStmts)
		}

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(responseJSON))
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error from NewClient: %v", err)
	}
	resp, err := cl.Request(context.Background(), statements, &opts)
	if err != nil {
		t.Fatalf("unexpected error from Request: %v", err)
	}

	results, ok := resp.Results.([]RequestResultAssoc)
	if !ok {
		t.Fatalf("unexpected type for Results: %T", resp.Results)
	}
	if len(results) != 2 {
		t.Errorf("expected 2 results, got %d", len(results))
	}
	if resp.Time != 0.003 {
		t.Errorf("expected Time=0.003, got %f", resp.Time)
	}

	first := results[0]
	if first.LastInsertID == nil || *first.LastInsertID != 1 {
		t.Errorf("expected last_insert_id=1, got %v", first.LastInsertID)
	}
	if first.RowsAffected == nil || *first.RowsAffected != 1 {
		t.Errorf("expected rows_affected=1, got %v", first.RowsAffected)
	}
	if first.Time != 0.001 {
		t.Errorf("expected time=0.001, got %f", first.Time)
	}

	second := results[1]
	if !reflect.DeepEqual(second.Types, map[string]string{"id": "integer", "name": "text"}) {
		t.Errorf("expected types={\"id\":\"integer\",\"name\":\"text\"}, got %v", second.Types)
	}
	if !reflect.DeepEqual(second.Rows, []map[string]any{{"id": json.Number("1"), "name": "alice"}}) {
		t.Errorf("unexpected rows: %v", second.Rows)
	}
	if second.Time != 0.002 {
		t.Errorf("expected time=0.002, got %f", second.Time)
	}
}

func Test_RaftIndex(t *testing.T) {
	t.Run("ExecuteWithRaftIndex", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/db/execute" {
				t.Fatalf("Unexpected path: %s", r.URL.Path)
			}
			q := r.URL.Query()
			if _, ok := q["raft_index"]; !ok {
				t.Fatalf("expected ?raft_index=... to be present, but not found")
			}
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"results": [{"last_insert_id": 123, "rows_affected": 1}], "raft_index": 6}`))
		}))
		defer ts.Close()

		client, err := NewClient(ts.URL, nil)
		if err != nil {
			t.Fatalf("Expected nil error, got %v", err)
		}
		defer client.Close()

		statements := NewSQLStatementsFromStrings([]string{"INSERT INTO foo VALUES(?, ?)"})
		opts := &ExecuteOptions{RaftIndex: true}

		resp, err := client.Execute(context.Background(), statements, opts)
		if err != nil {
			t.Fatalf("Expected nil error, got %v", err)
		}
		if resp.RaftIndex != 6 {
			t.Errorf("Expected RaftIndex=6, got %d", resp.RaftIndex)
		}
	})

	t.Run("QueryWithRaftIndex", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/db/query" {
				t.Fatalf("Unexpected path: %s", r.URL.Path)
			}
			q := r.URL.Query()
			if _, ok := q["raft_index"]; !ok {
				t.Fatalf("expected ?raft_index=... to be present, but not found")
			}
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"results": [{"columns": ["id", "name"], "values": [[1, "Alice"]]}], "raft_index": 10}`))
		}))
		defer ts.Close()

		client, err := NewClient(ts.URL, nil)
		if err != nil {
			t.Fatalf("Expected nil error, got %v", err)
		}
		defer client.Close()

		statements := NewSQLStatementsFromStrings([]string{"SELECT * FROM foo"})
		opts := &QueryOptions{RaftIndex: true}

		resp, err := client.Query(context.Background(), statements, opts)
		if err != nil {
			t.Fatalf("Expected nil error, got %v", err)
		}
		if resp.RaftIndex != 10 {
			t.Fatalf("Expected RaftIndex=10, got %d", resp.RaftIndex)
		}
	})

	t.Run("RequestWithRaftIndex", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/db/request" {
				t.Fatalf("Unexpected path: %s", r.URL.Path)
			}
			q := r.URL.Query()
			if _, ok := q["raft_index"]; !ok {
				t.Fatalf("expected ?raft_index=... to be present, but not found")
			}
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"results": [{"last_insert_id": 1, "rows_affected": 1}], "raft_index": 15}`))
		}))
		defer ts.Close()

		client, err := NewClient(ts.URL, nil)
		if err != nil {
			t.Fatalf("Expected nil error, got %v", err)
		}
		defer client.Close()

		statements := NewSQLStatementsFromStrings([]string{"INSERT INTO foo VALUES(?, ?)"})
		opts := &RequestOptions{
			RaftIndex: true,
		}

		resp, err := client.Request(context.Background(), statements, opts)
		if err != nil {
			t.Fatalf("Expected nil error, got %v", err)
		}
		if resp.RaftIndex != 15 {
			t.Errorf("Expected RaftIndex=15, got %d", resp.RaftIndex)
		}
	})
}

func Test_PromoteErrors(t *testing.T) {
	topLevelErr := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if topLevelErr {
			w.Write([]byte(`{"error": "top level error"}`))
			return
		}
		w.Write([]byte(`{"results": [{"error_v2": {"message": "some error", "sqlite": {"code": 19, "extended_code": 2067}}}]}`))
	}))
	defer ts.Close()

	client, err := NewClient(ts.URL, nil)
	if err != nil {
		t.Fatalf("Expected nil error, got %v", err)
	}
	defer client.Close()

	_, err = client.Execute(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("Expected nil error, got %v", err)
	}
	_, err = client.Query(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("Expected nil error, got %v", err)
	}
	_, err = client.Request(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("Expected nil error, got %v", err)
	}

	// checkErr verifies that err is a promoted error of the expected form.
	checkErr := func(err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("Expected non-nil error after promoting errors, got nil")
		}
		var stmtErr *StatementError
		if topLevelErr {
			if err.Error() != "top level error" {
				t.Fatalf("Expected top level error, got %v", err)
			}
			if errors.As(err, &stmtErr) {
				t.Fatalf("Expected top level error not to be a StatementError, got %v", stmtErr)
			}
			return
		}
		if err.Error() != "statement 0: some error" {
			t.Fatalf("Expected statement error, got %v", err)
		}
		if !errors.As(err, &stmtErr) {
			t.Fatalf("Expected error to wrap a StatementError, got %T", err)
		}
		if stmtErr.SQLite == nil || stmtErr.SQLite.Code != 19 || stmtErr.SQLite.ExtendedCode != 2067 {
			t.Fatalf("Unexpected SQLite error codes: %+v", stmtErr.SQLite)
		}
	}

	testFn := func() {
		_, err = client.Execute(context.Background(), nil, nil)
		checkErr(err)
		_, err = client.Query(context.Background(), nil, nil)
		checkErr(err)
		_, err = client.Request(context.Background(), nil, nil)
		checkErr(err)
	}

	client.PromoteErrors(true)
	testFn()

	topLevelErr = true
	testFn()
}

// errResponse is implemented by every response type that can report an error.
type errResponse interface {
	Err() error
}

func Test_ResponseErr(t *testing.T) {
	tests := []struct {
		name string
		body string

		// want is the expected error text, empty if no error is expected.
		want string

		// statement is true if the error is expected to wrap a *StatementError.
		statement bool

		// sqlite is the expected SQLite error codes, if any.
		sqlite *SQLiteError
	}{
		{
			name: "no results",
			body: `{}`,
		},
		{
			name: "no error",
			body: `{"results":[{"last_insert_id":1,"rows_affected":1}]}`,
		},
		{
			name: "top level error",
			body: `{"error":"not leader"}`,
			want: "not leader",
		},
		{
			name:      "legacy statement error",
			body:      `{"results":[{"error":"no such table: foo"}]}`,
			want:      "statement 0: no such table: foo",
			statement: true,
		},
		{
			name:      "legacy second statement error",
			body:      `{"results":[{"last_insert_id":1,"rows_affected":1},{"error":"no such table: foo"}]}`,
			want:      "statement 1: no such table: foo",
			statement: true,
		},
		{
			name:      "both error forms",
			body:      `{"results":[{"error":"no such table: foo","error_v2":{"message":"no such table: foo","sqlite":{"code":1,"extended_code":1}}}]}`,
			want:      "statement 0: no such table: foo",
			statement: true,
			sqlite:    &SQLiteError{Code: 1, ExtendedCode: 1},
		},
		{
			name:      "structured statement error",
			body:      `{"results":[{"error_v2":{"message":"unique constraint failed","sqlite":{"code":19,"extended_code":2067}}}]}`,
			want:      "statement 0: unique constraint failed",
			statement: true,
			sqlite:    &SQLiteError{Code: 19, ExtendedCode: 2067},
		},
		{
			name:      "structured statement error without sqlite",
			body:      `{"results":[{"error_v2":{"message":"query timeout"}}]}`,
			want:      "statement 0: query timeout",
			statement: true,
		},
		{
			name:      "structured second statement error",
			body:      `{"results":[{"last_insert_id":1,"rows_affected":1},{"error_v2":{"message":"no such table: foo","sqlite":{"code":1,"extended_code":1}}}]}`,
			want:      "statement 1: no such table: foo",
			statement: true,
			sqlite:    &SQLiteError{Code: 1, ExtendedCode: 1},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, resp := range []errResponse{&ExecuteResponse{}, &LoadResponse{}, &QueryResponse{}, &RequestResponse{}} {
				if err := json.Unmarshal([]byte(tt.body), resp); err != nil {
					t.Fatalf("%T: unexpected error unmarshalling body: %v", resp, err)
				}
				err := resp.Err()
				if tt.want == "" {
					if err != nil {
						t.Fatalf("%T: expected nil error, got %v", resp, err)
					}
					continue
				}
				if err == nil || err.Error() != tt.want {
					t.Fatalf("%T: expected error %q, got %v", resp, tt.want, err)
				}

				var stmtErr *StatementError
				if errors.As(err, &stmtErr) != tt.statement {
					t.Fatalf("%T: expected StatementError=%v, got %T", resp, tt.statement, err)
				}
				if stmtErr != nil && !reflect.DeepEqual(stmtErr.SQLite, tt.sqlite) {
					t.Fatalf("%T: expected SQLite codes %+v, got %+v", resp, tt.sqlite, stmtErr.SQLite)
				}
			}
		})
	}
}

func Test_ResponseErr_Associative(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{
			name: "legacy",
			body: `{"results":[{"types":{"id":"integer"},"rows":[{"id":1}]},{"error":"no such table: foo"}]}`,
		},
		{
			name: "structured",
			body: `{"results":[{"types":{"id":"integer"},"rows":[{"id":1}]},{"error_v2":{"message":"no such table: foo","sqlite":{"code":1,"extended_code":1}}}]}`,
		},
	}
	want := "statement 1: no such table: foo"

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, resp := range []errResponse{&QueryResponse{}, &RequestResponse{}} {
				if err := json.Unmarshal([]byte(tt.body), resp); err != nil {
					t.Fatalf("%T: unexpected error unmarshalling body: %v", resp, err)
				}
				if err := resp.Err(); err == nil || err.Error() != want {
					t.Fatalf("%T: expected error %q, got %v", resp, want, err)
				}
			}
		})
	}
}

// Test_ResultError_Decoding checks that the Error field on each result type is
// populated from whichever error form the server sent, and that numeric values
// alongside it are still decoded as json.Number.
func Test_ResultError_Decoding(t *testing.T) {
	body := `{"results":[{"columns":["id"],"types":["integer"],"values":[[1]]},{"error":"legacy"},{"error_v2":{"message":"structured","sqlite":{"code":1,"extended_code":1}}}]}`

	var resp QueryResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("unexpected error unmarshalling body: %v", err)
	}
	results := resp.GetQueryResults()
	if len(results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(results))
	}
	if results[0].Error != nil {
		t.Fatalf("expected no error on first result, got %v", results[0].Error)
	}
	if _, ok := results[0].Values[0][0].(json.Number); !ok {
		t.Fatalf("expected json.Number, got %T", results[0].Values[0][0])
	}
	if results[1].Error == nil || results[1].Error.Message != "legacy" || results[1].Error.SQLite != nil {
		t.Fatalf("unexpected error on second result: %+v", results[1].Error)
	}
	if results[2].Error == nil || results[2].Error.Message != "structured" || results[2].Error.SQLite == nil {
		t.Fatalf("unexpected error on third result: %+v", results[2].Error)
	}
}

func Test_Load_SQL(t *testing.T) {
	expectedData := []byte(`CREATE TABLE foo (id INTEGER NOT NULL PRIMARY KEY, name TEXT)`)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("expected POST method, got %s", r.Method)
		}
		if r.URL.Path != "/db/load" {
			t.Fatalf("expected path /db/load, got %s", r.URL.Path)
		}
		ct, ok := r.Header["Content-Type"]
		if !ok {
			t.Fatal("no Content-Type header")
		}
		if ct[0] != "text/plain" {
			t.Fatalf("wrong Content-Type header: %s", ct)
		}

		postedData, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("failed reading request body: %v", err)
		}

		if !bytes.Equal(postedData, expectedData) {
			t.Fatalf("posted data does not match.\nwant: %q\ngot:  %q", expectedData, postedData)
		}

		io.WriteString(w, `{"results":[{"rows_affected":0}],"time":0.25}`)
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error from NewClient: %v", err)
	}
	dataReader := bytes.NewReader(expectedData)
	resp, err := cl.Load(context.Background(), dataReader, nil)
	if err != nil {
		t.Fatalf("unexpected error calling Load: %v", err)
	}
	if resp == nil || resp.Err() != nil || resp.Time != 0.25 || len(resp.Results) != 1 {
		t.Fatalf("unexpected SQL load response: %+v", resp)
	}
}

func Test_Load_Binary(t *testing.T) {
	expectedData, err := os.ReadFile("testdata/simple.db")
	if err != nil {
		t.Fatalf("failed to read test data: %s", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("expected POST method, got %s", r.Method)
		}
		if r.URL.Path != "/db/load" {
			t.Fatalf("expected path /db/load, got %s", r.URL.Path)
		}
		ct, ok := r.Header["Content-Type"]
		if !ok {
			t.Fatal("no Content-Type header")
		}
		if ct[0] != "application/octet-stream" {
			t.Fatalf("wrong Content-Type header: %s", ct)
		}

		postedData, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("failed reading request body: %v", err)
		}

		if !bytes.Equal(postedData, expectedData) {
			t.Fatalf("posted data does not match.\nwant: %q\ngot:  %q", expectedData, postedData)
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error from NewClient: %v", err)
	}
	dataReader := bytes.NewReader(expectedData)
	resp, err := cl.Load(context.Background(), dataReader, nil)
	if err != nil {
		t.Fatalf("unexpected error calling Load: %v", err)
	}
	if resp == nil || resp.Err() != nil || len(resp.Results) != 0 {
		t.Fatalf("unexpected binary load response: %+v", resp)
	}
}

func Test_Boot(t *testing.T) {
	expectedData := []byte("some raw SQLite bytes")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST method, got %s", r.Method)
		}
		if r.URL.Path != "/boot" {
			t.Errorf("expected path /boot, got %s", r.URL.Path)
		}

		postedData, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("failed reading request body: %v", err)
		}

		if !bytes.Equal(postedData, expectedData) {
			t.Errorf("posted data does not match.\nwant: %q\ngot:  %q", expectedData, postedData)
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error from NewClient: %v", err)
	}
	dataReader := bytes.NewReader(expectedData)
	err = cl.Boot(context.Background(), dataReader)
	if err != nil {
		t.Fatalf("unexpected error calling Boot: %v", err)
	}
}

func Test_Backup(t *testing.T) {
	expectedData := []byte("some random bytes")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/db/backup" {
			t.Errorf("expected path /db/backup, got %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(expectedData); err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error from NewClient: %v", err)
	}
	rc, err := cl.Backup(context.Background(), nil)
	if err != nil {
		t.Fatalf("unexpected error calling Backup: %v", err)
	}
	defer rc.Close()

	actualData, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("unexpected error reading backup data: %v", err)
	}

	if string(actualData) != string(expectedData) {
		t.Errorf("mismatched backup data.\nwant: %q\ngot:  %q", expectedData, actualData)
	}
}

func Test_Status(t *testing.T) {
	expectedData := []byte(`{"foo":"bar"}`)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			t.Errorf("expected path /status, got %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(expectedData); err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error from NewClient: %v", err)
	}
	rawMsg, err := cl.Status(context.Background())
	if err != nil {
		t.Fatalf("unexpected error calling Status: %v", err)
	}

	if string(rawMsg) != string(expectedData) {
		t.Errorf("mismatched Status data.\nwant: %q\ngot:  %q", expectedData, rawMsg)
	}
}

func Test_Expvar(t *testing.T) {
	expectedData := []byte(`{"expvar_key":"expvar_value"}`)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/debug/vars" {
			t.Errorf("expected path /expvar, got %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(expectedData); err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error from NewClient: %v", err)
	}
	rawMsg, err := cl.Expvar(context.Background())
	if err != nil {
		t.Fatalf("unexpected error calling Expvar: %v", err)
	}

	if string(rawMsg) != string(expectedData) {
		t.Errorf("mismatched Expvar data.\nwant: %q\ngot:  %q", expectedData, rawMsg)
	}
}

func Test_Nodes(t *testing.T) {
	expectedData := []byte(`[{"api_addr":"localhost:4001","reachable":true}]`)
	expectedRawQuery := "nonvoters=true"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/nodes" {
			t.Errorf("expected path /nodes, got %s", r.URL.Path)
		}
		if r.URL.RawQuery != expectedRawQuery {
			t.Errorf("expected query %s, got %s", expectedRawQuery, r.URL.RawQuery)
		}
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(expectedData); err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error from NewClient: %v", err)
	}
	rawMsg, err := cl.Nodes(context.Background(), &NodeOptions{NonVoters: true})
	if err != nil {
		t.Fatalf("unexpected error calling Nodes: %v", err)
	}

	if string(rawMsg) != string(expectedData) {
		t.Errorf("mismatched Nodes data.\nwant: %q\ngot:  %q", expectedData, rawMsg)
	}
}

func Test_RemoveNode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/remove" {
			t.Errorf("expected path /remove, got %s", r.URL.Path)
		}
		if r.Method != http.MethodDelete {
			t.Errorf("expected DELETE method, got %s", r.Method)
		}
		w.WriteHeader(http.StatusOK)
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("failed reading request body: %v", err)
		}
		if string(b) != `{"id":"id1"}` {
			t.Errorf("unexpected request body: %q", b)
		}
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error from NewClient: %v", err)
	}
	if err := cl.RemoveNode(context.Background(), "id1"); err != nil {
		t.Fatalf("unexpected error calling RemoveNode: %v", err)
	}
}

func Test_Version(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("X-RQLITE-VERSION", "1.2.3")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error from NewClient: %v", err)
	}
	v, err := cl.Version(context.Background())
	if err != nil {
		t.Fatalf("unexpected error retrieving status: %v", err)
	}

	if exp, got := "1.2.3", v; exp != got {
		t.Fatalf("wrong version, exp: %s, got: %s", exp, got)
	}
}

func Test_Ready(t *testing.T) {
	expectedData := []byte(`[+]node ok`)
	expectedRawQuery := "sync=true"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			t.Errorf("expected path /readyz, got %s", r.URL.Path)
		}
		if r.URL.RawQuery != expectedRawQuery {
			t.Errorf("expected query %s, got %s", expectedRawQuery, r.URL.RawQuery)
		}
		if _, err := w.Write(expectedData); err != nil {
			t.Fatalf("failed to write response: %v", err)
		}
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatalf("unexpected error from NewClient: %v", err)
	}
	v, err := cl.Ready(context.Background(), &ReadyOptions{Sync: true})
	if err != nil {
		t.Fatalf("unexpected error retrieving status: %v", err)
	}
	if string(v) != string(expectedData) {
		t.Fatalf("mismatched Ready response.\nwant: %q\ngot:  %q", expectedData, v)
	}
}

func mustUnmarshalQueryResponse(s string) QueryResponse {
	var qr QueryResponse
	if err := json.Unmarshal([]byte(s), &qr); err != nil {
		panic(err)
	}
	return qr
}

func mustUnmarshalExecuteResponse(s string) ExecuteResponse {
	var er ExecuteResponse
	if err := json.Unmarshal([]byte(s), &er); err != nil {
		panic(err)
	}
	return er
}

func mustParseDuration(s string) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil {
		panic(err)
	}
	return d
}

func Test_RoundRobinClient_RoundRobins(t *testing.T) {
	var hits1, hits2 atomic.Int32

	s1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits1.Add(1)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{}`))
	}))
	defer s1.Close()

	s2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits2.Add(1)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{}`))
	}))
	defer s2.Close()

	c, err := NewRoundRobinClient([]string{s1.URL, s2.URL}, nil, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	for i := 0; i < 4; i++ {
		if _, err := c.Status(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	if hits1.Load() != 2 || hits2.Load() != 2 {
		t.Fatalf("expected 2 hits each, got %d and %d", hits1.Load(), hits2.Load())
	}
}

func Test_Client_RetriesBadHost(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	badURL := bad.URL
	bad.Close()

	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{}`))
	}))
	defer good.Close()

	lb, err := NewRoundRobinBalancer([]string{badURL, good.URL}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lb.Close()

	c, err := NewClientWithLoadBalancer(lb, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if _, err := c.Status(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(lb.Bad()) != 1 {
		t.Fatalf("expected 1 bad host, got %d", len(lb.Bad()))
	}
}

// countingReader counts how many bytes have been read so far.
type countingReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// Test_Load_StreamsBody verifies that with a non-retrying balancer the body is
// streamed (not buffered) into the request — the bytes the server sees are the
// bytes the client has read.
func Test_Load_StreamsBody(t *testing.T) {
	const total = 64 * 1024
	payload := bytes.Repeat([]byte("x"), total)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}

	cr := &countingReader{r: bytes.NewReader(payload)}
	if _, err := cl.Load(context.Background(), cr, nil); err != nil {
		t.Fatal(err)
	}
	// 13 bytes are sniffed up front; everything after that should be streamed
	// from the original reader rather than buffered ahead of time.
	if got := cr.n.Load(); got != int64(total) {
		t.Fatalf("expected reader to have produced %d bytes, got %d", total, got)
	}
}

func Test_Load_NonOKStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := cl.Load(context.Background(), bytes.NewReader([]byte("CREATE TABLE t (x int)")), nil)
	if err == nil || resp != nil {
		t.Fatalf("expected nil response and error for non-200 status, got %+v, %v", resp, err)
	}
}

func Test_Backup_NonOKStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := cl.Backup(context.Background(), nil)
	if err == nil {
		rc.Close()
		t.Fatal("expected error for non-200 status")
	}
	if rc != nil {
		t.Fatal("expected nil ReadCloser on error")
	}
}

func Test_RemoveNode_EscapesID(t *testing.T) {
	var got []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cl, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := `weird"id\with-stuff`
	if err := cl.RemoveNode(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	var parsed map[string]string
	if err := json.Unmarshal(got, &parsed); err != nil {
		t.Fatalf("body was not valid JSON: %v (body=%q)", err, got)
	}
	if parsed["id"] != id {
		t.Fatalf("id round-trip failed: want %q, got %q", id, parsed["id"])
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func Test_Client_WriteReplay(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		retry        bool
	}{
		{http.MethodPost, executePath, false},
		{http.MethodPost, requestPath, false},
		{http.MethodPost, loadPath, false},
		{http.MethodPost, bootPath, false},
		{http.MethodDelete, removePath, false},
		{http.MethodPost, queryPath, true},
	} {
		t.Run(tc.path, func(t *testing.T) {
			lost := errors.New("response lost after processing request")
			attempts := 0
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != "payload" {
					t.Errorf("body = %q, err = %v", body, err)
				}
				attempts++
				if attempts == 1 {
					return nil, lost
				}
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})
			c, err := NewRoundRobinClient([]string{"http://one", "http://two"}, nil, 0, &http.Client{Transport: transport})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			resp, err := c.doRequest(t.Context(), tc.method, tc.path, "", nil, bytes.NewBufferString("payload"))
			if resp != nil {
				resp.Body.Close()
			}
			if tc.retry {
				if err != nil || attempts != 2 {
					t.Fatalf("read attempts = %d, err = %v", attempts, err)
				}
			} else if attempts != 1 || !errors.Is(err, lost) {
				t.Fatalf("write attempts = %d, err = %v", attempts, err)
			}
		})
	}
}

func Test_Client_CancellationPreservesHosts(t *testing.T) {
	for _, mode := range []string{"before", "during", "expired"} {
		t.Run(mode, func(t *testing.T) {
			lb, err := NewRoundRobinBalancer([]string{"http://one", "http://two"}, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch mode {
			case "before":
				cancel()
			case "expired":
				expired, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer stop()
				ctx = expired
			}
			calls := 0
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				cancel()
				if err := r.Context().Err(); err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})
			c, err := NewClientWithLoadBalancer(lb, &http.Client{Transport: transport})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_, err = c.Status(ctx)
			if !errors.Is(err, ctx.Err()) || len(lb.Bad()) != 0 {
				t.Errorf("err = %v, bad hosts = %v", err, lb.Bad())
			}
			want := 0
			if mode == "during" {
				want = 1
			}
			if calls != want {
				t.Errorf("attempts = %d, want %d", calls, want)
			}
			if _, err := c.Status(t.Context()); err != nil {
				t.Fatalf("next call: %v", err)
			}
		})
	}
}

func Test_Client_TransportTimeoutCanFailOver(t *testing.T) {
	attempts := 0
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		return nil, context.DeadlineExceeded
	})
	c, err := NewRoundRobinClient([]string{"http://one", "http://two"}, nil, 0, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.Status(t.Context())
	if attempts != 2 || !errors.Is(err, ErrNoHostsAvailable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("attempts = %d, err = %v, timeout in chain = %v", attempts, err, errors.Is(err, context.DeadlineExceeded))
	}
}

func Test_Load_ResponseErrors(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"request", `{"error":"not leader"}`, "not leader"},
		{"legacy", `{"results":[{"error":"no such table"}]}`, "statement 0: no such table"},
		{"structured", `{"results":[{"rows_affected":1},{"error_v2":{"message":"constraint failed","sqlite":{"code":19}}}]}`, "statement 1: constraint failed"},
		{"success", `{"results":[{"rows_affected":1}]}`, ""},
		{"empty", "", ""},
		{"malformed", `{"results":[`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			c, err := NewClient(server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			for _, promote := range []bool{false, true} {
				c.PromoteErrors(promote)
				resp, err := c.Load(t.Context(), bytes.NewBufferString("INSERT INTO t VALUES(1)"), nil)
				if tc.name == "malformed" {
					if err == nil || resp != nil {
						t.Fatalf("expected decoding error and nil response, got %+v, %v", resp, err)
					}
					continue
				}
				if resp == nil {
					t.Fatalf("promote=%v: missing response, err = %v", promote, err)
				}
				respErr := resp.Err()
				if tc.want == "" {
					if err != nil || respErr != nil {
						t.Fatalf("promote=%v: got errors %v, %v", promote, err, respErr)
					}
					continue
				}
				if respErr == nil || respErr.Error() != tc.want {
					t.Errorf("resp.Err() = %v, want %q", respErr, tc.want)
				}
				if promote {
					if err == nil || err.Error() != tc.want {
						t.Errorf("promoted error = %v, want %q", err, tc.want)
					}
				} else if err != nil {
					t.Errorf("unexpected error without promotion: %v", err)
				}
				if tc.name == "structured" {
					var stmtErr *StatementError
					if !errors.As(respErr, &stmtErr) || stmtErr.SQLite == nil || stmtErr.SQLite.Code != 19 {
						t.Fatalf("expected SQLite constraint error, got %v", respErr)
					}
					if len(resp.Results) != 2 || resp.Results[0].RowsAffected != 1 || resp.Results[1].Error != stmtErr {
						t.Errorf("unexpected results: %+v", resp.Results)
					}
					if promote && !errors.Is(err, stmtErr) {
						t.Errorf("promoted error lost statement error: %v", err)
					}
				}
			}
		})
	}
}

func Test_Execute_Returning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"results":[{"rows_affected":1},{"columns":["id"],"types":["integer"],"values":[[9007199254740993]]}]}`)
	}))
	defer server.Close()
	c, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	resp, err := c.Execute(t.Context(), NewSQLStatementsFromStrings([]string{
		"INSERT INTO t DEFAULT VALUES", "INSERT INTO t DEFAULT VALUES RETURNING id",
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 2 || resp.Results[0].RowsAffected != 1 {
		t.Fatalf("unexpected results: %+v", resp.Results)
	}
	// The second result must retain the query fields when re-encoded.
	if got := resp.Results[1].Values; !reflect.DeepEqual(got, [][]any{{json.Number("9007199254740993")}}) {
		t.Fatalf("unexpected RETURNING values: %#v", got)
	}
	data, err := json.Marshal(resp.Results[1])
	if err != nil {
		t.Fatal(err)
	}
	var rows QueryResult
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	want := QueryResult{Columns: []string{"id"}, Types: []string{"integer"}, Values: [][]any{{json.Number("9007199254740993")}}}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("got %s, want %+v", data, want)
	}
}

// restoringBalancer simulates health checks restoring failed hosts before
// the next retry. Stop after two cycles so a regression cannot hang the test.
type restoringBalancer struct {
	hosts []*url.URL
	next  int
}

func (b *restoringBalancer) Next() (*url.URL, error) {
	if b.next == 2*len(b.hosts) {
		return nil, ErrNoHostsAvailable
	}
	u := b.hosts[b.next%len(b.hosts)]
	b.next++
	return u, nil
}

func (*restoringBalancer) MarkBad(*url.URL) {}

func Test_Client_RetryRestoredHost(t *testing.T) {
	lb := &restoringBalancer{hosts: []*url.URL{{Scheme: "http", Host: "one"}, {Scheme: "http", Host: "two"}}}
	failure := errors.New("connection failed")
	var attempts []string
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		attempts = append(attempts, r.URL.Host)
		return nil, failure
	})
	c, err := NewClientWithLoadBalancer(lb, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.Status(t.Context())
	if !errors.Is(err, ErrNoHostsAvailable) || !errors.Is(err, failure) {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(attempts, []string{"one", "two"}) {
		t.Fatalf("expected one attempt per host, got %v", attempts)
	}
}

func Test_Client_AssociativeWithoutRows(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.Query().Has("associative") {
			t.Error("missing associative option")
		}
		switch r.URL.Path {
		case requestPath:
			io.WriteString(w, `{"results":[{"rows_affected":1,"last_insert_id":7}],"raft_index":9}`)
		case queryPath:
			io.WriteString(w, `{"results":[{"error":"no such table"}]}`)
		}
	}))
	defer server.Close()
	c, err := NewClient(server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	t.Run("write only", func(t *testing.T) {
		resp, err := c.Request(t.Context(), NewSQLStatementsFromStrings([]string{"INSERT INTO t DEFAULT VALUES"}), &RequestOptions{Associative: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := resp.Results.([]RequestResultAssoc); !ok {
			t.Fatalf("unexpected result type %T", resp.Results)
		}
		rows := resp.GetRequestResultsAssoc()
		if len(rows) != 1 || rows[0].LastInsertID == nil || *rows[0].LastInsertID != 7 || resp.RaftIndex != 9 {
			t.Fatalf("unexpected response: %+v", resp)
		}
	})
	t.Run("error only", func(t *testing.T) {
		c.PromoteErrors(true)
		resp, err := c.Query(t.Context(), NewSQLStatementsFromStrings([]string{"SELECT * FROM missing"}), &QueryOptions{Associative: true})
		var stmtErr *StatementError
		if !errors.As(err, &stmtErr) {
			t.Fatalf("expected statement error, got %v", err)
		}
		if _, ok := resp.Results.([]QueryResultAssoc); !ok {
			t.Fatalf("unexpected result type %T", resp.Results)
		}
		if rows := resp.GetQueryResultsAssoc(); len(rows) != 1 || rows[0].Error != stmtErr {
			t.Fatalf("unexpected results: %+v", rows)
		}
	})
}
