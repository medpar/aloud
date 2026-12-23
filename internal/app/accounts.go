package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

// Profile groups the accounts of one brand, project or client.
type Profile struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Timezone   string    `json:"timezone"`
	ExternalID string    `json:"externalId,omitempty" doc:"Your own id for this client. Sent with every webhook."`
	Created    time.Time `json:"createdAt"`
}

// ProfileInput creates or changes a profile.
type ProfileInput struct {
	ID         string  `path:"id" json:"-"`
	Name       *string `json:"name,omitempty"`
	Timezone   *string `json:"timezone,omitempty" doc:"IANA name such as Europe/Madrid. Times without an offset use it."`
	ExternalID *string `json:"externalId,omitempty"`
}

// ListProfiles returns the profiles the actor can use.
func (a *App) ListProfiles(ctx context.Context) ([]Profile, error) {
	cond, args := scope(ctx, "id")
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id, name, timezone, external_id, created_at FROM profiles WHERE "+cond+" ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Profile{}
	for rows.Next() {
		var p Profile
		var at int64
		if err := rows.Scan(&p.ID, &p.Name, &p.Timezone, &p.ExternalID, &at); err != nil {
			return nil, err
		}
		p.Created = store.Time(at)
		out = append(out, p)
	}
	return out, rows.Err()
}

// Profile returns one profile. An empty id means the only or first one.
func (a *App) Profile(ctx context.Context, id string) (*Profile, error) {
	all, err := a.ListProfiles(ctx)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if id == "" || all[i].ID == id || strings.EqualFold(all[i].Name, id) {
			return &all[i], nil
		}
	}
	return nil, missing("profile")
}

// SaveProfile creates a profile, or changes it when in.ID is set.
func (a *App) SaveProfile(ctx context.Context, in ProfileInput) (*Profile, error) {
	p := &Profile{ID: store.ID("prf"), Timezone: a.Setting("timezone", "UTC"), Created: a.Now()}
	if in.ID != "" {
		var err error
		if p, err = a.Profile(ctx, in.ID); err != nil {
			return nil, err
		}
	} else if len(Who(ctx).Profiles) > 0 {
		return nil, forbidden("This key is limited to some profiles, so it cannot create new ones.")
	}
	if in.Name != nil {
		p.Name = strings.TrimSpace(*in.Name)
	}
	if in.Timezone != nil {
		p.Timezone = *in.Timezone
	}
	if in.ExternalID != nil {
		p.ExternalID = *in.ExternalID
	}
	if p.Name == "" {
		return nil, bad("name", "Give the profile a name.")
	}
	if _, err := time.LoadLocation(p.Timezone); err != nil || p.Timezone == "" {
		return nil, bad("timezone", "%q is not a timezone. Use a name such as Europe/Madrid.", p.Timezone)
	}
	_, err := a.DB.W.ExecContext(ctx, `INSERT INTO profiles VALUES (?, ?, ?, ?, ?)
		ON CONFLICT DO UPDATE SET name = excluded.name, timezone = excluded.timezone, external_id = excluded.external_id`,
		p.ID, p.Name, p.Timezone, p.ExternalID, store.MS(p.Created))
	return p, err
}

// DeleteProfile removes an empty profile.
func (a *App) DeleteProfile(ctx context.Context, id string) error {
	if _, err := a.Profile(ctx, id); err != nil {
		return err
	}
	var accounts, profiles int
	if err := a.DB.R.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM accounts WHERE profile_id = ?), (SELECT count(*) FROM profiles)", id).Scan(&accounts, &profiles); err != nil {
		return err
	}
	if accounts > 0 {
		return conflict("This profile still has %d connected accounts. Disconnect or move them first.", accounts)
	}
	if profiles == 1 {
		return conflict("This is the only profile. Create another one first.")
	}
	return a.DB.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM posts WHERE profile_id = ?", id); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM profiles WHERE id = ?", id)
		return err
	})
}

// Account is a connected social account.
type Account struct {
	ID        string          `json:"id"`
	ProfileID string          `json:"profileId"`
	Platform  string          `json:"platform"`
	Username  string          `json:"username"`
	Name      string          `json:"name"`
	Avatar    string          `json:"avatar,omitempty"`
	URL       string          `json:"url,omitempty"`
	Status    string          `json:"status" doc:"ok, reconnect (its permission ended) or paused."`
	Problem   string          `json:"problem,omitempty" doc:"What is wrong and how to fix it."`
	Via       string          `json:"via,omitempty" doc:"Set when posts go through another service, such as buffer."`
	Settings  AccountSettings `json:"settings"`
	Followers *int64          `json:"followers,omitempty"`
	Spent     *float64        `json:"spentThisMonth,omitempty" doc:"US dollars charged by the network this month, on networks that charge."`
	Created   time.Time       `json:"createdAt"`
	external  string
	meta      map[string]string
	sealed    []byte
	cooldown  int64
}

