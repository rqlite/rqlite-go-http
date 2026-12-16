package http

import (
	"encoding/json"
	"reflect"
	"testing"
)

func Test_NewSQLStatementFrom_Positional(t *testing.T) {
	for i, tt := range []struct {
		stmt string
		args []any
		want *SQLStatement
	}{
		{
			stmt: "SELECT * FROM foo",
			want: &SQLStatement{SQL: "SELECT * FROM foo"},
		},
		{
			stmt: "SELECT * FROM foo WHERE id = ?",
			args: []any{42},
			want: &SQLStatement{SQL: "SELECT * FROM foo WHERE id = ?", PositionalParams: []any{42}},
		},
		{
			stmt: "SELECT * FROM foo WHERE id = ? AND name = ?",
			args: []any{42, "hello"},
			want: &SQLStatement{SQL: "SELECT * FROM foo WHERE id = ? AND name = ?", PositionalParams: []any{42, "hello"}},
		},
	} {
		got, err := NewSQLStatement(tt.stmt, tt.args...)
		if err != nil {
			t.Fatalf("[%d] %v", i, err)
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Fatalf("[%d] got: %v, want: %v", i, got, tt.want)
		}
	}
}

func Test_NewSQLStatementFrom_Named(t *testing.T) {
	got, err := NewSQLStatement("SELECT * FROM foo WHERE id = :id AND name = :name", map[string]any{
		"id":   42,
		"name": "hello",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := &SQLStatement{SQL: "SELECT * FROM foo WHERE id = :id AND name = :name", NamedParams: map[string]any{
		"id":   42,
		"name": "hello",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got: %v, want: %v", got, want)
	}
}

func Test_SQLStatement_BlobParameters(t *testing.T) {
	blob := []byte{0, 127, 255}
	for _, tc := range []struct {
		name string
		stmt *SQLStatement
		want string
	}{
		{"positional", &SQLStatement{SQL: "SELECT ?, ?, ?", PositionalParams: []any{blob, []byte{}, []byte(nil)}},
			`["SELECT ?, ?, ?",[0,127,255],[],null]`},
		{"named", &SQLStatement{SQL: "SELECT :a, :b, :c", NamedParams: map[string]any{"a": blob, "b": []byte{}, "c": []byte(nil)}},
			`["SELECT :a, :b, :c",{"a":[0,127,255],"b":[],"c":null}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(tc.stmt)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
			original := tc.stmt.NamedParams["a"]
			if tc.stmt.PositionalParams != nil {
				original = tc.stmt.PositionalParams[0]
			}
			if !reflect.DeepEqual(original, []byte{0, 127, 255}) {
				t.Errorf("modified parameter: %#v", original)
			}
		})
	}
}

func Test_SQLStatement_ParameterPrecision(t *testing.T) {
	for _, body := range []string{
		`["SELECT ?",9007199254740993]`,
		`["SELECT :id",{"id":9223372036854775807}]`,
	} {
		var stmt SQLStatement
		if err := json.Unmarshal([]byte(body), &stmt); err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(&stmt)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != body {
			t.Errorf("round trip changed %s to %s", body, got)
		}
	}
}

func Test_SQLStatement_Reuse(t *testing.T) {
	var stmt SQLStatement
	for _, tc := range []struct {
		body string
		want SQLStatement
	}{
		{`["SELECT :a",{"a":"first"}]`, SQLStatement{SQL: "SELECT :a", NamedParams: map[string]any{"a": "first"}}},
		{`["SELECT ?","second"]`, SQLStatement{SQL: "SELECT ?", PositionalParams: []any{"second"}}},
		{`["SELECT :b",{"b":"third"}]`, SQLStatement{SQL: "SELECT :b", NamedParams: map[string]any{"b": "third"}}},
		{`"SELECT 1"`, SQLStatement{SQL: "SELECT 1"}},
		{`["SELECT ?","fourth"]`, SQLStatement{SQL: "SELECT ?", PositionalParams: []any{"fourth"}}},
		{`["SELECT 2"]`, SQLStatement{SQL: "SELECT 2"}},
		{`[]`, SQLStatement{}},
	} {
		if err := json.Unmarshal([]byte(tc.body), &stmt); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(stmt, tc.want) {
			t.Errorf("after %s got %+v, want %+v", tc.body, stmt, tc.want)
		}
	}
}
