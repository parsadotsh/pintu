package mcpserver

import (
	"context"
	_ "embed"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The unlock card: an MCP App that Claude shows in the chat when it asks to
// unlock, with the verification code and a button to the unlock page. The
// user can unlock from it whatever Claude writes (in voice mode, Claude
// tends to leave the link out of its reply). Clients without MCP Apps
// ignore it and rely on the link in the text.
const (
	uiExtension   = "io.modelcontextprotocol/ui"
	unlockCardURI = "ui://pintu/unlock-card.html"
	unlockCardKey = "computer.pintu/unlock" // the request, in the result's _meta
)

//go:embed unlockcard.html
var unlockCardHTML string

var unlockCardMeta = mcp.Meta{
	"ui":             map[string]any{"resourceUri": unlockCardURI},
	"ui/resourceUri": unlockCardURI, // the earlier key, for hosts that still read it
}

func (s *Server) addUnlockCard() {
	const mime = "text/html;profile=mcp-app"
	ui := mcp.Meta{"ui": map[string]any{"prefersBorder": false}}
	s.mcp.AddResource(&mcp.Resource{URI: unlockCardURI, Name: "unlock-card", Title: "Unlock Pintu", MIMEType: mime, Meta: ui},
		func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: unlockCardURI, MIMEType: mime, Text: unlockCardHTML, Meta: ui}}}, nil
		})
}
