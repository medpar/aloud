package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/medpar/vocero/internal/api"
	"github.com/medpar/vocero/internal/app"
	"github.com/medpar/vocero/internal/social"
)

type command struct {
	name, args string
	run        func(ctx context.Context, c *client, f *flags) error
	set        func(f *flags)
}

type flags struct {
	*flag.FlagSet
	json bool
	str  map[string]*string
	on   map[string]*bool
}

func (f *flags) text(name, help string) { f.str[name] = f.String(name, "", help) }
func (f *flags) flag(name, help string) { f.on[name] = f.Bool(name, false, help) }
func (f *flags) get(name string) string { return *f.str[name] }

func (c command) start(ctx context.Context, args []string) error {
	f := &flags{FlagSet: flag.NewFlagSet(c.name, flag.ContinueOnError), str: map[string]*string{}, on: map[string]*bool{}}
	f.BoolVar(&f.json, "json", false, "print the raw answer")
	f.SetOutput(os.Stderr)
	f.Usage = func() {
		fmt.Fprintf(os.Stderr, "vocero %s %s\n\n", c.name, c.args)
		f.PrintDefaults()
	}
	if c.set != nil {
		c.set(f)
	}
	// Options may come before or after the text.
	var plain []string
	for {
		if err := f.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return errShown
		}
		if f.NArg() == 0 {
			break
		}
		if n := len(args) - f.NArg(); n > 0 && args[n-1] == "--" {
			plain = append(plain, f.Args()...)
			break
		}
		plain, args = append(plain, f.Arg(0)), f.Args()[1:]
	}
	if err := f.Parse(append([]string{"--"}, plain...)); err != nil {
		return err
	}
	return c.run(ctx, load(), f)
}

// client talks to a Vocero server.
type client struct {
	URL string `json:"url"`
	Key string `json:"key"`
}

func configFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "vocero", "config.json")
}

// load reads the saved login. The environment wins, which suits agents. A
// saved key only ever goes to the server it was saved for.
func load() *client {
	c := &client{}
	if b, err := os.ReadFile(configFile()); err == nil {
		_ = json.Unmarshal(b, c)
	}
	if u := strings.TrimRight(os.Getenv("VOCERO_URL"), "/"); u != "" && u != c.URL {
		c.URL, c.Key = u, ""
	}
	c.Key = cmp.Or(os.Getenv("VOCERO_KEY"), c.Key)
	return c
}

