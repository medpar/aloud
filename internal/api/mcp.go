package api

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/medpar/vocero/internal/app"
	"github.com/medpar/vocero/internal/social"
)

// Protocol versions. The newest has no handshake: every request stands alone.
// The older ones start with initialize, which Vocero answers without keeping
// a session, so both kinds of client work.
const modern = "2026-07-28"

var legacy = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

const (
	metaVersion = "io.modelcontextprotocol/protocolVersion"
	metaServer  = "io.modelcontextprotocol/serverInfo"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  struct {
		Name            string                     `json:"name"`
		Arguments       map[string]json.RawMessage `json:"arguments"`
		ProtocolVersion string                     `json:"protocolVersion"`
		Meta            map[string]json.RawMessage `json:"_meta"`
	} `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcAnswer struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

const instructions = `Vocero publishes to the user's social media accounts.
Call list_accounts first to see where you can post. create_post takes the text, to (accounts) and at (now, queue, a time, or nothing for a draft). It checks the limits of every network and says what to fix.
Write a different text per network with custom when the tone or the length calls for it.
Report the links from the result, or the error and its fix.
Less common actions (threads of an account, queues, automations, webhooks, contacts, approvals) are found with search_operations and run with call_operation.`

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "Send MCP messages with POST.", http.StatusMethodNotAllowed)
		return
	}
	who := s.actor(r)
	if who == nil {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.app.URL+`/.well-known/oauth-protected-resource/mcp", scope="write"`)
		s.fail(w, r, errSignIn)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSON))
	if err != nil {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		s.json(w, r, http.StatusBadRequest, rpcAnswer{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "The message is not a JSON-RPC request."}})
		return
	}
	if len(req.ID) == 0 { // a notification
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if v, isModern := req.version(); isModern {
		mismatch := r.Header.Get("Mcp-Protocol-Version") != v || r.Header.Get("Mcp-Method") != req.Method
		if mismatch {
			s.json(w, r, http.StatusBadRequest, rpcAnswer{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32020, Message: "The MCP-Protocol-Version and Mcp-Method headers must match the message."}})
			return
		}
	}
	out := s.Answer(app.As(r.Context(), who), &req)
	status := http.StatusOK
	if _, isModern := req.version(); isModern && out.Error != nil {
		switch out.Error.Code {
		case -32601:
			status = http.StatusNotFound
		case -32022:
			status = http.StatusBadRequest
		}
	}
	s.json(w, r, status, out)
}

func (q *rpcRequest) version() (v string, modern bool) {
	raw, ok := q.Params.Meta[metaVersion]
	if ok {
		_ = json.Unmarshal(raw, &v)
	}
	return v, ok
}

// Answer handles one MCP request.
func (s *Server) Answer(ctx context.Context, q *rpcRequest) *rpcAnswer {
	out := &rpcAnswer{JSONRPC: "2.0", ID: q.ID}
	v, isModern := q.version()
	if isModern && v != modern && !slices.Contains(legacy, v) {
		out.Error = &rpcError{Code: -32022, Message: "Unsupported protocol version", Data: schema{"supported": append([]string{modern}, legacy...), "requested": v}}
		return out
	}
	info := schema{"name": "vocero", "title": "Vocero", "version": s.app.Version}
	caps := schema{"tools": schema{}}
	result := schema{}
	switch q.Method {
	case "server/discover":
		result = schema{"supportedVersions": append([]string{modern}, legacy...), "capabilities": caps, "instructions": instructions, "ttlMs": 3_600_000, "cacheScope": "private"}
	case "initialize":
		v := q.Params.ProtocolVersion
		if !slices.Contains(legacy, v) {
			v = legacy[0]
		}
		result = schema{"protocolVersion": v, "capabilities": caps, "serverInfo": info, "instructions": instructions}
	case "ping":
	case "tools/list":
		result = schema{"tools": s.tools(app.Who(ctx)), "ttlMs": 3_600_000, "cacheScope": "private"}
	case "tools/call":
		result = s.tool(ctx, q.Params.Name, q.Params.Arguments)
		if result == nil {
			out.Error = &rpcError{Code: -32602, Message: "There is no tool called " + q.Params.Name + "."}
			return out
		}
	default:
		out.Error = &rpcError{Code: -32601, Message: "Method not found: " + q.Method}
		return out
	}
	if isModern {
		result["resultType"] = "complete"
		result["_meta"] = schema{metaServer: info}
	}
	out.Result = result
	return out
}

func (o *op) describe() string {
	return strings.TrimSpace(o.summary + ". " + o.detail)
}

func (o *op) inputSchema() schema {
	return (&describer{}).object(o.inputs())
}

