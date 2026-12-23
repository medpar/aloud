package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/medpar/vocero/internal/app"
	"github.com/medpar/vocero/internal/social"
)

// op is one thing Vocero can do. REST, OpenAPI, MCP and the CLI all come from
// this list, so they never disagree.
type op struct {
	name, method, path, group string
	level                     int
	summary                   string
	in, out                   reflect.Type
	call                      func(ctx context.Context, in any) (any, error)

	detail    string // more for people and agents than fits in the summary
	pinned    bool   // offered to agents directly, not only through search
	workspace bool   // touches everything, so keys limited to profiles cannot use it
	unwatched bool   // could lift the approval a key needs, so such keys cannot use it
	danger    bool   // cannot be undone

	raw    http.HandlerFunc // for files and streams
	body   schema
	answer string
}

type none struct{}

type byID struct {
	ID string `path:"id"`
}

type ok struct {
	OK bool `json:"ok"`
}

func do[I, O any](name, route, group string, level int, summary string, fn func(context.Context, I) (O, error)) *op {
	method, path, _ := strings.Cut(route, " ")
	o := &op{name: name, method: method, path: path, group: group, level: level, summary: summary, in: reflect.TypeFor[I](), out: reflect.TypeFor[O]()}
	o.call = func(ctx context.Context, in any) (any, error) { return fn(ctx, *in.(*I)) }
	return o
}

func get[O any](fn func(context.Context) (O, error)) func(context.Context, none) (O, error) {
	return func(ctx context.Context, _ none) (O, error) { return fn(ctx) }
}

func one[O any](fn func(context.Context, string) (O, error)) func(context.Context, byID) (O, error) {
	return func(ctx context.Context, in byID) (O, error) { return fn(ctx, in.ID) }
}

func act[I any](fn func(context.Context, I) error) func(context.Context, I) (ok, error) {
	return func(ctx context.Context, in I) (ok, error) { return ok{true}, fn(ctx, in) }
}

func drop(fn func(context.Context, string) error) func(context.Context, byID) (ok, error) {
	return func(ctx context.Context, in byID) (ok, error) { return ok{true}, fn(ctx, in.ID) }
}

// inputs lists what the operation takes. Creating and changing share a type,
// so its id only counts where the path has one.
func (o *op) inputs() []field {
	if o.in == nil {
		return nil
	}
	return slices.DeleteFunc(fields(o.in), func(f field) bool { return f.in == "path" && !strings.Contains(o.path, "{"+f.name+"}") })
}

func (o *op) more(s string) *op { o.detail = s; return o }
func (o *op) pin() *op          { o.pinned = true; return o }
func (o *op) all() *op          { o.workspace = true; return o }
func (o *op) final() *op        { o.danger = true; return o }
func (o *op) trusted() *op      { o.unwatched = true; return o }

type platformQuery struct {
	Platform string `query:"platform" doc:"Only this network, such as x or instagram."`
}

type fetchMedia struct {
	URL string `json:"url" doc:"Public address of the file."`
	Alt string `json:"alt,omitempty" doc:"Describes the image for people who cannot see it."`
}

type byToken struct {
	Token string `path:"token"`
}

type byState struct {
	State string `path:"state"`
}

