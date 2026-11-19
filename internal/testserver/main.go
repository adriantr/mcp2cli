// Command testserver is a small MCP server used by the end-to-end tests.
// It serves over stdio by default, or streamable HTTP with -http ADDR.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type echoArgs struct {
	Message  string   `json:"message" jsonschema:"text to echo"`
	Repeat   int      `json:"repeat,omitempty" jsonschema:"times to repeat"`
	Upper    bool     `json:"upper,omitempty" jsonschema:"uppercase the result"`
	Tags     []string `json:"tags,omitempty" jsonschema:"tags to append"`
	Severity string   `json:"severity,omitempty" jsonschema:"severity level" jsonschema_extras:"enum=low,enum=high"`
}

type addArgs struct {
	A float64 `json:"a"`
	B float64 `json:"b"`
}

type addOut struct {
	Sum float64 `json:"sum"`
}

type envArgs struct {
	Name string `json:"name" jsonschema:"environment variable to read"`
}

func newServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "testserver", Version: "1.0.0"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "echo", Description: "Echo a message back.\nLonger description line."},
		func(ctx context.Context, _ *mcp.CallToolRequest, a echoArgs) (*mcp.CallToolResult, any, error) {
			n := a.Repeat
			if n == 0 {
				n = 1
			}
			out := strings.Repeat(a.Message, n)
			if a.Upper {
				out = strings.ToUpper(out)
			}
			if len(a.Tags) > 0 {
				out += " [" + strings.Join(a.Tags, ",") + "]"
			}
			if a.Severity != "" {
				out += " (" + a.Severity + ")"
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out}}}, nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "add_numbers", Description: "Add two numbers."},
		func(ctx context.Context, _ *mcp.CallToolRequest, a addArgs) (*mcp.CallToolResult, addOut, error) {
			return nil, addOut{Sum: a.A + a.B}, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "get_env", Description: "Read an environment variable of the server process."},
		func(ctx context.Context, _ *mcp.CallToolRequest, a envArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: os.Getenv(a.Name)}}}, nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "fail", Description: "Always fails."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return nil, nil, fmt.Errorf("this tool always fails")
		})
	return s
}

func main() {
	addr := flag.String("http", "", "serve streamable HTTP on this address instead of stdio")
	token := flag.String("token", "", "with -http, require this bearer token")
	flag.Parse()
	s := newServer()
	if *addr == "" {
		if err := s.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
			log.Fatal(err)
		}
		return
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	var handler http.Handler = h
	if *token != "" {
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+*token {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			h.ServeHTTP(w, r)
		})
	}
	log.Fatal(http.ListenAndServe(*addr, handler))
}