// AccountSettings are the switches of one account.
type AccountSettings struct {
	Inbox      *bool    `json:"inbox,omitempty" doc:"Read comments and messages. On by default, except where the network charges for reading."`
	Metrics    *bool    `json:"metrics,omitempty" doc:"Read metrics. On by default, except where the network charges for reading."`
	MonthlyCap *float64 `json:"monthlyCap,omitempty" doc:"Most US dollars to spend per month on a network that charges. Posts over it do not go out."`
}

const accountColumns = `id, profile_id, platform, username, name, avatar, url, status, problem, settings, created_at, external_id, meta, token, cooldown,
	(SELECT stats FROM account_days d WHERE d.account_id = accounts.id ORDER BY day DESC LIMIT 1)`

func (a *App) scanAccounts(rows *sql.Rows) ([]Account, error) {
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		var x Account
		var settings, meta string
		var stats sql.NullString
		var at int64
		if err := rows.Scan(&x.ID, &x.ProfileID, &x.Platform, &x.Username, &x.Name, &x.Avatar, &x.URL, &x.Status, &x.Problem, &settings, &at,
			&x.external, &meta, &x.sealed, &x.cooldown, &stats); err != nil {
			return nil, err
		}
		store.Into(settings, &x.Settings)
		store.Into(meta, &x.meta)
		x.Via = x.meta["via"]
		x.Created = store.Time(at)
		var m social.Metrics
		store.Into(stats.String, &m)
		if n, ok := m[social.Followers]; ok {
			x.Followers = &n
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// AccountQuery filters accounts.
type AccountQuery struct {
	Profile  string `query:"profileId"`
	Platform string `query:"platform"`
}

// ListAccounts returns connected accounts.
func (a *App) ListAccounts(ctx context.Context, q AccountQuery) ([]Account, error) {
	if err := network(q.Platform); err != nil {
		return nil, err
	}
	cond, args := scope(ctx, "profile_id")
	if q.Profile != "" {
		cond, args = cond+" AND profile_id = ?", append(args, q.Profile)
	}
	if q.Platform != "" {
		cond, args = cond+" AND platform = ?", append(args, q.Platform)
	}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT "+accountColumns+" FROM accounts WHERE "+cond+" ORDER BY platform, username", args...)
	if err != nil {
		return nil, err
	}
	out, err := a.scanAccounts(rows)
	for i := range out {
		if a.charges(&out[i]) {
			s := a.spent(ctx, out[i].ID)
			out[i].Spent = &s
		}
	}
	return out, err
}

// Account returns one account the actor may use.
func (a *App) Account(ctx context.Context, id string) (*Account, error) {
	rows, err := a.DB.R.QueryContext(ctx, "SELECT "+accountColumns+" FROM accounts WHERE id = ?", id)
	if err != nil {
		return nil, err
	}
	out, err := a.scanAccounts(rows)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 || !Who(ctx).Sees(out[0].ProfileID) {
		return nil, missing("account")
	}
	return &out[0], nil
}

// open decrypts an account for an adapter.
func (a *App) open(ctx context.Context, x *Account) (*social.Account, error) {
	s := &social.Account{ID: x.ID, Platform: x.Platform, ExternalID: x.external, Username: x.Username, Name: x.Name, Avatar: x.Avatar, URL: x.URL, Meta: x.meta,
		Bill: func(what string, usd float64) { a.spend(ctx, x, what, usd) }}
	if s.Meta == nil {
		s.Meta = map[string]string{}
	}
	if err := a.DB.Unseal(x.sealed, &s.Token); err != nil {
		return nil, err
	}
	s.App = a.appValues(ctx, x.Platform)
	return s, nil
}

// charges reports whether the network bills this account for API use.
func (a *App) charges(x *Account) bool {
	c, ok := social.Get(x.Platform).(social.Coster)
	if !ok {
		return false
	}
	usd, _ := c.Cost(&social.Account{Platform: x.Platform, Meta: x.meta}, &social.Post{Text: "x"})
	return usd > 0
}

func (a *App) spent(ctx context.Context, account string) (usd float64) {
	n := a.Now()
	month := time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, time.UTC)
	_ = a.DB.R.QueryRowContext(ctx, "SELECT coalesce(sum(usd), 0) FROM spending WHERE account_id = ? AND at >= ?", account, store.MS(month)).Scan(&usd)
	return
}

// spend records what a network charged for something. It is kept apart from
// posts, so that deleting a post does not give its money back.
func (a *App) spend(ctx context.Context, x *Account, what string, usd float64) {
	if usd == 0 {
		return
	}
	_, err := a.DB.W.ExecContext(context.WithoutCancel(ctx), "INSERT INTO spending VALUES (?, ?, ?, ?) ON CONFLICT DO UPDATE SET usd = max(usd, excluded.usd)", x.ID, what, usd, a.now())
	if err != nil {
		a.Log.Error("saving a cost", "account", x.ID, "err", err)
	}
}

// afford refuses what is not a post when the monthly limit is used up. Posts
// are checked one by one, with their price.
func (a *App) afford(ctx context.Context, x *Account) error {
	most := x.Settings.MonthlyCap
	if most == nil || a.spent(ctx, x.ID) < *most {
		return nil
	}
	return conflict("%s has spent its $%.2f for this month.", x.label(), *most).with("Raise the limit in the account's settings, or wait for next month.")
}

// AccountInput changes an account.
type AccountInput struct {
	ID       string           `path:"id" json:"-"`
	Profile  *string          `json:"profileId,omitempty" doc:"Move the account to another profile."`
	Paused   *bool            `json:"paused,omitempty" doc:"A paused account keeps its scheduled posts but does not publish."`
	Settings *AccountSettings `json:"settings,omitempty"`
}

// UpdateAccount moves, pauses or configures an account.
func (a *App) UpdateAccount(ctx context.Context, in AccountInput) (*Account, error) {
	x, err := a.Account(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if in.Profile != nil {
		if _, err := a.Profile(ctx, *in.Profile); err != nil {
			return nil, err
		}
		x.ProfileID = *in.Profile
	}
	if in.Paused != nil {
		switch {
		case *in.Paused:
			x.Status = "paused"
		case x.Status == "paused":
			x.Status = "ok"
		}
	}
	if s := in.Settings; s != nil {
		if s.Inbox != nil {
			x.Settings.Inbox = s.Inbox
		}
		if s.Metrics != nil {
			x.Settings.Metrics = s.Metrics
		}
		if s.MonthlyCap != nil {
			x.Settings.MonthlyCap = s.MonthlyCap
			if *s.MonthlyCap <= 0 {
				x.Settings.MonthlyCap = nil
			}
		}
	}
	_, err = a.DB.W.ExecContext(ctx, "UPDATE accounts SET profile_id = ?, status = ?, settings = ?, inbox_at = 0, metrics_at = 0 WHERE id = ?", x.ProfileID, x.Status, store.JSON(x.Settings), x.ID)
	a.Wake()
	return x, err
}

// DisconnectAccount forgets an account and its secrets.
func (a *App) DisconnectAccount(ctx context.Context, id string) error {
	x, err := a.Account(ctx, id)
	if err != nil {
		return err
	}
	if _, err := a.DB.W.ExecContext(ctx, "DELETE FROM accounts WHERE id = ?", id); err != nil {
		return err
	}
	// Posts that only went to this account have nowhere to go any more.
	_, err = a.DB.W.ExecContext(ctx, "DELETE FROM posts WHERE status IN ('scheduled', 'review') AND NOT EXISTS (SELECT 1 FROM targets WHERE post_id = posts.id)")
	a.note(ctx, "disconnected an account", id, x.Platform+" "+x.Username)
	return err
}

// problem marks an account as needing attention and tells webhooks once.
func (a *App) problem(ctx context.Context, x *Account, message string) {
	res, err := a.DB.W.ExecContext(ctx, "UPDATE accounts SET status = 'reconnect', problem = ? WHERE id = ? AND status <> 'reconnect'", message, x.ID)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		x.Status, x.Problem = "reconnect", message
		a.note(ctx, "account needs reconnecting", x.ID, message)
		a.changed("accounts")
		a.emit(ctx, Event{Type: "account.disconnected", Profile: x.ProfileID, Account: x, Key: x.ID + store.ID(""), Data: map[string]any{"account": x}})
	}
}

// Group is a named set of accounts to post to at once.
type Group struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Accounts []string `json:"accounts"`
}

