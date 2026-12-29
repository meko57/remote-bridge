// Package mcp is a small, dependency-free Model Context Protocol server over stdio
// (newline-delimited JSON-RPC 2.0) that exposes the VDS tools.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"

	"vdsbridge/internal/memx"
)

// Content is one block of a tool result.
type Content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// Result is what a tool returns. Errors the model should see (a failed command, a refused
// path) are results with IsError set, not protocol errors.
type Result struct {
	Content []Content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

func Text(format string, a ...any) *Result {
	return &Result{Content: []Content{{Type: "text", Text: fmt.Sprintf(format, a...)}}}
}

func Errorf(format string, a ...any) *Result {
	r := Text(format, a...)
	r.IsError = true
	return r
}

func (r *Result) AddImage(b64, mime string) *Result {
	r.Content = append(r.Content, Content{Type: "image", Data: b64, MimeType: mime})
	return r
}

func (r *Result) AddText(format string, a ...any) *Result {
	r.Content = append(r.Content, Content{Type: "text", Text: fmt.Sprintf(format, a...)})
	return r
}

// Tool is a callable tool. Schema is the JSON Schema of its arguments.
type Tool struct {
	Name        string
	Description string
	Schema      map[string]any
	Handler     func(ctx context.Context, args json.RawMessage) (*Result, error)
}

type Server struct {
	Name         string
	Version      string
	Instructions string
	Log          *log.Logger

	tools map[string]*Tool
	order []string
}

func NewServer(name, version, instructions string, logger *log.Logger) *Server {
	return &Server{Name: name, Version: version, Instructions: instructions, Log: logger, tools: map[string]*Tool{}}
}

func (s *Server) Add(t *Tool) {
	if _, dup := s.tools[t.Name]; !dup {
		s.order = append(s.order, t.Name)
	}
	s.tools[t.Name] = t
}

var supportedVersions = []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"}

const latestVersion = "2025-06-18"

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

// Serve reads requests from r and writes responses to w until r ends or ctx is cancelled.
// Tool calls run concurrently; notifications/cancelled aborts one.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var wmu sync.Mutex
	send := func(resp rpcResp) {
		resp.JSONRPC = "2.0"
		b, err := json.Marshal(resp)
		if err != nil {
			b, _ = json.Marshal(rpcResp{JSONRPC: "2.0", ID: resp.ID, Error: &rpcErr{Code: -32603, Message: "yanıt oluşturulamadı: " + err.Error()}})
		}
		wmu.Lock()
		defer wmu.Unlock()
		w.Write(append(b, '\n'))
	}

	var mu sync.Mutex
	inflight := map[string]context.CancelFunc{}
	cancelled := map[string]bool{}
	var wg sync.WaitGroup
	defer wg.Wait()

	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var m rpcMsg
			if jerr := json.Unmarshal(line, &m); jerr != nil {
				send(rpcResp{ID: json.RawMessage("null"), Error: &rpcErr{Code: -32700, Message: "geçersiz JSON"}})
			} else {
				s.dispatch(ctx, m, send, &wg, &mu, inflight, cancelled)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
}

func (s *Server) dispatch(ctx context.Context, m rpcMsg, send func(rpcResp), wg *sync.WaitGroup,
	mu *sync.Mutex, inflight map[string]context.CancelFunc, cancelled map[string]bool) {
	isReq := len(m.ID) > 0 && string(m.ID) != "null"
	key := string(m.ID)
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Params, &p)
		ver := latestVersion
		for _, v := range supportedVersions {
			if v == p.ProtocolVersion {
				ver = v
			}
		}
		res := map[string]any{
			"protocolVersion": ver,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": s.Name, "version": s.Version},
		}
		if s.Instructions != "" {
			res["instructions"] = s.Instructions
		}
		send(rpcResp{ID: m.ID, Result: res})
	case "ping":
		send(rpcResp{ID: m.ID, Result: map[string]any{}})
	case "tools/list":
		list := make([]map[string]any, 0, len(s.order))
		for _, n := range s.order {
			t := s.tools[n]
			list = append(list, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.Schema})
		}
		send(rpcResp{ID: m.ID, Result: map[string]any{"tools": list}})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			send(rpcResp{ID: m.ID, Error: &rpcErr{Code: -32602, Message: "geçersiz parametreler"}})
			return
		}
		t, ok := s.tools[p.Name]
		if !ok {
			send(rpcResp{ID: m.ID, Error: &rpcErr{Code: -32602, Message: "bilinmeyen araç: " + p.Name}})
			return
		}
		cctx, cancel := context.WithCancel(ctx)
		mu.Lock()
		inflight[key] = cancel
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer cancel()
			res, err := s.call(cctx, t, p.Arguments)
			mu.Lock()
			delete(inflight, key)
			was := cancelled[key]
			delete(cancelled, key)
			mu.Unlock()
			if was {
				return // the client gave up on this request: no response
			}
			if err != nil {
				res = Errorf("%v", err)
			}
			send(rpcResp{ID: m.ID, Result: res})
		}()
	case "notifications/cancelled":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(m.Params, &p) == nil {
			k := string(p.RequestID)
			mu.Lock()
			if c := inflight[k]; c != nil {
				cancelled[k] = true
				c()
			}
			mu.Unlock()
		}
	default:
		if isReq {
			send(rpcResp{ID: m.ID, Error: &rpcErr{Code: -32601, Message: "yöntem desteklenmiyor: " + m.Method}})
		}
		// unknown notifications (notifications/initialized, …) are ignored
	}
}

// call runs a handler, converting a panic into an error result.
func (s *Server) call(ctx context.Context, t *Tool, args json.RawMessage) (res *Result, err error) {
	defer memx.Touch()
	defer func() {
		if p := recover(); p != nil {
			if s.Log != nil {
				s.Log.Printf("araç çöktü (%s): %v", t.Name, p)
			}
			res, err = nil, fmt.Errorf("araç beklenmedik biçimde çöktü: %v", p)
		}
	}()
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage("{}")
	}
	return t.Handler(ctx, args)
}
