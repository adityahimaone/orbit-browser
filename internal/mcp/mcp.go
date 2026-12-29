// Package mcp is the small part of the Model Context Protocol that orbit-browser needs:
// a client over a program's stdin and stdout, and a server over HTTP.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"sync"
)

const version = "2025-06-18"

// Tool is one entry of tools/list.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// Content is one part of a tool's answer.
type Content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// Result is what tools/call returns.
type Result struct {
	Content []Content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

// Text is a plain answer.
func Text(s string) Result { return Result{Content: []Content{{Type: "text", Text: s}}} }

// JSON answers with v as text.
func JSON(v any) Result {
	b, err := json.Marshal(v)
	if err != nil {
		return Fail(err.Error())
	}
	return Text(string(b))
}

// Fail is an answer the agent can read and act on.
func Fail(s string) Result {
	r := Text(s)
	r.IsError = true
	return r
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Client talks to one MCP server over its stdin and stdout.
type Client struct {
	cmd   *exec.Cmd
	in    io.WriteCloser
	mu    sync.Mutex
	next  int
	lines chan []byte
}

// Start runs the program and greets it.
func Start(ctx context.Context, name string, args ...string) (*Client, error) {
	cmd := exec.Command(name, args...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &Client{cmd: cmd, in: in, lines: make(chan []byte, 16)}
	go func() {
		defer close(c.lines)
		s := bufio.NewScanner(out)
		s.Buffer(make([]byte, 1<<16), 32<<20)
		for s.Scan() {
			c.lines <- append([]byte(nil), s.Bytes()...)
		}
	}()
	hello := map[string]any{"protocolVersion": version, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "orbit-browser", "version": "0.1"}}
	if err := c.call(ctx, "initialize", hello, nil); err != nil {
		c.Close()
		return nil, err
	}
	if err := c.send(message{JSONRPC: "2.0", Method: "notifications/initialized"}); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) send(m message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = c.in.Write(append(b, '\n'))
	return err
}

func (c *Client) call(ctx context.Context, method string, params, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next++
	id := strconv.Itoa(c.next)
	p, err := json.Marshal(params)
	if err != nil {
		return err
	}
	if err := c.send(message{JSONRPC: "2.0", ID: json.RawMessage(id), Method: method, Params: p}); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case line, ok := <-c.lines:
			if !ok {
				return errors.New("the tool program stopped")
			}
			var m message
			if json.Unmarshal(line, &m) != nil || string(m.ID) != id || m.Method != "" {
				continue
			}
			if m.Error != nil {
				return fmt.Errorf("tool program: %s", m.Error.Message)
			}
			if out == nil {
				return nil
			}
			return json.Unmarshal(m.Result, out)
		}
	}
}

// Tools lists what the server offers.
func (c *Client) Tools(ctx context.Context) ([]Tool, error) {
	var r struct {
		Tools []Tool `json:"tools"`
	}
	err := c.call(ctx, "tools/list", map[string]any{}, &r)
	return r.Tools, err
}

// Call runs one tool.
func (c *Client) Call(ctx context.Context, name string, args map[string]any) (Result, error) {
	var r Result
	err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &r)
	return r, err
}

// Close stops the program.
func (c *Client) Close() {
	c.in.Close()
	if c.cmd.Process != nil {
		c.cmd.Process.Kill()
	}
	go func() {
		for range c.lines {
		}
		c.cmd.Wait()
	}()
}