// GroupInput creates or changes a group.
type GroupInput struct {
	ID       string    `path:"id" json:"-"`
	Name     *string   `json:"name,omitempty"`
	Accounts *[]string `json:"accounts,omitempty" doc:"Account ids."`
}

// ListGroups returns every group.
func (a *App) ListGroups(ctx context.Context) ([]Group, error) {
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id, name, accounts FROM groups ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Group{}
	for rows.Next() {
		var g Group
		var ids string
		if err := rows.Scan(&g.ID, &g.Name, &ids); err != nil {
			return nil, err
		}
		store.Into(ids, &g.Accounts)
		out = append(out, g)
	}
	if err := rows.Err(); err != nil || !Who(ctx).Limited() {
		return out, err
	}
	// A limited key sees its own accounts, and no group without them.
	mine, err := a.ListAccounts(ctx, AccountQuery{})
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Accounts = slices.DeleteFunc(out[i].Accounts, func(id string) bool {
			return !slices.ContainsFunc(mine, func(x Account) bool { return x.ID == id })
		})
	}
	return slices.DeleteFunc(out, func(g Group) bool { return len(g.Accounts) == 0 }), nil
}

// SaveGroup creates or changes a group.
func (a *App) SaveGroup(ctx context.Context, in GroupInput) (*Group, error) {
	g := Group{ID: store.ID("grp"), Accounts: []string{}}
	if in.ID != "" {
		all, err := a.ListGroups(ctx)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(all, func(g Group) bool { return g.ID == in.ID })
		if i < 0 {
			return nil, missing("group")
		}
		g = all[i]
	}
	if in.Name != nil {
		g.Name = strings.TrimSpace(*in.Name)
	}
	if in.Accounts != nil {
		g.Accounts = *in.Accounts
	}
	if g.Name == "" {
		return nil, bad("name", "Give the group a name.")
	}
	for _, id := range g.Accounts {
		if _, err := a.Account(ctx, id); err != nil {
			return nil, bad("accounts", "There is no account %s.", id)
		}
	}
	_, err := a.DB.W.ExecContext(ctx, "INSERT INTO groups VALUES (?, ?, ?, ?) ON CONFLICT DO UPDATE SET name = excluded.name, accounts = excluded.accounts", g.ID, g.Name, store.JSON(g.Accounts), a.now())
	return &g, err
}