func (c *client) send(ctx context.Context, method, path, mime string, body io.Reader) ([]byte, error) {
	if c.URL == "" || c.Key == "" {
		return nil, errors.New("not connected to a server yet. Run vocero login, or set VOCERO_URL and VOCERO_KEY")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("User-Agent", "vocero-cli/"+version)
	if mime != "" {
		req.Header.Set("Content-Type", mime)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach %s: %w", c.URL, errors.Unwrap(err))
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 300 {
		return out, nil
	}
	var e struct {
		Error app.Error `json:"error"`
	}
	if json.Unmarshal(out, &e) != nil || e.Error.Message == "" {
		return nil, fmt.Errorf("%s answered %s. Is VOCERO_URL right?", c.URL, res.Status)
	}
	return nil, &e.Error
}

// call runs an operation of the API by name.
func (c *client) call(ctx context.Context, name string, args map[string]any, out any) error {
	i := slices.IndexFunc(catalog(), func(t api.Tool) bool { return t.Name == name })
	if i < 0 {
		return fmt.Errorf("there is no operation %q. Find one with vocero ops", name)
	}
	op := catalog()[i]
	path, query, body := op.Path, url.Values{}, map[string]any{}
	for k, v := range args {
		j := slices.IndexFunc(op.Fields, func(f api.ToolField) bool { return f.Name == k })
		in := "body"
		if j >= 0 {
			in = op.Fields[j].In
		}
		switch in {
		case "path":
			path = strings.ReplaceAll(path, "{"+k+"}", url.PathEscape(fmt.Sprint(v)))
		case "query":
			query.Set(k, fmt.Sprint(v))
		default:
			body[k] = v
		}
	}
	if i := strings.IndexByte(path, '{'); i >= 0 {
		return fmt.Errorf("%s needs %s=…", name, strings.Trim(strings.SplitN(path[i:], "}", 2)[0], "{"))
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	var r io.Reader
	mime := ""
	if op.Method != http.MethodGet && op.Method != http.MethodDelete {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r, mime = bytes.NewReader(b), "application/json"
	}
	b, err := c.send(ctx, op.Method, path, mime, r)
	if err != nil {
		return err
	}
	if raw, isRaw := out.(*json.RawMessage); isRaw {
		*raw = b
		return nil
	}
	return json.Unmarshal(b, out)
}

var ops []api.Tool

func catalog() []api.Tool {
	if ops == nil {
		ops = api.Catalog()
	}
	return ops
}

func (c *client) upload(ctx context.Context, path string) (*app.Media, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := c.send(ctx, http.MethodPost, "/v1/media?name="+url.QueryEscape(filepath.Base(path)), "application/octet-stream", f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var m app.Media
	return &m, json.Unmarshal(b, &m)
}

func show(raw json.RawMessage) error {
	var b bytes.Buffer
	if err := json.Indent(&b, raw, "", "  "); err != nil {
		return err
	}
	fmt.Println(strings.TrimSpace(b.String()))
	return nil
}

// ask runs an operation and prints it, raw or with print.
func ask[T any](ctx context.Context, c *client, f *flags, name string, args map[string]any, print func(T)) error {
	var raw json.RawMessage
	if err := c.call(ctx, name, args, &raw); err != nil {
		return failure(f, err)
	}
	if f.json {
		return show(raw)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	print(out)
	return nil
}

// failure prints an error so that both people and agents know what to fix.
func failure(f *flags, err error) error {
	var e *app.Error
	if !errors.As(err, &e) {
		return err
	}
	if f.json {
		b, _ := json.MarshalIndent(map[string]any{"error": e}, "", "  ")
		fmt.Println(string(b))
		return errShown
	}
	fmt.Fprintln(os.Stderr, e.Message)
	if len(e.Issues) > 1 {
		issues(e.Issues)
	} else if e.Fix != "" {
		fmt.Fprintln(os.Stderr, "Fix: "+e.Fix)
	}
	return errShown
}

func issues(list []app.Issue) {
	for _, i := range list {
		fmt.Fprintf(os.Stderr, "  %s: %s %s\n", i.Level, i.Message, i.Fix)
	}
}

// line fits text on one line. Strangers write some of it, so it must not be
// able to send commands to the terminal.
func line(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func table(rows ...[]string) {
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	for _, r := range rows {
		fmt.Fprintln(w, strings.Join(r, "\t"))
	}
	_ = w.Flush()
}

func when(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Local().Format("Mon 2 Jan 15:04")
}

func printPost(p app.Post) {
	head := p.Status
	if p.At != nil && (p.Status == "scheduled" || p.Status == "review") {
		head += " for " + when(p.At)
	}
	if p.ID != "" {
		head = p.ID + "  " + head
	} else {
		head = "checked, nothing was saved"
	}
	fmt.Println(head)
	for _, t := range p.Targets {
		s := strings.TrimRight("  "+t.Platform+":"+t.Username+"  "+t.Status, " ")
		if t.URL != "" {
			s += "  " + t.URL
		}
		if t.Error != nil {
			s += "  " + t.Error.Message + " " + t.Error.Fix
		}
		fmt.Println(s)
	}
	issues(p.Issues)
	if p.Cost > 0 {
		fmt.Printf("  This costs about %s.\n", social.Dollars(p.Cost))
	}
}

var commands = []command{
	{name: "login", args: "[URL] [KEY]", run: login},
	{name: "accounts", run: func(ctx context.Context, c *client, f *flags) error {
		return ask(ctx, c, f, "list_accounts", nil, func(list []app.Account) {
			if len(list) == 0 {
				fmt.Println("No accounts yet. Connect one at " + c.URL + "/accounts")
				return
			}
			rows := [][]string{}
			for _, x := range list {
				rows = append(rows, []string{x.Platform + ":" + x.Username, x.Name, x.Status, x.ID})
			}
			table(rows...)
		})
	}},
	{name: "post", args: `"TEXT" --to x,linkedin --at "tomorrow 09:00"`, run: post, set: func(f *flags) {
		f.text("to", "where: networks, network:username, account ids, group:name or all, separated by commas")
		f.text("at", "when: now, queue, or a time such as \"friday 6pm\". Without it the post is a draft")
		f.text("media", "files or addresses, separated by commas")
		f.text("alt", "describes the images for people who cannot see them")
		f.text("comment", "first comment")
		f.text("tags", "tags, separated by commas")
		f.text("file", "JSON file with a full post, or - to read it from standard input")
		f.text("id", "idempotency key: the same one never posts twice")
		f.flag("dry-run", "check it without saving")
		f.flag("review", "wait for a person to approve it")
		f.flag("wait", "wait until it is out and print the links")
	}},
	{name: "posts", run: func(ctx context.Context, c *client, f *flags) error {
		args := map[string]any{"limit": "20"}
		if s := f.get("status"); s != "" {
			args["status"] = s
		}
		return ask(ctx, c, f, "list_posts", args, func(list app.List[app.Post]) {
			rows := [][]string{}
			for _, p := range list.Data {
				where := []string{}
				for _, t := range p.Targets {
					where = append(where, t.Platform)
				}
				rows = append(rows, []string{p.ID, p.Status, when(cmp.Or(p.PublishedAt, p.At)), strings.Join(where, ","), line(p.Text, 60)})
			}
			table(rows...)
		})
	}, set: func(f *flags) { f.text("status", "draft, review, scheduled, published, partial or failed") }},
	{name: "upload", args: "FILE...", run: func(ctx context.Context, c *client, f *flags) error {
		var all []*app.Media
		for _, path := range f.Args() {
			m, err := c.upload(ctx, path)
			if err != nil {
				return failure(f, err)
			}
			all = append(all, m)
			if !f.json {
				fmt.Println(m.ID + "  " + m.Name)
			}
		}
		if f.json {
			b, _ := json.Marshal(all)
			return show(b)
		}
		return nil
	}},
	{name: "inbox", run: func(ctx context.Context, c *client, f *flags) error {
		args := map[string]any{"limit": "20"}
		if *f.on["unread"] {
			args["unread"] = "true"
		}
		return ask(ctx, c, f, "list_inbox", args, func(list app.List[app.Thread]) {
			rows := [][]string{}
			for _, t := range list.Data {
				who := ""
				if t.Contact != nil {
					who = cmp.Or(t.Contact.Username, t.Contact.Name)
				}
				rows = append(rows, []string{t.ID, t.Platform, t.Kind, line(who, 24), line(t.Snippet, 60)})
			}
			table(rows...)
		})
	}, set: func(f *flags) { f.flag("unread", "only what is new") }},
	{name: "reply", args: `ID "TEXT"`, run: func(ctx context.Context, c *client, f *flags) error {
		if f.NArg() != 2 {
			return errors.New(`write it as: vocero reply thr_… "Thank you."`)
		}
		return ask(ctx, c, f, "reply", map[string]any{"id": f.Arg(0), "text": f.Arg(1)}, func(app.Item) { fmt.Println("Sent.") })
	}},
	{name: "stats", run: func(ctx context.Context, c *client, f *flags) error {
		return ask(ctx, c, f, "get_stats", map[string]any{"days": cmp.Or(f.get("days"), "28")}, func(r app.Report) {
			fmt.Printf("%s to %s: %d posts\n\n", r.From, r.Until, r.Now.Posts)
			rows := [][]string{}
			keys := []string{}
			for k := range r.Now.Stats {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				rows = append(rows, []string{k, fmt.Sprint(r.Now.Stats[k]), fmt.Sprintf("before: %d", r.Before.Stats[k])})
			}
			table(rows...)
		})
	}, set: func(f *flags) { f.text("days", "how many days to look at (28)") }},
	{name: "ops", args: "[WORDS]", run: func(_ context.Context, _ *client, f *flags) error {
		group := ""
		for _, t := range catalog() {
			about := strings.ToLower(t.Name + " " + t.Group + " " + t.Summary + " " + t.Detail)
			if slices.ContainsFunc(f.Args(), func(w string) bool { return !strings.Contains(about, strings.ToLower(w)) }) {
				continue
			}
			if t.Group != group {
				group = t.Group
				fmt.Println("\n" + group)
			}
			fmt.Printf("  %-22s %s\n", t.Name, t.Summary)
			if f.NArg() > 0 {
				for _, x := range t.Fields {
					fmt.Printf("      %s (%s) %s\n", x.Name, x.Type, x.Doc)
				}
			}
		}
		return nil
	}},
	{name: "do", args: "NAME key=value...", run: func(ctx context.Context, c *client, f *flags) error {
		if f.NArg() == 0 {
			return errors.New("say which operation. vocero ops lists them")
		}
		args := map[string]any{}
		for _, kv := range f.Args()[1:] {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				return fmt.Errorf("write %q as key=value", kv)
			}
			args[k] = value(f.Arg(0), k, v)
		}
		var raw json.RawMessage
		if err := c.call(ctx, f.Arg(0), args, &raw); err != nil {
			return failure(f, err)
		}
		return show(raw)
	}},
	{name: "mcp", run: func(ctx context.Context, c *client, _ *flags) error { return bridge(ctx, c, os.Stdin, os.Stdout) }},
	{name: "skill", run: installSkill, set: func(f *flags) { f.flag("print", "print it instead") }},
}

// value reads text as what the operation expects.
func value(op, key, v string) any {
	for _, t := range catalog() {
		if t.Name != op {
			continue
		}
		for _, x := range t.Fields {
			if x.Name != key || x.In != "body" || x.Type == "text" || x.Type == "time" {
				continue
			}
			var parsed any
			if json.Unmarshal([]byte(v), &parsed) == nil {
				return parsed
			}
			if x.Type == "list" {
				return strings.Split(v, ",")
			}
		}
	}
	return v
}

func post(ctx context.Context, c *client, f *flags) error {
	in := map[string]any{}
	if file := f.get("file"); file != "" {
		b, err := io.ReadAll(os.Stdin)
		if file != "-" {
			b, err = os.ReadFile(file)
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &in); err != nil {
			return fmt.Errorf("%s is not valid JSON: %w", file, err)
		}
	}
	if f.NArg() > 0 {
		in["text"] = strings.Join(f.Args(), " ")
	}
	for name, key := range map[string]string{"at": "at", "comment": "firstComment", "id": "idempotencyKey"} {
		if v := f.get(name); v != "" {
			in[key] = v
		}
	}
	for _, key := range []string{"to", "tags"} {
		if v := f.get(key); v != "" {
			in[key] = strings.Split(v, ",")
		}
	}
	for name, key := range map[string]string{"dry-run": "dryRun", "review": "review"} {
		if *f.on[name] {
			in[key] = true
		}
	}
	if v := f.get("media"); v != "" {
		var ids []string
		for _, m := range strings.Split(v, ",") {
			if m = strings.TrimSpace(m); strings.Contains(m, "://") || strings.HasPrefix(m, "med_") {
				ids = append(ids, m)
				continue
			}
			up, err := c.upload(ctx, m)
			if err != nil {
				return failure(f, err)
			}
			if alt := f.get("alt"); alt != "" {
				if err := c.call(ctx, "describe_media", map[string]any{"id": up.ID, "alt": alt}, up); err != nil {
					return failure(f, err)
				}
			}
			ids = append(ids, up.ID)
		}
		in["media"] = ids
	}
	var raw json.RawMessage
	if err := c.call(ctx, "create_post", in, &raw); err != nil {
		return failure(f, err)
	}
	var p app.Post
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	for *f.on["wait"] && p.ID != "" && (p.Status == "publishing" || p.Status == "scheduled") && (p.At == nil || time.Until(*p.At) < time.Minute) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		if err := c.call(ctx, "get_post", map[string]any{"id": p.ID}, &raw); err != nil {
			return failure(f, err)
		}
		p = app.Post{}
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
	}
	if f.json {
		return show(raw)
	}
	printPost(p)
	if p.Status == "failed" || p.Status == "partial" || slices.ContainsFunc(p.Issues, func(i app.Issue) bool { return i.Level == "error" }) {
		return errShown
	}
	return nil
}

func login(ctx context.Context, c *client, f *flags) error {
	in := bufio.NewReader(os.Stdin)
	prompt := func(i int, label, def string) string {
		if f.NArg() > i {
			return f.Arg(i)
		}
		if def != "" {
			label += " (" + def + ")"
		}
		fmt.Fprint(os.Stderr, label+": ")
		s, _ := in.ReadString('\n')
		return cmp.Or(strings.TrimSpace(s), def)
	}
	c.URL = strings.TrimRight(prompt(0, "Address of your server", cmp.Or(c.URL, "http://localhost:4180")), "/")
	if !strings.Contains(c.URL, "://") {
		c.URL = "https://" + c.URL
	}
	if f.NArg() < 2 {
		fmt.Fprintln(os.Stderr, "Create a key at "+c.URL+"/agents?new=1")
	}
	c.Key = prompt(1, "API key", "")
	var o app.Overview
	if err := c.call(ctx, "get_overview", nil, &o); err != nil {
		return failure(f, err)
	}
	b, _ := json.Marshal(c)
	path := configFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return err
	}
	fmt.Printf("Connected to %s as %s, with %d accounts.\n", c.URL, o.Me.Name, o.Accounts)
	return nil
}

// installSkill writes the skill where coding agents look for it.
func installSkill(_ context.Context, c *client, f *flags) error {
	text := api.Skill(cmp.Or(c.URL, "http://localhost:4180"))
	if *f.on["print"] {
		fmt.Print(text)
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	for _, dir := range []string{".claude", ".agents"} { // Claude Code, and Codex with others that follow it
		path := filepath.Join(home, dir, "skills", "vocero", "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			return err
		}
		fmt.Println("Installed " + path)
	}
	return nil
}

// bridge connects a program that speaks MCP over standard input and output to
// the server, one message per line.
func bridge(ctx context.Context, c *client, in io.Reader, out io.Writer) error {
	r := bufio.NewReaderSize(in, 64<<10)
	for {
		msg, err := r.ReadBytes('\n')
		if msg = bytes.TrimSpace(msg); len(msg) > 0 {
			if answer := c.forward(ctx, msg); answer != nil {
				if _, err := out.Write(append(answer, '\n')); err != nil {
					return err
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (c *client) forward(ctx context.Context, msg []byte) []byte {
	var head struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name string                     `json:"name"`
			Meta map[string]json.RawMessage `json:"_meta"`
		} `json:"params"`
	}
	_ = json.Unmarshal(msg, &head)
	fail := func(text string) []byte {
		if len(head.ID) == 0 {
			return nil
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": head.ID, "error": map[string]any{"code": -32000, "message": text}})
		return b
	}
	if c.URL == "" || c.Key == "" {
		return fail("Vocero is not connected to a server. Run vocero login, or set VOCERO_URL and VOCERO_KEY.")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+"/mcp", bytes.NewReader(msg))
	if err != nil {
		return fail(err.Error())
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	var version string
	if raw, ok := head.Params.Meta["io.modelcontextprotocol/protocolVersion"]; ok && json.Unmarshal(raw, &version) == nil {
		req.Header.Set("MCP-Protocol-Version", version)
		req.Header.Set("Mcp-Method", head.Method)
		if head.Params.Name != "" {
			req.Header.Set("Mcp-Name", head.Params.Name)
		}
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return fail("Vocero cannot be reached at " + c.URL + ".")
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return fail("The answer from Vocero was cut off.")
	}
	var answer struct {
		Version string    `json:"jsonrpc"`
		Error   app.Error `json:"error"`
	}
	if res.StatusCode == http.StatusAccepted {
		return nil
	}
	if json.Unmarshal(b, &answer) != nil && answer.Version == "" {
		return fail("Vocero answered " + res.Status + ".")
	}
	if answer.Version == "" {
		return fail(answer.Error.Message + " " + answer.Error.Fix)
	}
	return bytes.TrimSpace(b)
}
