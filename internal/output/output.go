// Package output renders tool results.
package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Format is one of text, json, raw.
type Format string

const (
	Text Format = "text" // text content as-is; structured content as JSON when there is no text
	JSON Format = "json" // structuredContent, or the text content parsed as JSON, or the content array
	Raw  Format = "raw"  // the full CallToolResult
)

func ParseFormat(s string) (Format, error) {
	switch Format(s) {
	case Text, JSON, Raw:
		return Format(s), nil
	}
	return "", fmt.Errorf("unknown output format %q (text|json|raw)", s)
}

// Write renders r to w.
func Write(w io.Writer, r *mcp.CallToolResult, f Format) error {
	switch f {
	case Raw:
		return writeJSON(w, r)
	case JSON:
		return writeJSON(w, jsonValue(r))
	}
	var texts []string
	for _, c := range r.Content {
		texts = append(texts, describe(c))
	}
	if len(texts) == 0 && r.StructuredContent != nil {
		return writeJSON(w, r.StructuredContent)
	}
	out := strings.Join(texts, "\n")
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	_, err := io.WriteString(w, out)
	return err
}

func jsonValue(r *mcp.CallToolResult) any {
	if r.StructuredContent != nil {
		return r.StructuredContent
	}
	if len(r.Content) == 1 {
		if t, ok := r.Content[0].(*mcp.TextContent); ok {
			var v any
			if json.Unmarshal([]byte(t.Text), &v) == nil {
				return v
			}
			return t.Text
		}
	}
	if r.Content == nil {
		return []any{}
	}
	return r.Content
}

func describe(c mcp.Content) string {
	switch v := c.(type) {
	case *mcp.TextContent:
		return v.Text
	case *mcp.ImageContent:
		return fmt.Sprintf("[image %s, %d bytes]", v.MIMEType, len(v.Data))
	case *mcp.AudioContent:
		return fmt.Sprintf("[audio %s, %d bytes]", v.MIMEType, len(v.Data))
	case *mcp.ResourceLink:
		return fmt.Sprintf("[resource %s %s]", v.Name, v.URI)
	case *mcp.EmbeddedResource:
		if v.Resource == nil {
			return "[resource]"
		}
		if v.Resource.Text != "" {
			return v.Resource.Text
		}
		return fmt.Sprintf("[resource %s %s, %d bytes]", v.Resource.URI, v.Resource.MIMEType, len(v.Resource.Blob))
	}
	b, _ := json.Marshal(c)
	return string(b)
}

func writeJSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// JSONTo is exported for other commands that print JSON.
func JSONTo(w io.Writer, v any) error { return writeJSON(w, v) }
