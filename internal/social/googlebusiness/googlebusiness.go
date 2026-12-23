// Package googlebusiness publishes posts to Google Business Profile, answers
// reviews and reads how often a profile was seen on Search and Maps.
//
// Posts and reviews still live in the old "Google My Business API" v4.9, which
// Google keeps running for them. Accounts, locations and performance moved to
// APIs of their own. A new reviews API exists but is v1alpha.
//
// Docs:
//   - https://developers.google.com/my-business/content/prereqs
//   - https://developers.google.com/my-business/content/basic-setup
//   - https://developers.google.com/my-business/content/posts-data
//   - https://developers.google.com/my-business/content/limits
//   - https://developers.google.com/my-business/content/sunset-dates
//   - https://developers.google.com/my-business/reference/rest/v4/accounts.locations.localPosts
//   - https://developers.google.com/my-business/reference/rest/v4/accounts.locations.reviews
//   - https://developers.google.com/my-business/reference/accountmanagement/rest/v1/accounts/list
//   - https://developers.google.com/my-business/reference/businessinformation/rest/v1/accounts.locations/list
//   - https://developers.google.com/my-business/reference/performance/rest/v1/locations/fetchMultiDailyMetricsTimeSeries
package googlebusiness

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/google"
)

const (
	id          = "googlebusiness"
	scope       = "https://www.googleapis.com/auth/business.manage"
	v4          = "https://mybusiness.googleapis.com/v4/"
	accounts    = "https://mybusinessaccountmanagement.googleapis.com/v1/accounts"
	information = "https://mybusinessbusinessinformation.googleapis.com/v1/"
	performance = "https://businessprofileperformance.googleapis.com/v1/locations/"

	accessForm = "https://support.google.com/business/contact/api_default"
)

func init() { social.Register(Provider{}) }

// Provider is the Google Business Profile adapter.
type Provider struct{}

// Info implements social.Provider.
func (Provider) Info() social.Info {
	date := "For events and offers, in the location's local time. Example: 2026-12-31 18:00"
	return social.Info{
		ID: id, Name: "Google Business Profile", Auth: "oauth", App: google.App, Callback: true,
		Limits: social.Limits{
			// The API reference states no length. 1,500 is where Google's own
			// post editor stops.
			Text: 1500, TextUnit: social.Runes, Images: 1,
			ImageTypes: []string{"image/jpeg", "image/png"}, ImageBytes: 5_000_000,
		},
		Options: []social.Field{
			{Key: "topic", Label: "Kind of post", Type: "select", Default: "standard", Values: []social.Choice{
				{Value: "standard", Label: "Update"}, {Value: "event", Label: "Event"}, {Value: "offer", Label: "Offer"},
			}},
			{Key: "button", Label: "Button", Type: "select", Values: []social.Choice{
				{Value: "", Label: "None"}, {Value: "BOOK", Label: "Book"}, {Value: "ORDER", Label: "Order online"}, {Value: "SHOP", Label: "Buy"},
				{Value: "LEARN_MORE", Label: "Learn more"}, {Value: "SIGN_UP", Label: "Sign up"}, {Value: "CALL", Label: "Call now"},
			}, Help: "For updates and events. Offers have their own button."},
			{Key: "button_url", Label: "Button link", Type: "string", Help: "Not needed for \"Call now\", which uses the phone number of the profile."},
			{Key: "event_title", Label: "Event or offer title", Type: "string"},
			{Key: "start", Label: "Starts", Type: "string", Help: date},
			{Key: "end", Label: "Ends", Type: "string", Help: date},
			{Key: "coupon", Label: "Coupon code", Type: "string", Help: "Offers only."},
			{Key: "redeem_url", Label: "Link to redeem the offer", Type: "string", Help: "Offers only."},
			{Key: "terms", Label: "Terms and conditions", Type: "text", Help: "Offers only."},
		},
		Setup: []string{
			"Check that you own or manage a Google Business Profile that has been verified and active for at least 60 days and has a website.",
			"Open the Google Cloud console, create a project, and note its project number.",
			"Fill in " + accessForm + ", choose \"Application for Basic API Access\", and wait for Google's email.",
			"Once approved, enable the Google My Business API, My Business Account Management API, My Business Business Information API and Business Profile Performance API.",
			"Open Google Auth Platform, choose Get started, and enter an app name and your email address.",
			"Choose the Personal audience if only your own Google account will connect, or External for any other account.",
			"Under Data access, add the scope " + scope,
			"Under Clients, create a client of type Web application with this redirect URI: {callback}",
			"Copy the client ID and client secret here.",
		},
		SetupURL: google.Console,
		Notes: []string{
			"The API is free, but Google approves each Cloud project by hand. Until then its quota is 0 and nothing works.",
			"Every business location you manage connects as its own account.",
			"Google downloads the photo of a post from your server, so posts with a photo need a public HTTPS address. The API does not accept videos.",
			"Google reviews every post and can reject it after publishing. It allows 10 changes per minute on each profile.",
			"Google stopped reporting numbers for single posts in 2023. The account shows views, calls, direction requests and website clicks of the last 30 days.",
			google.TokenNote,
		},
	}
}

