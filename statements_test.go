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

// Test_SQLStatement_BLOBParameters checks that byte slices encode as arrays
// and that empty BLOBs remain distinct from SQL NULL.
func Test_SQLStatement_BLOBParameters(t *testing.T) {
	for _, tc := range []struct {
		name string
		sql  string
		args []any
		want string
	}{
		{
			name: "positional",
			sql:  "SELECT ?, ?, ?, ?",
			args: []any{[]byte{0, 127, 255}, []byte{}, []byte(nil), "AH//"},
			want: `["SELECT ?, ?, ?, ?",[0,127,255],[],null,"AH//"]`,
		},
		{
			name: "named",
			sql:  "SELECT :a, :b, :c, :d",
			args: []any{map[string]any{"a": []byte{0, 127, 255}, "b": []byte{}, "c": []byte(nil), "d": "AH//"}},
			want: `["SELECT :a, :b, :c, :d",{"a":[0,127,255],"b":[],"c":null,"d":"AH//"}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt, err := NewSQLStatement(tc.sql, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(stmt)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
			param := tc.args[0]
			if named, ok := param.(map[string]any); ok {
				param = named["a"]
			}
			if !reflect.DeepEqual(param, []byte{0, 127, 255}) {
				t.Errorf("marshaling changed the caller's parameter to %#v", param)
			}
		})
	}
}
