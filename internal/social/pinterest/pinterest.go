// Package pinterest publishes Pins with the Pinterest API v5 and reads their
// numbers.
//
// Docs:
//   - https://developers.pinterest.com/docs/api/v5/ (and its OpenAPI file, version 5.32.0)
//   - https://developers.pinterest.com/docs/getting-started/set-up-authentication-and-authorization/
//   - https://developers.pinterest.com/docs/getting-started/connect-app/
//   - https://developers.pinterest.com/docs/work-with-organic-content-and-users/create-boards-and-pins/
//   - https://developers.pinterest.com/docs/key-concepts/access-tiers/
//   - https://developers.pinterest.com/docs/reference/rate-limits/
//   - https://developers.pinterest.com/docs/developer-tools/sandbox/
//   - https://help.pinterest.com/en/article/review-pin-specs
package pinterest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

const (
	id      = "pinterest"
	authURL = "https://www.pinterest.com/oauth/"
	scopes  = "user_accounts:read,boards:read,boards:write,pins:read,pins:write"
)

func init() { social.Register(Provider{}) }

// Provider is the Pinterest adapter.
type Provider struct{}

// Info implements social.Provider.
func (Provider) Info() social.Info {
	return social.Info{
		ID: id, Name: "Pinterest", Auth: "oauth",
		App: []social.Field{
			{Key: "client_id", Label: "App ID", Type: "string", Required: true},
			{Key: "client_secret", Label: "App secret key", Type: "secret", Required: true},
			{Key: "sandbox", Label: "Use the sandbox", Type: "bool", Default: false,
				Help: "For apps with trial access. Only you see the Pins. Reconnect the account after changing this."},
		},
		Limits: social.Limits{
			Text: 800, TextUnit: social.Runes, Title: 100,
			Images: 5, Videos: 1, NeedsMedia: true,
			// Pinterest takes 20 MB per image. Vocero keeps them smaller
			// because they travel as text inside the request.
			ImageTypes: []string{"image/jpeg", "image/png"}, ImageBytes: 10 << 20, ImagePixels: 3000,
			VideoTypes: []string{"video/mp4", "video/quicktime", "video/x-m4v"}, VideoBytes: 2 << 30, MinVideoSecs: 4, MaxVideoSecs: 300,
		},
		Options: []social.Field{
			{Key: "board", Label: "Board", Type: "choice", Required: true},
			{Key: "title", Label: "Title", Type: "string", Max: 100},
			{Key: "link", Label: "Link", Type: "string", Max: 2048, Help: "The page the Pin opens."},
			{Key: "cover_seconds", Label: "Cover frame (seconds)", Type: "number", Default: 0, Help: "Moment of the video to use when it has no cover image."},
			{Key: "ai_modified", Label: "Made or changed with AI", Type: "bool", Default: false},
		},
		Setup: []string{
			"Log in to Pinterest with a business account and open My apps at developers.pinterest.com.",
			"Choose Connect app and fill in the form. The app name cannot contain the word Pinterest.",
			"Wait for the email that approves trial access.",
			"Open Manage, then Configure, and add this redirect URI exactly as shown: {callback}",
			"Copy the app ID and app secret key here.",
			"Choose Upgrade in My apps to ask for standard access, which real Pins need.",
		},
		SetupURL: "https://developers.pinterest.com/apps/",
		Notes: []string{
			"The API is free. New apps get trial access: only you see their Pins, which are made in Pinterest's sandbox, and the app can make 1,000 requests per day.",
			"Standard access needs a review with a privacy policy and a video that shows how an account connects, even if you are the only user.",
			"The sandbox does not support video Pins or account statistics.",
			"Pinterest lets only some apps edit published Pins. The others can delete a Pin and make it again.",
			"Pinterest reports how many comments a Pin has, but gives apps no access to the comments or to messages.",
		},
	}
}

func base(app map[string]string) string {
	if on, _ := strconv.ParseBool(app["sandbox"]); on {
		return "https://api-sandbox.pinterest.com/v5"
	}
	return "https://api.pinterest.com/v5"
}

func call(ctx context.Context, a *social.Account, r social.Request, out any) error {
	r.URL = base(a.App) + r.URL
	r.Bearer = a.Token.Access
	_, err := social.Call(ctx, r, out, readError)
	return err
}