func operations(a *app.App) []*op {
	r, w, ad, ow := app.Read, app.Write, app.Admin, app.Owner
	return []*op{
		do("get_overview", "GET /v1/overview", "Workspace", r, "Who you are, what waits and what is broken", a.GetOverview),

		do("list_platforms", "GET /v1/platforms", "Accounts", r, "Supported networks with their limits and options", func(ctx context.Context, q platformQuery) ([]app.Platform, error) {
			all, err := a.ListPlatforms(ctx)
			if q.Platform != "" {
				all = slices.DeleteFunc(all, func(p app.Platform) bool { return p.ID != q.Platform })
			}
			return all, err
		}).more("Read it before the first post to a network: text and media limits, the options it accepts and what it cannot do. Ask for one platform to see all of its options.").pin(),
		do("save_platform_app", "PUT /v1/platforms/{platform}/app", "Accounts", ad, "Save the developer app settings of a network", a.SaveApp).all(),

		do("list_accounts", "GET /v1/accounts", "Accounts", r, "Connected accounts", a.ListAccounts).pin(),
		do("get_account", "GET /v1/accounts/{id}", "Accounts", r, "One account", one(a.Account)),
		do("update_account", "PATCH /v1/accounts/{id}", "Accounts", ad, "Pause an account, move it or change its settings", a.UpdateAccount),
		do("disconnect_account", "DELETE /v1/accounts/{id}", "Accounts", ad, "Disconnect an account and delete its history here", drop(a.DisconnectAccount)).final(),
		do("list_choices", "GET /v1/accounts/{id}/choices/{field}", "Accounts", r, "Values of an option that depends on the account", a.Choices).more("For options of type choice, such as Pinterest boards or Discord channels."),
		do("refresh_metrics", "POST /v1/accounts/{id}/metrics", "Accounts", w, "Read the latest metrics of an account now", one(a.RefreshMetrics)),
		do("connect_account", "POST /v1/connect/{platform}", "Accounts", ad, "Connect an account", a.Connect).more("Networks that use keys connect at once. The others return a url that a person has to open."),
		do("get_connect_choices", "GET /v1/connect/{state}", "Accounts", ad, "Accounts to choose from after giving permission", func(ctx context.Context, in byState) (*app.ConnectPick, error) { return a.PendingPick(ctx, in.State) }),
		do("finish_connect", "POST /v1/connect", "Accounts", ad, "Choose which accounts to connect", a.FinishConnect),
		do("create_connect_link", "POST /v1/connect-links", "Accounts", ad, "Make a link that lets a client connect their own account", a.ConnectLink),

		do("list_profiles", "GET /v1/profiles", "Profiles", r, "Profiles: the brands or clients accounts belong to", get(a.ListProfiles)),
		do("create_profile", "POST /v1/profiles", "Profiles", ad, "Create a profile", a.SaveProfile).all(),
		do("update_profile", "PATCH /v1/profiles/{id}", "Profiles", ad, "Change a profile", a.SaveProfile),
		do("delete_profile", "DELETE /v1/profiles/{id}", "Profiles", ad, "Delete an empty profile", drop(a.DeleteProfile)).final(),

		do("list_groups", "GET /v1/groups", "Accounts", r, "Groups of accounts to post to at once", get(a.ListGroups)),
		do("create_group", "POST /v1/groups", "Accounts", w, "Create a group", a.SaveGroup).all(),
		do("update_group", "PATCH /v1/groups/{id}", "Accounts", w, "Change a group", a.SaveGroup).all(),
		do("delete_group", "DELETE /v1/groups/{id}", "Accounts", w, "Delete a group", drop(a.DeleteGroup)).all().final(),

		do("create_post", "POST /v1/posts", "Posts", w, "Write a post and publish, schedule or save it as a draft", a.CreatePost).
			more("Say where in to and when in at. Without at it is saved as a draft. Everything is checked first: if a network would refuse the post, nothing is saved and issues say what to fix. Use custom for a different text on one network, and dryRun to only check.").pin(),
		do("list_posts", "GET /v1/posts", "Posts", r, "Find posts by status, account, text or date", a.ListPosts).pin(),
		do("get_post", "GET /v1/posts/{id}", "Posts", r, "One post with its links, errors and metrics", one(a.Post)).pin(),
		do("update_post", "PATCH /v1/posts/{id}", "Posts", w, "Change or reschedule a post that is not out yet", a.UpdatePost).more("Only send what changes. at: draft takes it off the schedule.").pin(),
		do("delete_post", "DELETE /v1/posts/{id}", "Posts", w, "Delete a post from Vocero", drop(a.DeletePost)).more("It stays on the networks if it was published. Use unpublish_post for that.").pin().final(),
		do("duplicate_post", "POST /v1/posts/{id}/duplicate", "Posts", w, "Copy a post as a draft", one(a.DuplicatePost)),
		do("retry_post", "POST /v1/posts/{id}/retry", "Posts", w, "Publish again where a post failed", a.RetryPost).more("Accounts where it is already live are left alone. When the error kind is uncertain, look at the account first: the post may be live.").pin(),
		do("confirm_post", "POST /v1/posts/{id}/confirm", "Posts", w, "Say that a post with an unclear result is live", a.ConfirmPublished),
		do("unpublish_post", "POST /v1/posts/{id}/unpublish", "Posts", w, "Delete a published post from the networks", a.Unpublish).final(),
		do("edit_published_post", "POST /v1/posts/{id}/edit", "Posts", w, "Change the text of a published post", a.EditPublished).more("Only on networks that allow it: see the edit feature in the platform list."),
		do("create_posts", "POST /v1/posts/bulk", "Posts", w, "Create up to 200 posts at once", a.CreatePosts).more("Each post is saved or refused on its own."),
		do("post_growth", "GET /v1/posts/{id}/growth", "Posts", r, "How the metrics of a post grew day by day", one(a.PostGrowth)),
		do("decide_post", "POST /v1/posts/{id}/review", "Posts", w, "Approve a post or ask for changes", a.Decide),
		do("list_notes", "GET /v1/posts/{id}/notes", "Posts", r, "Notes the team left on a post", one(a.Notes)),
		do("add_note", "POST /v1/posts/{id}/notes", "Posts", w, "Leave a note on a post", a.AddNote),
		do("share_post", "POST /v1/posts/{id}/share", "Posts", w, "Make a preview link, with approval if you want", a.SharePost),

		do("list_queues", "GET /v1/queues", "Queues", r, "Weekly posting times and the next free one", get2(a.ListQueues)),
		do("create_queue", "POST /v1/queues", "Queues", w, "Create a queue", a.SaveQueue),
		do("update_queue", "PATCH /v1/queues/{id}", "Queues", w, "Change a queue", a.SaveQueue),
		do("delete_queue", "DELETE /v1/queues/{id}", "Queues", w, "Delete a queue", drop(a.DeleteQueue)).final(),
		do("upcoming_slots", "GET /v1/queues/{id}/slots", "Queues", r, "Next free times of a queue", a.UpcomingSlots),

		do("list_media", "GET /v1/media", "Media", r, "Files in the library", a.ListMedia),
		do("fetch_media", "POST /v1/media/fetch", "Media", w, "Add a file from a public address", func(ctx context.Context, in fetchMedia) (*app.Media, error) {
			m, err := a.FetchMedia(ctx, in.URL)
			if err == nil && in.Alt != "" {
				return a.SetAlt(ctx, app.MediaInput{ID: m.ID, Alt: in.Alt})
			}
			return m, err
		}),
		do("describe_media", "PATCH /v1/media/{id}", "Media", w, "Set the alt text of a file", a.SetAlt),
		do("delete_media", "DELETE /v1/media/{id}", "Media", w, "Delete a file", drop(a.DeleteMedia)).final(),
		do("create_upload_link", "POST /v1/upload-links", "Media", w, "Get a link to upload files from a computer", get(a.UploadLink)).
			more("To upload a local file: curl -F file=@photo.jpg URL. The answer has the media id to use in a post. A person can also open the link and drop files there; then read it again to get the ids.").pin(),
		do("get_upload_link", "GET /v1/upload-links/{token}", "Media", r, "See which files arrived through an upload link", func(ctx context.Context, in byToken) (*app.UploadTicket, error) { return a.UploadStatus(ctx, in.Token) }),

		do("list_inbox", "GET /v1/inbox", "Inbox", r, "Comments, mentions, private messages and reviews", a.ListThreads).pin(),
		do("get_thread", "GET /v1/inbox/{id}", "Inbox", r, "One conversation with its messages", one(a.GetThread)).pin(),
		do("update_thread", "PATCH /v1/inbox/{id}", "Inbox", w, "Mark a conversation read, done or open", a.UpdateThread),
		do("reply", "POST /v1/inbox/{id}/reply", "Inbox", w, "Answer a conversation, comment or review", a.Reply).more("id is a thread, or one message of it.").pin(),
		do("moderate_comment", "POST /v1/inbox/{id}/moderate", "Inbox", w, "Like, hide or delete a comment", a.Moderate),
		do("engage", "POST /v1/engage", "Inbox", w, "Like, repost, bookmark or follow as one of your accounts", act(a.Engage)),
		do("list_contacts", "GET /v1/contacts", "Inbox", r, "People who wrote to you", a.ListContacts),
		do("get_contact", "GET /v1/contacts/{id}", "Inbox", r, "One contact", one(a.Contact)),
		do("update_contact", "PATCH /v1/contacts/{id}", "Inbox", w, "Tag, annotate or mute a contact", a.UpdateContact),

		do("get_stats", "GET /v1/stats", "Analytics", r, "Results of a period: totals, days, accounts, best posts and best times", a.Stats).
			more("Best times come best first. Through MCP, periods over 14 days leave out the single days.").pin(),

		do("list_automations", "GET /v1/automations", "Automations", r, "Automations", get(a.ListAutomations)).all(),
		do("get_automation", "GET /v1/automations/{id}", "Automations", r, "One automation", one(a.Automation)).all(),
		do("create_automation", "POST /v1/automations", "Automations", w, "Create an automation", a.SaveAutomation).all().
			more(`Example, a private link for everyone who comments a word: {"trigger": {"type": "comment", "keywords": ["guide"]}, "steps": [{"type": "private_reply", "text": "Here it is, {name}: https://…"}, {"type": "reply", "text": "Sent you a message."}]}`),
		do("update_automation", "PATCH /v1/automations/{id}", "Automations", w, "Change an automation or turn it on and off", a.SaveAutomation).all(),
		do("delete_automation", "DELETE /v1/automations/{id}", "Automations", w, "Delete an automation", drop(a.DeleteAutomation)).all().final(),
		do("run_automation", "POST /v1/automations/{id}/run", "Automations", w, "Start an automation now", act(a.RunAutomation)).all(),
		do("list_runs", "GET /v1/automations/{id}/runs", "Automations", r, "What an automation did", a.ListRuns).all(),

		do("list_links", "GET /v1/links", "Links", r, "Short links and their clicks", a.ListLinks),
		do("create_link", "POST /v1/links", "Links", w, "Make a short link that counts clicks", a.CreateLink),

		do("list_webhooks", "GET /v1/webhooks", "Webhooks", ad, "Webhooks", get(a.ListWebhooks)).all(),
		do("create_webhook", "POST /v1/webhooks", "Webhooks", ad, "Send events to a URL", a.SaveWebhook).all().more("Events: " + strings.Join(app.EventTypes, ", ") + ". Deliveries are signed as Standard Webhooks describes."),
		do("update_webhook", "PATCH /v1/webhooks/{id}", "Webhooks", ad, "Change a webhook", a.SaveWebhook).all(),
		do("delete_webhook", "DELETE /v1/webhooks/{id}", "Webhooks", ad, "Delete a webhook", drop(a.DeleteWebhook)).all().final(),
		do("test_webhook", "POST /v1/webhooks/{id}/test", "Webhooks", ad, "Send a sample event", one(a.TestWebhook)).all(),
		do("list_deliveries", "GET /v1/deliveries", "Webhooks", ad, "Webhook log of the last 14 days", a.ListDeliveries).all(),
		do("redeliver", "POST /v1/deliveries/{id}/retry", "Webhooks", ad, "Send a logged event again", one(a.Redeliver)).all(),

		do("list_keys", "GET /v1/keys", "Workspace", ad, "API keys and connected apps", get(a.ListKeys)).all(),
		do("create_key", "POST /v1/keys", "Workspace", ad, "Create an API key", a.CreateKey).all().trusted(),
		do("update_key", "PATCH /v1/keys/{id}", "Workspace", ad, "Change an API key", a.UpdateKey).all().trusted(),
		do("delete_key", "DELETE /v1/keys/{id}", "Workspace", ad, "Revoke an API key", drop(a.DeleteKey)).all().trusted().final(),
		do("list_members", "GET /v1/members", "Workspace", ad, "People in the workspace", get(a.ListMembers)).all(),
		do("invite_member", "POST /v1/invites", "Workspace", ad, "Make an invite link", a.Invite).all().trusted(),
		do("list_invites", "GET /v1/invites", "Workspace", ad, "Invites that nobody used yet", get(a.ListInvites)).all(),
		do("delete_invite", "DELETE /v1/invites/{id}", "Workspace", ad, "Cancel an invite", drop(a.DeleteInvite)).all().trusted().final(),
		do("update_member", "PATCH /v1/members/{id}", "Workspace", ow, "Change someone's role", act(a.SetRole)).all().trusted(),
		do("remove_member", "DELETE /v1/members/{id}", "Workspace", ad, "Remove someone and the keys they made", drop(a.RemoveMember)).all().trusted().final(),
		do("get_settings", "GET /v1/settings", "Workspace", r, "Workspace settings", get(a.GetSettings)),
		do("update_settings", "PATCH /v1/settings", "Workspace", ad, "Change workspace settings", a.SaveSettings).all(),
		do("list_activity", "GET /v1/activity", "Workspace", r, "Who did what", a.ListActivity).all(),
	}
}