// DeleteGroup removes a group. Its accounts stay connected.
func (a *App) DeleteGroup(ctx context.Context, id string) error {
	return a.deleteRow(ctx, "groups", id, "group", "deleted a group")
}

// Platform is a network plus whether it is ready to connect here.
type Platform struct {
	social.Info
	Ready       bool     `json:"ready" doc:"False until an admin saves the developer app settings this network needs."`
	Problem     string   `json:"problem,omitempty"`
	Callback    string   `json:"callback,omitempty" doc:"OAuth redirect URL to register with the network."`
	Webhook     string   `json:"webhook,omitempty" doc:"Webhook URL to register with the network."`
	Saved       []string `json:"saved,omitempty" doc:"Developer app settings already saved."`
	VerifyToken string   `json:"verifyToken,omitempty" doc:"Verify token to register together with the webhook URL."`
}

// made reports whether Vocero invents this setting instead of asking for it:
// secrets that only prove a webhook call is genuine.
func made(key string) bool { return key == "webhook_secret" || key == "verify_token" }

// ListPlatforms describes every supported network.
func (a *App) ListPlatforms(ctx context.Context) ([]Platform, error) {
	out := []Platform{}
	for _, in := range social.All() {
		p := a.platform(ctx, in)
		if Who(ctx).Level() < Admin { // how it is set up is for admins
			p.Setup, p.SetupURL, p.App, p.Saved, p.VerifyToken = nil, "", nil, nil, ""
		}
		out = append(out, p)
	}
	return out, nil
}

func (a *App) platform(ctx context.Context, in social.Info) Platform {
	p := Platform{Info: in, Ready: true, Callback: a.URL + "/connect/callback"}
	if slices.Contains(in.Features, "realtime") {
		p.Webhook = a.URL + "/hooks/" + in.ID
	}
	saved := a.appValues(ctx, in.ID)
	fill := strings.NewReplacer("{callback}", p.Callback, "{webhook}", a.URL+"/hooks/"+in.ID, "{verify}", saved["verify_token"])
	p.Setup = make([]string, len(in.Setup))
	for i, s := range in.Setup {
		p.Setup[i] = fill.Replace(s)
	}
	p.VerifyToken = saved["verify_token"]
	p.App = slices.DeleteFunc(slices.Clone(in.App), func(f social.Field) bool { return made(f.Key) })
	for _, f := range p.App {
		if saved[f.Key] != "" {
			p.Saved = append(p.Saved, f.Key)
		} else if f.Required {
			p.Ready = false
		}
	}
	if p.Info.Callback && !a.Public() {
		p.Problem = in.Name + " needs to reach this server over public HTTPS. Set VOCERO_URL to its public address."
	}
	return p
}

// appValues returns the developer app settings of a network. Environment
// variables such as VOCERO_X_CLIENT_ID win over saved ones.
func (a *App) appValues(ctx context.Context, platform string) map[string]string {
	out := map[string]string{}
	p := social.Get(platform)
	if p == nil {
		return out
	}
	var sealed []byte
	_ = a.DB.R.QueryRowContext(ctx, "SELECT sealed FROM apps WHERE platform = ?", platform).Scan(&sealed)
	if err := a.DB.Unseal(sealed, &out); err != nil {
		a.Log.Error("developer app settings", "platform", platform, "err", err)
	}
	for _, f := range p.Info().App {
		if made(f.Key) {
			out[f.Key] = a.DB.Derive(platform + " " + f.Key)
		}
		if v := env("VOCERO_" + strings.ToUpper(platform+"_"+f.Key)); v != "" {
			out[f.Key] = v
		}
	}
	return out
}

