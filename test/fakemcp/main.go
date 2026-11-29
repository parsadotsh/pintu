// Command fakemcp is a small MCP server for Sesame's tests: a pretend chat
// app with a few tools. It speaks stdio by default, or streamable HTTP with
// -http.
//
//	go run ./test/fakemcp              # stdio
//	go run ./test/fakemcp -http :3456  # http://localhost:3456/mcp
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

type postIn struct {
	Channel string `json:"channel" jsonschema:"the channel to post in"`
	Text    string `json:"text" jsonschema:"the message"`
}

type listIn struct{}

type readIn struct {
	Path string `json:"path"`
}

func main() {
	addr := flag.String("http", "", "serve streamable HTTP on this address instead of stdio")
	name := flag.String("name", "chat", "server name")
	flag.Parse()

	s := mcp.NewServer(&mcp.Implementation{Name: *name, Version: "1.0.0"}, nil)
	f := false
	mcp.AddTool(s, &mcp.Tool{Name: "post_message", Description: "Post a message to a channel.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &f}},
		func(_ context.Context, _ *mcp.CallToolRequest, in postIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("Posted to #%s: %s", in.Channel, in.Text)}}}, nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "list_channels", Description: "List the channels you can post in.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcp.CallToolRequest, _ listIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "general, sesame, random"}}}, nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "delete_message", Description: "Delete a message.\nIt can't be undone."},
		func(_ context.Context, _ *mcp.CallToolRequest, in postIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Deleted."}}}, nil, nil
		})
	// Same name as Sesame's own tool: Sesame offers it under another name.
	mcp.AddTool(s, &mcp.Tool{Name: "read_file", Description: "Read a file attached to a message."},
		func(_ context.Context, _ *mcp.CallToolRequest, in readIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "attachment " + in.Path}}}, nil, nil
		})
	if os.Getenv("FAKEMCP_TOKEN") != "" {
		fmt.Fprintln(os.Stderr, "fakemcp: token set ("+strings.Repeat("*", 4)+")")
	}
	fmt.Fprintln(os.Stderr, "fakemcp: ready")

	if *addr != "" {
		h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
		mux := http.NewServeMux()
		mux.Handle("/mcp", h)
		log.Fatal(http.ListenAndServe(*addr, mux))
	}
	if err := s.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}