// tools lists what an agent sees. Common operations are tools of their own.
// The rest are found by searching, which keeps the agent's context small.
func (s *Server) tools(who *app.Actor) []any {
	out := []any{}
	for _, o := range s.ops {
		if !o.pinned || o.allowed(who) != nil {
			continue
		}
		notes := schema{"readOnlyHint": o.level == app.Read, "openWorldHint": true}
		if o.level != app.Read {
			notes["destructiveHint"] = o.danger
		}
		in := o.inputSchema()
		in["additionalProperties"] = false
		out = append(out, schema{"name": o.name, "title": o.summary, "description": o.describe(), "inputSchema": in, "annotations": notes})
	}
	return append(out,
		schema{"name": "search_operations", "title": "Find other operations", "annotations": schema{"readOnlyHint": true, "openWorldHint": false},
			"description": "Finds operations that are not tools of their own: queues, automations, contacts, comments moderation, approvals, notes, short links, webhooks, accounts, profiles, keys. Returns names, what they do and their input.",
			"inputSchema": schema{"type": "object", "additionalProperties": false, "properties": schema{"query": schema{"type": "string", "description": "What you want to do, such as: hide comment."}}, "required": []string{"query"}}},
		schema{"name": "call_operation", "title": "Run an operation", "annotations": schema{"readOnlyHint": false, "destructiveHint": true, "openWorldHint": true},
			"description": "Runs an operation found with search_operations.",
			"inputSchema": schema{"type": "object", "additionalProperties": false, "properties": schema{"name": schema{"type": "string"}, "arguments": schema{"type": "object", "description": "Input of the operation."}}, "required": []string{"name"}}},
	)
}

func (s *Server) tool(ctx context.Context, name string, args map[string]json.RawMessage) schema {
	var out any
	var err error
	switch name {
	case "search_operations":
		var q string
		_ = json.Unmarshal(args["query"], &q)
		out = s.search(app.Who(ctx), q)
	case "call_operation":
		var inner string
		_ = json.Unmarshal(args["name"], &inner)
		var in map[string]json.RawMessage
		if raw := args["arguments"]; len(raw) > 0 {
			var text string
			if json.Unmarshal(raw, &text) == nil { // some models send the object as text
				raw = json.RawMessage(text)
			}
			if e := json.Unmarshal(raw, &in); e != nil {
				err = readable(e)
				break
			}
		}
		out, err = s.Invoke(ctx, inner, in)
	default:
		o := s.find(name)
		if o == nil || o.call == nil {
			return nil
		}
		if args == nil {
			args = map[string]json.RawMessage{}
		}
		if (o.name == "list_posts" || o.name == "list_inbox") && args["limit"] == nil { // long lists fill the agent's context
			args["limit"] = json.RawMessage("10")
		}
		if o.name == "get_stats" && args["limit"] == nil {
			args["limit"] = json.RawMessage("5")
		}
		out, err = s.Invoke(ctx, name, args)
		if r, ok := out.(*app.Report); ok && r != nil {
			r.BestTimes = r.BestTimes[:min(len(r.BestTimes), 8)]
			if len(r.Days) > 14 {
				r.Days = []app.Day{}
			}
		}
		if list, ok := out.([]app.Platform); ok {
			for i := range list { // agents write posts; connecting is for people
				p := &list[i]
				p.Setup, p.SetupURL, p.App, p.Connect, p.Saved, p.Callback, p.Webhook, p.VerifyToken = nil, "", nil, nil, nil, "", "", ""
				if len(list) > 1 {
					p.Notes = nil
					p.Options = slices.DeleteFunc(slices.Clone(p.Options), func(f social.Field) bool { return !f.Required })
				}
			}
		}
	}
	if err != nil {
		b, _ := encode(schema{"error": s.toError(err)})
		return schema{"content": []any{schema{"type": "text", "text": string(b)}}, "isError": true}
	}
	b, e := encode(out)
	if e != nil {
		b = []byte(`{"error":{"message":"The answer could not be written."}}`)
	}
	return schema{"content": []any{schema{"type": "text", "text": string(b)}}}
}

type found struct {
	Name  string `json:"name"`
	About string `json:"about"`
	Input schema `json:"input"`
	score int
}

func (s *Server) search(who *app.Actor, query string) []found {
	words := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool { return !('a' <= r && r <= 'z') })
	out := []found{}
	for _, o := range s.ops {
		if o.call == nil || o.allowed(who) != nil {
			continue
		}
		name, about := strings.ToLower(o.name), strings.ToLower(o.group+" "+o.describe())
		score := 0
		for _, w := range words {
			w = strings.TrimSuffix(w, "s")
			if len(w) < 3 {
				continue
			}
			if strings.Contains(name, w) {
				score += 3
			}
			if strings.Contains(about, w) {
				score++
			}
		}
		if score > 0 {
			out = append(out, found{o.name, o.describe(), o.inputSchema(), score})
		}
	}
	slices.SortStableFunc(out, func(x, y found) int { return cmp.Compare(y.score, x.score) })
	return out[:min(len(out), 6)]
}

// Tool describes an operation to the command line.
type Tool struct {
	Name, Method, Path, Group, Summary, Detail string
	Fields                                     []ToolField
}

// ToolField is one input of an operation.
type ToolField struct {
	Name, In, Doc, Type string
	Required            bool
}

// Catalog lists every operation, for the command line and the documentation.
func Catalog() []Tool {
	var out []Tool
	for _, o := range operations(&app.App{}) {
		t := Tool{Name: o.name, Method: o.method, Path: o.path, Group: o.group, Summary: o.summary, Detail: o.detail}
		for _, f := range o.inputs() {
			t.Fields = append(t.Fields, ToolField{Name: f.name, In: f.in, Doc: f.doc, Required: f.required, Type: kindName(f.typ)})
		}
		out = append(out, t)
	}
	return out
}

func kindName(t reflect.Type) string {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == timeType {
		return "time"
	}
	switch t.Kind() {
	case reflect.String:
		return "text"
	case reflect.Bool:
		return "bool"
	case reflect.Int, reflect.Int64, reflect.Float64:
		return "number"
	case reflect.Slice:
		return "list"
	}
	return "json"
}