func call(ctx context.Context, a *social.Account, r social.Request, out any) error {
	r.Bearer = a.Token.Access
	_, err := social.Call(ctx, r, out, readError)
	return err
}

func readError(r *social.Response, e *social.Error) {
	google.ReadError(r, e)
	var body struct {
		Error struct {
			Details []struct {
				Errors []struct {
					Message string `json:"message"`
				} `json:"errorDetails"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &body)
	switch {
	case e.Code == "RATE_LIMIT_EXCEEDED" && e.Kind == social.Invalid:
		e.Message = "Google has not approved your Cloud project for the Business Profile APIs yet."
		e.Fix = "Ask for access at " + accessForm
	case strings.Contains(string(r.Body), "LOCATION_DISABLED_FOR_LOCAL_POST_API"):
		e.Message, e.Fix = "Google does not allow posts on this business location.", "Check that the profile is verified."
	case strings.Contains(string(r.Body), "PHOTO_FETCH_FAILED"):
		e.Message = "Google could not download the photo from this server."
		e.Fix = "Check that the public address of Vocero opens from the internet over HTTPS."
	case e.Kind == social.Invalid && e.Fix == "":
		// The outer message only says "invalid argument". The reason is deeper.
		for _, d := range body.Error.Details {
			if len(d.Errors) > 0 && d.Errors[0].Message != "" {
				e.Message = "Google refused the request: " + d.Errors[0].Message
				return
			}
		}
	}
}

// AuthURL implements social.OAuth.
func (Provider) AuthURL(_ context.Context, r social.AuthRequest) (string, error) {
	return google.AuthURL(r, scope), nil
}

// Refresh implements social.Refresher.
func (Provider) Refresh(ctx context.Context, a *social.Account) (social.Token, error) {
	return google.Refresh(ctx, a)
}

type location struct {
	Name     string `json:"name"` // locations/ID
	Title    string `json:"title"`
	Language string `json:"languageCode"`
	Address  struct {
		Lines    []string `json:"addressLines"`
		Locality string   `json:"locality"`
	} `json:"storefrontAddress"`
	Metadata struct {
		Maps string `json:"mapsUri"`
	} `json:"metadata"`
}

// place tells locations of a chain apart.
func (l location) place() string {
	parts := append([]string{}, l.Address.Lines...)
	if l.Address.Locality != "" {
		parts = append(parts, l.Address.Locality)
	}
	return strings.Join(parts, ", ")
}

// Exchange implements social.OAuth. A person can reach the same location
// through several business accounts, so each one is listed once.
func (Provider) Exchange(ctx context.Context, r social.AuthRequest, callback url.Values) ([]social.Account, error) {
	tok, err := google.Exchange(ctx, r, callback, scope)
	if err != nil {
		return nil, err
	}
	me := &social.Account{Token: tok}
	owners, err := listAccounts(ctx, me)
	if err != nil {
		return nil, err
	}
	var out []social.Account
	seen, titles := map[string]bool{}, map[string]int{}
	places := map[string]string{}
	for _, owner := range owners {
		found, err := listLocations(ctx, me, owner)
		if err != nil {
			return nil, err
		}
		for _, l := range found {
			locID := strings.TrimPrefix(l.Name, "locations/")
			if seen[locID] {
				continue
			}
			seen[locID] = true
			titles[l.Title]++
			places[locID] = l.place()
			out = append(out, social.Account{Platform: id, ExternalID: locID, Name: l.Title, URL: l.Metadata.Maps, Token: tok,
				Meta: map[string]string{"account": owner, "language": l.Language}})
		}
	}
	if len(out) == 0 {
		return nil, social.Errf(social.Invalid, "This Google account does not manage any business location.").
			WithFix("Connect with the Google account that owns or manages the Business Profile.")
	}
	for i := range out {
		if p := places[out[i].ExternalID]; titles[out[i].Name] > 1 && p != "" {
			out[i].Name += " (" + p + ")"
		}
	}
	return out, nil
}

func listAccounts(ctx context.Context, a *social.Account) ([]string, error) {
	var out []string
	q := url.Values{"pageSize": {"20"}}
	for {
		var page struct {
			Accounts []struct {
				Name string `json:"name"`
			} `json:"accounts"`
			Next string `json:"nextPageToken"`
		}
		if err := call(ctx, a, social.Request{URL: accounts, Query: q}, &page); err != nil {
			return nil, err
		}
		for _, v := range page.Accounts {
			out = append(out, v.Name)
		}
		if page.Next == "" {
			return out, nil
		}
		q.Set("pageToken", page.Next)
	}
}

func listLocations(ctx context.Context, a *social.Account, owner string) ([]location, error) {
	var out []location
	q := url.Values{"pageSize": {"100"}, "readMask": {"name,title,languageCode,storefrontAddress,metadata"}}
	for {
		var page struct {
			Locations []location `json:"locations"`
			Next      string     `json:"nextPageToken"`
		}
		if err := call(ctx, a, social.Request{URL: information + owner + "/locations", Query: q}, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Locations...)
		if page.Next == "" {
			return out, nil
		}
		q.Set("pageToken", page.Next)
	}
}

// parent is the v4 path of the location.
func parent(a *social.Account) string {
	return v4 + a.Meta["account"] + "/locations/" + a.ExternalID
}

var stars = map[string]int{"ONE": 1, "TWO": 2, "THREE": 3, "FOUR": 4, "FIVE": 5}

type review struct {
	Name     string `json:"name"`
	Reviewer struct {
		Photo string `json:"profilePhotoUrl"`
		Name  string `json:"displayName"`
	} `json:"reviewer"`
	Stars   string    `json:"starRating"`
	Comment string    `json:"comment"`
	Created time.Time `json:"createTime"`
	Updated time.Time `json:"updateTime"`
	Reply   struct {
		Comment string `json:"comment"`
	} `json:"reviewReply"`
}

type reviewPage struct {
	Reviews []review `json:"reviews"`
	Total   *int64   `json:"totalReviewCount"`
	Next    string   `json:"nextPageToken"`
}

// Reviews implements social.Reviewer. since is compared with the last change,
// because people edit their reviews.
func (Provider) Reviews(ctx context.Context, a *social.Account, since time.Time) ([]social.Review, error) {
	var out []social.Review
	q := url.Values{"pageSize": {"50"}, "orderBy": {"updateTime desc"}}
	for {
		var page reviewPage
		if err := call(ctx, a, social.Request{URL: parent(a) + "/reviews", Query: q}, &page); err != nil {
			return nil, err
		}
		for _, r := range page.Reviews {
			if r.Updated.Before(since) {
				return out, nil
			}
			out = append(out, social.Review{ID: r.Name, Author: social.Person{Name: r.Reviewer.Name, Avatar: r.Reviewer.Photo},
				Rating: stars[r.Stars], Text: r.Comment, At: r.Created, Reply: r.Reply.Comment, URL: a.URL})
		}
		if page.Next == "" {
			return out, nil
		}
		q.Set("pageToken", page.Next)
	}
}

// ReplyReview implements social.Reviewer. Answering again replaces the reply.
func (Provider) ReplyReview(ctx context.Context, a *social.Account, reviewID, text string) error {
	if n := social.Count(text, social.Bytes); n > 4096 {
		return social.Errf(social.Invalid, "This reply takes %d bytes and Google accepts 4096.", n)
	}
	return call(ctx, a, social.Request{Method: "PUT", URL: v4 + reviewID + "/reply", JSON: map[string]string{"comment": text}}, nil)
}

// Google splits views by device and product. People think of them as one number.
var dailyMetrics = map[string]string{
	"BUSINESS_IMPRESSIONS_DESKTOP_MAPS":   social.Impressions,
	"BUSINESS_IMPRESSIONS_DESKTOP_SEARCH": social.Impressions,
	"BUSINESS_IMPRESSIONS_MOBILE_MAPS":    social.Impressions,
	"BUSINESS_IMPRESSIONS_MOBILE_SEARCH":  social.Impressions,
	"WEBSITE_CLICKS":                      social.Clicks,
	"CALL_CLICKS":                         "calls",
	"BUSINESS_DIRECTION_REQUESTS":         "directions",
}

// AccountMetrics implements social.AccountAnalyst with the sums of the last
// 30 days and the number of reviews.
func (Provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	q := url.Values{}
	for name := range dailyMetrics {
		q.Add("dailyMetrics", name)
	}
	end := time.Now().UTC()
	for key, day := range map[string]time.Time{"start_date": end.AddDate(0, 0, -30), "end_date": end} {
		q.Set("dailyRange."+key+".year", strconv.Itoa(day.Year()))
		q.Set("dailyRange."+key+".month", strconv.Itoa(int(day.Month())))
		q.Set("dailyRange."+key+".day", strconv.Itoa(day.Day()))
	}
	var res struct {
		Series []struct {
			Metrics []struct {
				Name   string `json:"dailyMetric"`
				Series struct {
					// Google leaves value out on days without activity.
					Values []struct {
						Value int64 `json:"value,string"`
					} `json:"datedValues"`
				} `json:"timeSeries"`
			} `json:"dailyMetricTimeSeries"`
		} `json:"multiDailyMetricTimeSeries"`
	}
	err := call(ctx, a, social.Request{URL: performance + a.ExternalID + ":fetchMultiDailyMetricsTimeSeries", Query: q}, &res)
	if err != nil {
		return nil, err
	}
	m := social.Metrics{}
	for _, s := range res.Series {
		for _, d := range s.Metrics {
			name, ok := dailyMetrics[d.Name]
			if !ok || len(d.Series.Values) == 0 {
				continue
			}
			for _, v := range d.Series.Values {
				m[name] += v.Value
			}
		}
	}
	var page reviewPage
	err = call(ctx, a, social.Request{URL: parent(a) + "/reviews", Query: url.Values{"pageSize": {"1"}}}, &page)
	if err != nil && social.KindOf(err) != social.Invalid { // unverified locations have no reviews
		return nil, err
	}
	if page.Total != nil {
		m["reviews"] = *page.Total
	}
	return m, nil
}