type profileFilter struct {
	Profile string `query:"profileId"`
}

func get2[O any](fn func(context.Context, string) (O, error)) func(context.Context, profileFilter) (O, error) {
	return func(ctx context.Context, q profileFilter) (O, error) { return fn(ctx, q.Profile) }
}

// allowed says why an actor may not use an operation, or nil.
func (o *op) allowed(x *app.Actor) error {
	if x.Level() < o.level {
		need := map[int]string{app.Write: "write", app.Admin: "full", app.Owner: "the owner's"}[o.level]
		return &app.Error{Status: 403, Code: "forbidden", Message: "This needs " + need + " access.", Fix: "Ask an admin, or use a key with more access."}
	}
	if o.workspace && x.Limited() {
		return &app.Error{Status: 403, Code: "forbidden", Message: "This key is limited to some profiles, and this affects the whole workspace.", Fix: "Use a key that is not limited."}
	}
	if o.unwatched && x.Review {
		return &app.Error{Status: 403, Code: "forbidden", Message: "Posts from this key need approval, so it cannot give access to anyone.", Fix: "A person has to do this in Settings."}
	}
	return nil
}

// decode builds the input of an operation from path, query and body values
// that share one namespace, as agents send them.
func (o *op) decode(args map[string]json.RawMessage) (any, error) {
	in := reflect.New(o.in)
	body := map[string]json.RawMessage{}
	list := o.inputs()
	for k, raw := range args {
		i := slices.IndexFunc(list, func(f field) bool { return f.name == k })
		if i < 0 {
			names := make([]string, len(list))
			for j, f := range list {
				names[j] = f.name
			}
			e := &app.Error{Status: 400, Code: "invalid", Field: k, Message: fmt.Sprintf("There is no field called %s.", k), Fix: "Fields: " + strings.Join(names, ", ") + "."}
			if len(names) == 0 {
				e.Fix = "This takes no input."
			}
			return nil, e
		}
		if list[i].in == "body" {
			body[k] = raw
			continue
		}
		if err := setScalar(in.Elem().FieldByIndex(list[i].index), raw); err != nil {
			return nil, &app.Error{Status: 400, Code: "invalid", Field: k, Message: fmt.Sprintf("%s is not a valid value for %s.", raw, k)}
		}
	}
	for _, f := range list {
		if f.in == "path" && in.Elem().FieldByIndex(f.index).IsZero() {
			return nil, &app.Error{Status: 400, Code: "invalid", Field: f.name, Message: "The field " + f.name + " is required."}
		}
	}
	if len(body) > 0 {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields()
		if err := d.Decode(in.Interface()); err != nil {
			return nil, readable(err)
		}
	}
	return in.Interface(), nil
}