// AppInput saves the developer app settings of a network.
type AppInput struct {
	Platform string            `path:"platform" json:"-"`
	Values   map[string]string `json:"values" doc:"Settings by key, as listed in the platform's app fields. An empty value removes one."`
}

// SaveApp stores developer app settings, encrypted.
func (a *App) SaveApp(ctx context.Context, in AppInput) (*Platform, error) {
	p := social.Get(in.Platform)
	if p == nil {
		return nil, missing("platform")
	}
	info := social.Describe(p)
	var have map[string]string
	var sealed []byte
	_ = a.DB.R.QueryRowContext(ctx, "SELECT sealed FROM apps WHERE platform = ?", in.Platform).Scan(&sealed)
	if err := a.DB.Unseal(sealed, &have); err != nil {
		return nil, err
	}
	if have == nil {
		have = map[string]string{}
	}
	for k, v := range in.Values {
		if !slices.ContainsFunc(info.App, func(f social.Field) bool { return f.Key == k }) {
			return nil, bad("values", "%s has no setting called %s.", info.Name, k)
		}
		if v = strings.TrimSpace(v); v == "" {
			delete(have, k)
		} else {
			have[k] = v
		}
	}
	_, err := a.DB.W.ExecContext(ctx, "INSERT INTO apps VALUES (?, ?, ?) ON CONFLICT DO UPDATE SET sealed = excluded.sealed, updated_at = excluded.updated_at", in.Platform, a.DB.Seal(have), a.now())
	if err != nil {
		return nil, err
	}
	a.note(ctx, "saved developer app settings", in.Platform, "")
	out := a.platform(ctx, info)
	return &out, nil
}

// ConnectInput starts connecting an account.
type ConnectInput struct {
	Platform string            `path:"platform" json:"-"`
	Profile  string            `json:"profileId,omitempty" doc:"Profile to connect into. Default: the first one."`
	Fields   map[string]string `json:"fields,omitempty" doc:"Credentials, for networks connected with keys. See connect in the platform list."`
	link     string
}

// ConnectResult is either connected accounts, a page to open, or a choice.
type ConnectResult struct {
	Accounts []Account    `json:"accounts,omitempty" doc:"Accounts that are now connected."`
	URL      string       `json:"url,omitempty" doc:"A person must open this page and give permission."`
	Pick     *ConnectPick `json:"pick,omitempty" doc:"The permission covers several accounts. Choose with finishConnect."`
}

// ConnectPick lists accounts to choose from.
type ConnectPick struct {
	State    string          `json:"state"`
	Platform string          `json:"platform"`
	Options  []social.Choice `json:"options"`
}

// pending is what a connect flow remembers between steps.
type pending struct {
	Verifier string            `json:"v"`
	Params   map[string]string `json:"p,omitempty"`
	Found    []found           `json:"f,omitempty"`
	Actor    Actor             `json:"a"`
}

type found struct {
	ExternalID, Username, Name, Avatar, URL string
	Token                                   social.Token
	Meta                                    map[string]string
}

// Connect connects an account with credentials, or returns the consent page.
func (a *App) Connect(ctx context.Context, in ConnectInput) (*ConnectResult, error) {
	p := social.Get(in.Platform)
	if p == nil {
		return nil, missing("platform")
	}
	prof, err := a.Profile(ctx, in.Profile)
	if err != nil {
		return nil, err
	}
	info := p.Info()
	filled := false
	for _, v := range in.Fields {
		filled = filled || strings.TrimSpace(v) != ""
	}
	oauth, hasOAuth := p.(social.OAuth)
	login, hasLogin := p.(social.Credentials)
	if hasLogin && (filled || !hasOAuth) {
		for _, f := range info.Connect {
			if f.Required && strings.TrimSpace(in.Fields[f.Key]) == "" {
				return nil, bad(f.Key, "%s is required.", f.Label)
			}
		}
		ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		got, err := login.Login(ctx, in.Fields)
		if err == nil {
			return a.finish(ctx, in.Platform, prof.ID, in.link, pending{Actor: *Who(ctx)}, got)
		}
		if !hasOAuth || !errors.Is(err, social.UseOAuth) {
			return nil, explain(err)
		}
	}
	if !hasOAuth {
		return nil, bad("platform", "%s cannot be connected.", info.Name)
	}
	if pl := a.platform(ctx, social.Describe(p)); !pl.Ready {
		return nil, &Error{Status: 409, Code: "app_missing", Message: info.Name + " needs a developer app before anyone can connect.",
			Fix: "An admin adds it once in Settings, under Networks."}
	}
	state, pd := store.Secret(), pending{Verifier: store.Secret() + store.Secret(), Params: in.Fields, Actor: *Who(ctx)}
	link, err := oauth.AuthURL(ctx, social.AuthRequest{App: a.appValues(ctx, in.Platform), Redirect: a.URL + "/connect/callback", State: state, Verifier: pd.Verifier, Params: pd.Params})
	if err != nil {
		return nil, explain(err)
	}
	_, err = a.DB.W.ExecContext(ctx, "INSERT INTO connects VALUES (?, ?, ?, ?, ?, ?)", state, in.Platform, prof.ID, a.DB.Seal(pd), in.link, a.now()+30*60_000)
	return &ConnectResult{URL: link}, err
}