// readError understands {"code": 2, "message": "Authentication failed."}.
func readError(r *social.Response, e *social.Error) {
	var body struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
		Error   string          `json:"error"` // some OAuth failures
	}
	_ = json.Unmarshal(r.Body, &body)
	e.Code = strings.Trim(string(body.Code), `"`)
	if body.Error != "" {
		e.Code = body.Error
	}
	if strings.Contains(string(r.Body), accessDenied) {
		e.Code = accessDenied
	}
	switch {
	case r.Status == 401:
		e.Kind, e.Message, e.Fix = social.Auth, "The connection to Pinterest has expired.", "Reconnect the account."
	case r.Status == 429:
		e.Kind, e.Message = social.RateLimit, "Pinterest is rate limiting your app. Apps with trial access can make 1,000 requests per day."
		if n, err := strconv.Atoi(r.Header.Get("X-Ratelimit-Reset")); err == nil && e.RetryAfter == 0 {
			e.RetryAfter = time.Duration(n) * time.Second
		}
	case e.Code == accessDenied:
		e.Message = "Pinterest does not share the Pins and boards of personal accounts with this app."
		e.Fix = "Switch the Pinterest account to a business account."
	case e.Code == "29":
		e.Message = "Your Pinterest app has trial access, which cannot make real Pins."
		e.Fix = "Ask Pinterest for standard access, or turn on the sandbox in the Pinterest app settings."
	case e.Code == "3":
		e.Message = "Pinterest has not approved your app yet."
		e.Fix = "Look for the approval email or open My apps on developers.pinterest.com."
	case body.Message != "" && r.Status < 500:
		e.Message = "Pinterest refused the request: " + body.Message
	}
}

const accessDenied = "PINNER_DATA_ACCESS_DENIED"

// AuthURL implements social.OAuth. Pinterest has no PKCE.
func (Provider) AuthURL(_ context.Context, r social.AuthRequest) (string, error) {
	return authURL + "?" + url.Values{
		"client_id":     {r.App["client_id"]},
		"redirect_uri":  {r.Redirect},
		"response_type": {"code"},
		"scope":         {scopes},
		"state":         {r.State},
	}.Encode(), nil
}

type user struct {
	ID        string `json:"id"`
	Username  string `json:"username"`
	Business  string `json:"business_name"`
	Avatar    string `json:"profile_image"`
	Followers *int64 `json:"follower_count"`
	Following *int64 `json:"following_count"`
	Pins      *int64 `json:"pin_count"`
}

// Exchange implements social.OAuth.
func (Provider) Exchange(ctx context.Context, r social.AuthRequest, callback url.Values) ([]social.Account, error) {
	if callback.Get("code") == "" {
		return nil, social.Errf(social.Auth, "Pinterest did not authorize the connection.").WithFix("Connect again and choose Give access.")
	}
	tok, err := token(ctx, r.App, url.Values{
		"grant_type":   {"authorization_code"},
		"code":         {callback.Get("code")},
		"redirect_uri": {r.Redirect},
		// Apps from before September 25, 2025 otherwise get a refresh token
		// that dies for good after a year.
		"continuous_refresh": {"true"},
	})
	if err != nil {
		return nil, err
	}
	a := social.Account{Platform: id, Token: tok, App: r.App}
	var u user
	if err := call(ctx, &a, social.Request{URL: "/user_account"}, &u); err != nil {
		return nil, err
	}
	a.ExternalID, a.Username, a.Name, a.Avatar = u.ID, u.Username, u.Business, u.Avatar
	if a.Name == "" {
		a.Name = u.Username
	}
	a.URL = "https://www.pinterest.com/" + u.Username + "/"
	a.App = nil // only needed for the call above
	return []social.Account{a}, nil
}

// Refresh implements social.Refresher. Each refresh returns a new refresh
// token that lives for another 60 days.
func (Provider) Refresh(ctx context.Context, a *social.Account) (social.Token, error) {
	tok, err := token(ctx, a.App, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {a.Token.Refresh}})
	if err == nil && tok.Refresh == "" {
		tok.Refresh = a.Token.Refresh
	}
	return tok, err
}