// setScalar accepts "5" for 5 and "true" for true, because URLs only have text.
func setScalar(v reflect.Value, raw json.RawMessage) error {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		s = strings.Trim(string(raw), `"`)
	}
	if s == "" || s == "null" {
		return nil
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(s)
	case reflect.Int:
		n, err := strconv.Atoi(s)
		if err != nil {
			return err
		}
		v.SetInt(int64(n))
	case reflect.Bool:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return err
		}
		v.SetBool(b)
	default:
		return errors.New("unsupported")
	}
	return nil
}

// readable turns a JSON error into one a person or agent can act on.
func readable(err error) error {
	var typ *json.UnmarshalTypeError
	if errors.As(err, &typ) {
		want := map[reflect.Kind]string{reflect.String: "text", reflect.Bool: "true or false", reflect.Int: "a whole number", reflect.Int64: "a whole number", reflect.Float64: "a number", reflect.Slice: "a list", reflect.Struct: "an object", reflect.Map: "an object"}[typ.Type.Kind()]
		return &app.Error{Status: 400, Code: "invalid", Field: typ.Field, Message: fmt.Sprintf("%s must be %s, not a %s.", typ.Field, want, typ.Value)}
	}
	if name, isUnknown := strings.CutPrefix(err.Error(), "json: unknown field "); isUnknown {
		return &app.Error{Status: 400, Code: "invalid", Field: strings.Trim(name, `"`), Message: "There is no field called " + strings.Trim(name, `"`) + "."}
	}
	return &app.Error{Status: 400, Code: "invalid", Message: "The request is not valid JSON.", Fix: err.Error()}
}