// ConnectCallback handles the redirect back from a consent screen. link is the
// connect-link hash the flow started from, if any.
func (a *App) ConnectCallback(ctx context.Context, q url.Values) (res *ConnectResult, link string, err error) {
	state := q.Get("state")
	platform, profile, link, pd, err := a.pending(ctx, state)
	if err != nil {
		return nil, "", err
	}
	ctx = As(ctx, &pd.Actor)
	info := social.Get(platform).Info()
	if q.Get("error") != "" || q.Get("denied") != "" {
		return nil, link, bad("", "%s did not give permission. Start again and accept the request.", info.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	got, err := social.Get(platform).(social.OAuth).Exchange(ctx, social.AuthRequest{App: a.appValues(ctx, platform), Redirect: a.URL + "/connect/callback",
		State: state, Verifier: pd.Verifier, Params: pd.Params}, q)
	if err != nil {
		return nil, link, explain(err)
	}
	_, _ = a.DB.W.ExecContext(ctx, "DELETE FROM connects WHERE state = ?", state)
	res, err = a.finish(ctx, platform, profile, link, pd, got)
	return res, link, err
}

func (a *App) pending(ctx context.Context, state string) (platform, profile, link string, pd pending, err error) {
	var sealed []byte
	err = a.DB.R.QueryRowContext(ctx, "SELECT platform, profile_id, link, sealed FROM connects WHERE state = ? AND expires_at > ?", state, a.now()).Scan(&platform, &profile, &link, &sealed)
	if err != nil {
		return "", "", "", pd, &Error{Status: 410, Code: "expired", Message: "This connection request expired.", Fix: "Start connecting again."}
	}
	return platform, profile, link, pd, a.DB.Unseal(sealed, &pd)
}

// finish saves the accounts, or asks which ones when there are several.
func (a *App) finish(ctx context.Context, platform, profile, link string, pd pending, got []social.Account) (*ConnectResult, error) {
	name := social.Get(platform).Info().Name
	if len(got) == 0 {
		return nil, bad("", "%s gave access, but to no account that can publish.", name)
	}
	list := make([]found, len(got))
	for i, g := range got {
		list[i] = found{g.ExternalID, g.Username, g.Name, g.Avatar, g.URL, g.Token, g.Meta}
	}
	if len(got) == 1 {
		x, err := a.saveAccount(ctx, platform, profile, list[0])
		if err != nil {
			return nil, err
		}
		return &ConnectResult{Accounts: []Account{*x}}, nil
	}
	pd.Found = list
	pick := &ConnectPick{State: store.Secret(), Platform: platform}
	for _, f := range list {
		pick.Options = append(pick.Options, f.choice())
	}
	_, err := a.DB.W.ExecContext(ctx, "INSERT INTO connects VALUES (?, ?, ?, ?, ?, ?)", pick.State, platform, profile, a.DB.Seal(pd), link, a.now()+30*60_000)
	return &ConnectResult{Pick: pick}, err
}

// PickInput chooses accounts at the end of a connect flow.
type PickInput struct {
	State    string   `json:"state"`
	Accounts []string `json:"accounts" doc:"Values from pick.options."`
}

// FinishConnect saves the chosen accounts.
func (a *App) FinishConnect(ctx context.Context, in PickInput) (*ConnectResult, error) {
	platform, profile, _, pd, err := a.pending(ctx, in.State)
	if err != nil {
		return nil, err
	}
	if x := Who(ctx); x.Kind != "guest" && !x.Sees(profile) {
		return nil, missing("connection request")
	}
	out := &ConnectResult{Accounts: []Account{}}
	for _, f := range pd.Found {
		if slices.Contains(in.Accounts, f.ExternalID) {
			x, err := a.saveAccount(As(ctx, &pd.Actor), platform, profile, f)
			if err != nil {
				return nil, err
			}
			out.Accounts = append(out.Accounts, *x)
		}
	}
	if len(out.Accounts) == 0 {
		return nil, bad("accounts", "Choose at least one account.")
	}
	_, err = a.DB.W.ExecContext(ctx, "DELETE FROM connects WHERE state = ?", in.State)
	return out, err
}

func (a *App) saveAccount(ctx context.Context, platform, profile string, f found) (*Account, error) {
	id := store.ID("acc")
	// Reconnecting keeps the id, so scheduled posts and API scripts keep working.
	err := a.DB.W.QueryRowContext(ctx, `INSERT INTO accounts (id, profile_id, platform, external_id, username, name, avatar, url, meta, token, token_expires, created_at, inbox_since)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (platform, external_id, profile_id) DO UPDATE SET username = excluded.username, name = excluded.name, avatar = excluded.avatar, url = excluded.url,
			meta = excluded.meta, token = excluded.token, token_expires = excluded.token_expires, status = 'ok', problem = '', cooldown = 0, refresh_at = 0, inbox_at = 0, metrics_at = 0
		RETURNING id`,
		id, profile, platform, f.ExternalID, f.Username, f.Name, f.Avatar, f.URL, store.JSON(f.Meta), a.DB.Seal(f.Token), store.MS(f.Token.ExpiresAt), a.now(), a.now()).Scan(&id)
	if err != nil {
		return nil, err
	}
	x, err := a.Account(As(ctx, system), id)
	if err != nil {
		return nil, err
	}
	a.note(ctx, "connected an account", id, platform+" "+x.Username)
	a.changed("accounts")
	a.emit(ctx, Event{Type: "account.connected", Profile: profile, Account: x, Key: store.ID(""), Data: map[string]any{"account": x}})
	if s, ok := social.Get(platform).(social.Subscriber); ok && a.Public() {
		a.jobs.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			sa, err := a.open(ctx, x)
			if err == nil {
				err = s.Subscribe(ctx, sa, a.URL+"/hooks/"+platform)
			}
			if err != nil && social.KindOf(err) != social.Unsupported {
				a.Log.Warn("real-time updates are off for this account; it will be polled", "account", x.ID, "err", err)
			}
		})
	}
	a.Wake()
	return x, nil
}