func token(ctx context.Context, app map[string]string, form url.Values) (social.Token, error) {
	var t struct {
		Access    string `json:"access_token"`
		Refresh   string `json:"refresh_token"`
		ExpiresIn int64  `json:"expires_in"`
		Scope     string `json:"scope"`
	}
	basic := base64.StdEncoding.EncodeToString([]byte(app["client_id"] + ":" + app["client_secret"]))
	_, err := social.Call(ctx, social.Request{URL: base(app) + "/oauth/token", Form: form,
		Header: map[string]string{"Authorization": "Basic " + basic}}, &t, func(r *social.Response, e *social.Error) {
		readError(r, e)
		if r.Status == 400 && form.Get("grant_type") == "refresh_token" {
			e.Kind, e.Message, e.Fix = social.Auth, "The connection to Pinterest has ended.", "Reconnect the account."
		} else if r.Status == 401 {
			e.Kind, e.Message, e.Fix = social.Invalid, "Pinterest does not accept the app ID and secret key.", "Check both in the Pinterest app settings."
		}
	})
	if err != nil {
		return social.Token{}, err
	}
	return social.Token{Access: t.Access, Refresh: t.Refresh, ExpiresAt: social.Expiry(t.ExpiresIn),
		Scopes: strings.FieldsFunc(t.Scope, func(r rune) bool { return r == ' ' || r == ',' })}, nil
}

// Choices implements social.Chooser for boards.
func (Provider) Choices(ctx context.Context, a *social.Account, field, query string) ([]social.Choice, error) {
	if field != "board" {
		return nil, social.Errf(social.Invalid, "Pinterest has no list for %q.", field)
	}
	var out []social.Choice
	q := url.Values{"page_size": {"250"}}
	for {
		var page struct {
			Items []struct {
				ID      string `json:"id"`
				Name    string `json:"name"`
				Privacy string `json:"privacy"`
			} `json:"items"`
			Bookmark string `json:"bookmark"`
		}
		if err := call(ctx, a, social.Request{URL: "/boards", Query: q}, &page); err != nil {
			return nil, err
		}
		for _, b := range page.Items {
			if !strings.Contains(strings.ToLower(b.Name), strings.ToLower(query)) {
				continue
			}
			label := b.Name
			if b.Privacy == "SECRET" {
				label += " (secret)"
			}
			out = append(out, social.Choice{Value: b.ID, Label: label})
		}
		// The sandbox sends empty pages before the ones with boards, so only
		// the bookmark says when to stop.
		if page.Bookmark == "" {
			return out, nil
		}
		q.Set("bookmark", page.Bookmark)
	}
}

// Delete implements social.Deleter.
func (Provider) Delete(ctx context.Context, a *social.Account, postID string) error {
	err := call(ctx, a, social.Request{Method: "DELETE", URL: "/pins/" + url.PathEscape(postID)}, nil)
	if e, ok := err.(*social.Error); ok && e.Status == 404 {
		return nil // already gone
	}
	return err
}

// Edit implements social.Editor: it changes the description. Pinterest
// enables this per app.
func (Provider) Edit(ctx context.Context, a *social.Account, postID, text string) error {
	err := call(ctx, a, social.Request{Method: "PATCH", URL: "/pins/" + url.PathEscape(postID),
		JSON: map[string]string{"description": text}}, nil)
	if e, ok := err.(*social.Error); ok && e.Status == 403 {
		e.Kind, e.Message = social.Unsupported, "Pinterest has not given your app permission to edit Pins."
		e.Fix = "Edit the Pin on Pinterest, or ask Pinterest support for access to this beta feature."
	}
	return err
}

type images map[string]struct {
	URL string `json:"url"`
}