// toError gives every error a shape and hides the inside of unexpected ones.
func (s *Server) toError(err error) *app.Error {
	var e *app.Error
	if errors.As(err, &e) {
		return e
	}
	var se *social.Error
	if errors.As(err, &se) {
		return &app.Error{Status: 502, Code: string(se.Kind), Message: se.Message, Fix: se.Fix}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return &app.Error{Status: 504, Code: "timeout", Message: "This took too long.", Fix: "Try again."}
	}
	s.app.Log.Error("request failed", "err", err)
	return &app.Error{Status: 500, Code: "internal", Message: "Something went wrong in Vocero.", Fix: "The server log has the details."}
}

func (s *Server) find(name string) *op {
	for _, o := range s.ops {
		if o.name == name {
			return o
		}
	}
	return nil
}

// Invoke runs an operation by name with JSON arguments.
func (s *Server) Invoke(ctx context.Context, name string, args map[string]json.RawMessage) (any, error) {
	o := s.find(name)
	if o == nil || o.call == nil {
		return nil, &app.Error{Status: 404, Code: "not_found", Message: "There is no operation called " + name + ".", Fix: "Look for one with search_operations."}
	}
	if err := o.allowed(app.Who(ctx)); err != nil {
		return nil, err
	}
	in, err := o.decode(args)
	if err != nil {
		return nil, err
	}
	return o.call(ctx, in)
}