// ConnectLinkInput creates a link for someone else to connect an account.
type ConnectLinkInput struct {
	Profile   string   `json:"profileId,omitempty"`
	Platforms []string `json:"platforms,omitempty" doc:"Limit the link to these networks. Empty means all."`
	Days      int      `json:"days,omitempty" doc:"Days until the link stops working. Default 7."`
}

// ConnectLink lets a client connect their own account without signing in.
func (a *App) ConnectLink(ctx context.Context, in ConnectLinkInput) (*Link, error) {
	p, err := a.Profile(ctx, in.Profile)
	if err != nil {
		return nil, err
	}
	for _, id := range in.Platforms {
		if social.Get(id) == nil {
			return nil, bad("platforms", "There is no network called %s.", id)
		}
	}
	if in.Days <= 0 {
		in.Days = 7
	}
	token, until := store.Secret(), a.Now().Add(time.Duration(min(in.Days, 90))*24*time.Hour)
	_, err = a.DB.W.ExecContext(ctx, "INSERT INTO connect_links VALUES (?, ?, ?, ?, ?, ?)", store.Hash(token), store.ID("lnk"), p.ID, store.JSON(in.Platforms), store.MS(until), a.now())
	return &Link{URL: a.URL + "/c/" + token, Expires: until}, err
}

// OpenConnectLink returns the profile and networks behind a connect link.
func (a *App) OpenConnectLink(ctx context.Context, token string) (profile *Profile, platforms []Platform, err error) {
	var id, list string
	err = a.DB.R.QueryRowContext(ctx, "SELECT profile_id, platforms FROM connect_links WHERE hash = ? AND expires_at > ?", store.Hash(token), a.now()).Scan(&id, &list)
	if err != nil {
		return nil, nil, &Error{Status: 410, Code: "expired", Message: "This link does not work any more.", Fix: "Ask for a new one."}
	}
	ctx = As(ctx, system)
	if profile, err = a.Profile(ctx, id); err != nil {
		return nil, nil, err
	}
	var only []string
	store.Into(list, &only)
	all, err := a.ListPlatforms(ctx)
	for _, p := range all {
		if p.Ready && (len(only) == 0 || slices.Contains(only, p.ID)) {
			p.Saved = nil
			platforms = append(platforms, p)
		}
	}
	return profile, platforms, err
}