type pin struct {
	ID          string `json:"id"`
	CreatedAt   string `json:"created_at"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Media       struct {
		Cover  string `json:"cover_image_url"`
		Images images `json:"images"`
		Items  []struct {
			Images images `json:"images"`
		} `json:"items"`
	} `json:"media"`
	Metrics struct {
		Lifetime map[string]*float64 `json:"lifetime_metrics"`
	} `json:"pin_metrics"`
}

// stats translates lifetime numbers. "clickthrough" counts visits to the
// Pin's link, "pin_click" only opens the Pin.
func (p pin) stats() social.Metrics {
	return rename(p.Metrics.Lifetime, map[string]string{
		"impression": social.Impressions, "reaction": social.Likes, "comment": social.Comments,
		"save": social.Saves, "clickthrough": social.Clicks, "pin_click": "pin_clicks",
	})
}

func rename(in map[string]*float64, names map[string]string) social.Metrics {
	m := social.Metrics{}
	for from, to := range names {
		if v := in[from]; v != nil {
			m[to] = int64(*v)
		}
	}
	return m
}

func (p pin) image() string {
	img := p.Media.Images
	if len(img) == 0 && len(p.Media.Items) > 0 {
		img = p.Media.Items[0].Images
	}
	if u := img["600x"].URL; u != "" {
		return u
	}
	return p.Media.Cover
}

func (p pin) at() time.Time {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05"} { // the API leaves the zone out
		if t, err := time.Parse(layout, p.CreatedAt); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func pinURL(pinID string) string { return "https://www.pinterest.com/pin/" + pinID + "/" }

// listPins calls each for pages of the account's own Pins until it returns
// false.
func listPins(ctx context.Context, a *social.Account, size int, each func([]pin) bool) error {
	q := url.Values{"page_size": {strconv.Itoa(size)}, "pin_metrics": {"true"}}
	for {
		var page struct {
			Items    []pin  `json:"items"`
			Bookmark string `json:"bookmark"`
		}
		if err := call(ctx, a, social.Request{URL: "/pins", Query: q}, &page); err != nil {
			return err
		}
		if !each(page.Items) || page.Bookmark == "" {
			return nil
		}
		q.Set("bookmark", page.Bookmark)
	}
}

// RecentPosts implements social.PostLister.
func (Provider) RecentPosts(ctx context.Context, a *social.Account, since time.Time, limit int) ([]social.ExternalPost, error) {
	var out []social.ExternalPost
	size := 250
	if limit > 0 {
		size = min(size, limit)
	}
	err := listPins(ctx, a, size, func(pins []pin) bool {
		fresh := 0
		for _, p := range pins {
			if p.at().Before(since) {
				continue
			}
			fresh++
			if limit > 0 && len(out) == limit {
				return false
			}
			out = append(out, social.ExternalPost{ID: p.ID, URL: pinURL(p.ID), Text: strings.TrimSpace(p.Title + "\n\n" + p.Description),
				Image: p.image(), At: p.at(), Stats: p.stats()})
		}
		// Pinterest does not promise an order, so only a page without
		// anything recent ends the search.
		return fresh > 0
	})
	return out, err
}

// PostMetrics implements social.PostAnalyst. One list request covers 250
// Pins, so the recent ones are looked up there and only older ones one by one.
func (Provider) PostMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	out := map[string]social.Metrics{}
	pages := 0
	err := listPins(ctx, a, 250, func(pins []pin) bool {
		for _, p := range pins {
			if slices.Contains(ids, p.ID) {
				out[p.ID] = p.stats()
			}
		}
		pages++
		return len(out) < len(ids) && pages < 4
	})
	if err != nil {
		return nil, err
	}
	for _, v := range ids {
		if _, ok := out[v]; ok {
			continue
		}
		var p pin
		err := call(ctx, a, social.Request{URL: "/pins/" + url.PathEscape(v), Query: url.Values{"pin_metrics": {"true"}}}, &p)
		if err != nil && social.KindOf(err) != social.Invalid {
			return nil, err
		}
		if err == nil { // deleted Pins stay out
			out[v] = p.stats()
		}
	}
	return out, nil
}

// AccountMetrics implements social.AccountAnalyst: totals of the profile, plus
// impressions, saves and link clicks of the last 30 days.
func (Provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	var u user
	if err := call(ctx, a, social.Request{URL: "/user_account"}, &u); err != nil {
		return nil, err
	}
	m := social.Metrics{}
	for k, v := range map[string]*int64{social.Followers: u.Followers, social.Following: u.Following, social.Posts: u.Pins} {
		if v != nil {
			m[k] = *v
		}
	}
	now := time.Now().UTC()
	var out map[string]struct {
		Summary map[string]*float64 `json:"summary_metrics"`
	}
	err := call(ctx, a, social.Request{URL: "/user_account/analytics", Query: url.Values{
		"start_date":   {now.AddDate(0, 0, -30).Format(time.DateOnly)},
		"end_date":     {now.Format(time.DateOnly)},
		"metric_types": {"IMPRESSION,SAVE,OUTBOUND_CLICK"},
	}}, &out)
	if err != nil {
		if social.KindOf(err) == social.Invalid {
			return m, nil // the sandbox and some accounts have no analytics
		}
		return nil, err
	}
	for k, v := range rename(out["all"].Summary, map[string]string{
		"IMPRESSION": social.Impressions, "SAVE": social.Saves, "OUTBOUND_CLICK": social.Clicks}) {
		m[k] = v
	}
	return m, nil
}
