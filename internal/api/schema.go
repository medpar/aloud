package api

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/app"
)

type schema = map[string]any

// describer turns Go types into JSON Schema. With defs set, structs become
// shared definitions, as OpenAPI likes; without it everything is inlined, as
// language models read it best.
type describer struct {
	defs map[string]any
}

var (
	timeType   = reflect.TypeFor[time.Time]()
	listType   = reflect.TypeFor[app.Strings]()
	partType   = reflect.TypeFor[app.ThreadPart]()
	stringType = schema{"type": "string"}
)

func (d *describer) of(t reflect.Type) schema {
	switch t {
	case timeType:
		return schema{"type": "string", "format": "date-time"}
	case listType:
		return schema{"anyOf": []any{schema{"type": "array", "items": stringType}, stringType}}
	}
	switch t.Kind() {
	case reflect.Pointer:
		return d.of(t.Elem())
	case reflect.String:
		return schema{"type": "string"}
	case reflect.Bool:
		return schema{"type": "boolean"}
	case reflect.Int, reflect.Int64:
		return schema{"type": "integer"}
	case reflect.Float64:
		return schema{"type": "number"}
	case reflect.Slice:
		items := d.of(t.Elem())
		if t.Elem() == partType {
			items = schema{"anyOf": []any{stringType, items}}
		}
		return schema{"type": "array", "items": items}
	case reflect.Map:
		return schema{"type": "object", "additionalProperties": d.of(t.Elem())}
	case reflect.Struct:
		if d.defs == nil {
			return d.object(fields(t))
		}
		name := typeName(t)
		if _, ok := d.defs[name]; !ok {
			d.defs[name] = true // stops recursion
			d.defs[name] = d.object(fields(t))
		}
		return schema{"$ref": "#/components/schemas/" + name}
	}
	return schema{}
}

func typeName(t reflect.Type) string {
	name := t.Name()
	if i := strings.IndexByte(name, '['); i > 0 { // List[…/app.Post] is PostList
		inner := name[i+1 : len(name)-1]
		return inner[strings.LastIndexByte(inner, '.')+1:] + name[:i]
	}
	if strings.HasSuffix(t.PkgPath(), "/social") {
		return "Network" + name
	}
	return name
}

type field struct {
	name     string
	in       string // body, path or query
	doc      string
	enum     string
	required bool
	index    []int
	typ      reflect.Type
}

// fields lists the inputs or outputs of a struct, embedded structs included.
func fields(t reflect.Type) []field {
	var out []field
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous && f.Tag.Get("json") == "" {
			for _, g := range fields(f.Type) {
				g.index = append([]int{i}, g.index...)
				out = append(out, g)
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		x := field{doc: f.Tag.Get("doc"), enum: f.Tag.Get("enum"), index: []int{i}, typ: f.Type}
		if v := f.Tag.Get("path"); v != "" {
			x.name, x.in, x.required = v, "path", true
		} else if v := f.Tag.Get("query"); v != "" {
			x.name, x.in = v, "query"
		} else {
			name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "-" {
				continue
			}
			x.name, x.in = name, "body"
			x.required = !strings.Contains(opts, "omit")
		}
		out = append(out, x)
	}
	return out
}

func (d *describer) object(list []field) schema {
	props, required := schema{}, []string{}
	for _, f := range list {
		props[f.name] = d.field(f)
		if f.required {
			required = append(required, f.name)
		}
	}
	out := schema{"type": "object", "properties": props}
	if len(required) > 0 {
		slices.Sort(required)
		out["required"] = required
	}
	return out
}

func (d *describer) field(f field) schema {
	s := d.of(f.typ)
	if f.doc != "" {
		if _, ref := s["$ref"]; ref {
			s = schema{"allOf": []any{s}}
		}
		s["description"] = f.doc
	}
	if f.enum != "" {
		var list []any
		for v := range strings.SplitSeq(f.enum, ",") {
			list = append(list, v)
		}
		s["enum"] = list
	}
	return s
}

// OpenAPI describes the whole API.
func (s *Server) OpenAPI() schema {
	d := &describer{defs: schema{}}
	paths := schema{}
	groups := []any{}
	seen := map[string]bool{}
	for _, o := range s.ops {
		if !seen[o.group] {
			seen[o.group] = true
			groups = append(groups, schema{"name": o.group})
		}
		item := schema{"operationId": o.name, "summary": o.summary, "tags": []string{o.group}}
		if o.detail != "" {
			item["description"] = o.detail
		}
		params := []any{}
		var body []field
		for _, f := range o.inputs() {
			if f.in == "body" {
				body = append(body, f)
				continue
			}
			doc := d.field(f)
			p := schema{"name": f.name, "in": f.in, "required": f.required, "schema": doc}
			if f.doc != "" {
				p["description"] = f.doc
				delete(doc, "description")
			}
			params = append(params, p)
		}
		if len(params) > 0 {
			item["parameters"] = params
		}
		switch {
		case o.body != nil:
			item["requestBody"] = o.body
		case len(body) > 0 && o.method != "GET" && o.method != "DELETE":
			item["requestBody"] = schema{"required": true, "content": schema{"application/json": schema{"schema": d.object(body)}}}
		}
		ok := schema{"description": "Done."}
		if o.out != nil {
			ok = schema{"description": "The result.", "content": schema{"application/json": schema{"schema": d.of(o.out)}}}
		} else if o.answer != "" {
			ok = schema{"description": "The file.", "content": schema{o.answer: schema{}}}
		}
		item["responses"] = schema{"200": ok, "default": schema{"$ref": "#/components/responses/Error"}}
		p, _ := paths[o.path].(schema)
		if p == nil {
			p = schema{}
			paths[o.path] = p
		}
		p[strings.ToLower(o.method)] = item
	}
	problem := d.of(reflect.TypeFor[app.Error]())
	return schema{
		"openapi":  "3.1.0",
		"info":     schema{"title": "Vocero API", "version": s.app.Version, "description": "Schedule, publish and manage social media posts, comments and messages."},
		"servers":  []any{schema{"url": s.app.URL}},
		"tags":     groups,
		"paths":    paths,
		"security": []any{schema{"key": []any{}}},
		"components": schema{
			"schemas":         d.defs,
			"securitySchemes": schema{"key": schema{"type": "http", "scheme": "bearer", "description": "An API key made under Agents, New key. It starts with voc_."}},
			"responses": schema{"Error": schema{"description": "What went wrong and how to fix it.", "content": schema{"application/json": schema{"schema": schema{
				"type": "object", "properties": schema{"error": problem}, "required": []string{"error"}}}}}},
		},
	}
}

// Describe returns the description of the API without running a server.
func Describe(url, version string) ([]byte, error) {
	a := &app.App{URL: url, Version: version}
	s := &Server{app: a}
	s.ops = append(operations(a), s.files()...)
	return json.MarshalIndent(s.OpenAPI(), "", "  ")
}

// check that every operation has what the documentation needs.
func (o *op) validate() error {
	if o.name == "" || o.summary == "" || o.group == "" {
		return fmt.Errorf("operation %s %s is not described", o.method, o.path)
	}
	return nil
}