// ConnectByLink starts connecting from a connect link.
func (a *App) ConnectByLink(ctx context.Context, token string, in ConnectInput) (*ConnectResult, error) {
	prof, platforms, err := a.OpenConnectLink(ctx, token)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(platforms, func(p Platform) bool { return p.ID == in.Platform }) {
		return nil, forbidden("This link cannot connect that network.")
	}
	in.Profile, in.link = prof.ID, token
	return a.Connect(As(ctx, &Actor{Kind: "guest", ID: "guest", Name: "Connect link", Role: "read", Profiles: []string{prof.ID}}), in)
}

// ChoiceQuery asks for the values of a choice option.
type ChoiceQuery struct {
	ID    string `path:"id"`
	Field string `path:"field"`
	Query string `query:"q" doc:"Search text."`
}

// Choices lists values that depend on the account, such as Pinterest boards.
func (a *App) Choices(ctx context.Context, q ChoiceQuery) ([]social.Choice, error) {
	x, err := a.Account(ctx, q.ID)
	if err != nil {
		return nil, err
	}
	c, ok := social.Get(x.Platform).(social.Chooser)
	if !ok {
		return []social.Choice{}, nil
	}
	sa, err := a.ready(ctx, x)
	if err != nil {
		return nil, explain(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := c.Choices(ctx, sa, q.Field, q.Query)
	if err != nil {
		return nil, a.explainFor(ctx, x, err)
	}
	return out, nil
}

// ready returns an account whose token is valid, renewing it when needed.
func (a *App) ready(ctx context.Context, x *Account) (*social.Account, error) {
	sa, err := a.open(ctx, x)
	if err != nil {
		return nil, err
	}
	exp := sa.Token.ExpiresAt
	if exp.IsZero() || exp.Sub(a.Now()) > 2*time.Minute {
		return sa, nil
	}
	if err := a.renew(ctx, x, sa); err != nil {
		return nil, err
	}
	return sa, nil
}

// renew gets a fresh token. Two callers never renew the same account at once,
// because networks that rotate refresh tokens would lock the account out.
func (a *App) renew(ctx context.Context, x *Account, sa *social.Account) error {
	r, ok := social.Get(x.Platform).(social.Refresher)
	if !ok {
		if sa.Token.ExpiresAt.Before(a.Now()) {
			err := social.Errf(social.Auth, "The permission for %s expired.", x.Username).WithFix("Reconnect the account.")
			a.problem(ctx, x, err.Error())
			return err
		}
		return nil
	}
	l, _ := renewing.LoadOrStore(x.ID, make(chan struct{}, 1))
	lock := l.(chan struct{})
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	case <-ctx.Done():
		return ctx.Err()
	}
	// Someone else may have renewed it while we waited.
	if fresh, err := a.Account(As(ctx, system), x.ID); err == nil {
		if now, err := a.open(ctx, fresh); err == nil && now.Token.ExpiresAt.After(sa.Token.ExpiresAt) {
			sa.Token = now.Token
			return nil
		}
	}
	// The network may void the old permission as soon as it hears this, so
	// finish and save it even if the caller gives up.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	t, err := r.Refresh(ctx, sa)
	if err != nil {
		if k := social.KindOf(err); k == social.Auth || k == social.Invalid {
			a.problem(ctx, x, err.Error())
		}
		return err
	}
	if t.Refresh == "" {
		t.Refresh = sa.Token.Refresh
	}
	if t.Extra == nil {
		t.Extra = sa.Token.Extra
	}
	if t.Scopes == nil {
		t.Scopes = sa.Token.Scopes
	}
	sa.Token = t
	_, err = a.DB.W.ExecContext(context.WithoutCancel(ctx), "UPDATE accounts SET token = ?, token_expires = ?, refresh_at = 0 WHERE id = ?", a.DB.Seal(t), store.MS(t.ExpiresAt), x.ID)
	return err
}

// explain turns an adapter error into one for the person who asked.
func explain(err error) error {
	var e *social.Error
	if !errors.As(err, &e) {
		var own *Error
		if errors.As(err, &own) {
			return err
		}
		return &Error{Status: 502, Code: "network", Message: err.Error()}
	}
	out := &Error{Status: 502, Code: string(e.Kind), Message: e.Message, Fix: e.Fix}
	switch e.Kind {
	case social.Invalid, social.Unsupported:
		out.Status = 422
	case social.Auth:
		out.Status = 422
		out.Code = "reconnect"
	case social.RateLimit:
		out.Status = 429
	}
	return out
}

// explainFor also marks the account when its permission is gone.
func (a *App) explainFor(ctx context.Context, x *Account, err error) error {
	if social.KindOf(err) == social.Auth {
		a.problem(ctx, x, err.Error())
	}
	return explain(err)
}

func (x *Account) label() string {
	n := x.Username
	if n == "" {
		n = x.Name
	}
	return fmt.Sprintf("%s (%s)", social.Get(x.Platform).Info().Name, n)
}
