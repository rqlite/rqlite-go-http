package main

import (
	"context"
	"encoding/json"
	"fmt"

	rqlitehttp "github.com/rqlite/rqlite-go-http"
)

func main() {
	// Create a client pointing to a rqlite node
	client, err := rqlitehttp.NewClient("http://localhost:4001", nil)
	if err != nil {
		panic(err)
	}

	// Optionally set Basic Auth
	client.SetBasicAuth("user", "password")

	// Make error checking more convenient.
	client.PromoteErrors(true)

	// Create a table.
	resp, err := client.ExecuteSingle(context.Background(), "CREATE TABLE foo (id INTEGER PRIMARY KEY, name TEXT)")
	if err != nil {
		panic(err)
	}

	// Insert a record and return its generated ID.
	resp, err = client.ExecuteSingle(context.Background(), "INSERT INTO foo(name) VALUES(?) RETURNING id", "fiona")
	if err != nil {
		panic(err)
	}
	fmt.Println("Inserted ID:", resp.GetExecuteResults()[0].Values[0][0])

	// Insert a second record with full control.
	resp, err = client.Execute(
		context.Background(),
		rqlitehttp.SQLStatements{
			{
				SQL:              "INSERT INTO foo(name) VALUES(?)",
				PositionalParams: []any{"declan"},
			},
		},
		&rqlitehttp.ExecuteOptions{
			Timings: true,
		},
	)
	if err != nil {
		panic(err)
	}
	fmt.Printf("ExecuteResponse: %s\n", jsonMarshal(resp))

	// Query the newly created table
	qResp, err := client.QuerySingle(context.Background(), "SELECT * FROM foo")
	if err != nil {
		panic(err)
	}
	fmt.Printf("QueryResponse: %s\n", jsonMarshal(qResp))
}

func jsonMarshal(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
