package googlebusiness

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/socialtest"
)

const (
	place       = "mybusiness.googleapis.com/v4/accounts/100/locations/200"
	postName    = "accounts/100/locations/200/localPosts/300"
	createRoute = "POST " + place + "/localPosts"
	getRoute    = "GET " + place + "/localPosts/300"
	reviewRoute = "GET " + place + "/reviews"

	live = `{"name":"` + postName + `","languageCode":"es","summary":"Hello","state":"LIVE","createTime":"2026-12-01T10:00:00Z",
		"searchUrl":"https://local.google.com/place?id=1&use=posts&lpsid=2","topicType":"STANDARD","media":[{"mediaFormat":"PHOTO","googleUrl":"https://lh3.test/p.jpg"}]}`
)

func fake(t *testing.T) *socialtest.Fake {
	every, most := pollEvery, pollMax
	pollEvery, pollMax = 0, 10*time.Millisecond
	t.Cleanup(func() { pollEvery, pollMax = every, most })
	f := socialtest.NewFake(t)
	f.JSON(createRoute, 200, strings.Replace(live, "LIVE", "PROCESSING", 1))
	f.JSON(getRoute, 200, live)
	return f
}

func account() *social.Account {
	return &social.Account{ID: "acc", Platform: id, ExternalID: "200", Name: "Café", URL: "https://maps.google.com/?cid=1",
		Token: social.Token{Access: "ya29.a", Refresh: "1//r"}, Meta: map[string]string{"account": "accounts/100", "language": "es"},
		App: map[string]string{"client_id": "cid", "client_secret": "sec"}}
}

func sent(t *testing.T, f *socialtest.Fake) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(f.Last(createRoute).Body), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPublishText(t *testing.T) {
	f := fake(t)
	p := socialtest.Post("Hello")
	p.Options["button"], p.Options["button_url"] = "ORDER", "https://example.com/order"
	out, err := Provider{}.Publish(t.Context(), account(), p)
	if err != nil || out.ID != postName || !strings.HasPrefix(out.URL, "https://local.google.com/") || len(out.Warnings) != 0 {
		t.Fatalf("%+v, %v", out, err)
	}
	body := sent(t, f)
	if body["topicType"] != "STANDARD" || body["summary"] != "Hello" || body["languageCode"] != "es" ||
		fmt.Sprint(body["callToAction"]) != "map[actionType:ORDER url:https://example.com/order]" {
		t.Errorf("body %v", body)
	}
}

func TestPublishPhoto(t *testing.T) {
	f := fake(t)
	p := socialtest.Post("", socialtest.File(t, social.Image, "image/jpeg", 10))
	p.Options["button"] = "CALL"
	if _, err := (Provider{}).Publish(t.Context(), account(), p); err != nil {
		t.Fatal(err)
	}
	body := sent(t, f)
	if fmt.Sprint(body["media"]) != "[map[mediaFormat:PHOTO sourceUrl:https://vocero.test/m/med_1]]" || fmt.Sprint(body["callToAction"]) != "map[actionType:CALL]" {
		t.Errorf("body %v", body)
	}
	p = socialtest.Post("x", socialtest.File(t, social.Image, "image/jpeg", 10))
	p.Media[0].URL = ""
	if _, err := (Provider{}).Publish(t.Context(), account(), p); social.KindOf(err) != social.Invalid {
		t.Errorf("a photo without a public address gave %v", err)
	}
}

func TestPublishOffer(t *testing.T) {
	f := fake(t)
	p := socialtest.Post("Two for one")
	p.Options = social.Options{"topic": "offer", "event_title": "Soup week", "start": "2026-12-28", "end": "2026-12-31", "coupon": "SOUP"}
	if _, err := (Provider{}).Publish(t.Context(), account(), p); err != nil {
		t.Fatal(err)
	}
	body := sent(t, f)
	want := `{"schedule":{"endDate":{"day":31,"month":12,"year":2026},"endTime":{"hours":23,"minutes":59,"nanos":0,"seconds":0},` +
		`"startDate":{"day":28,"month":12,"year":2026},"startTime":{"hours":0,"minutes":0,"nanos":0,"seconds":0}},"title":"Soup week"}`
	if got, _ := json.Marshal(body["event"]); string(got) != want || body["topicType"] != "OFFER" || fmt.Sprint(body["offer"]) != "map[couponCode:SOUP]" {
		t.Errorf("body %v", body)
	}
}

func TestBadInput(t *testing.T) {
	fake(t)
	for name, o := range map[string]social.Options{
		"no title":    {"topic": "event", "start": "2026-12-28", "end": "2026-12-29"},
		"no start":    {"topic": "event", "event_title": "x", "end": "2026-12-29"},
		"backwards":   {"topic": "event", "event_title": "x", "start": "2026-12-29 10:00", "end": "2026-12-28T09:00"},
		"no link":     {"button": "SHOP"},
		"wrong topic": {"topic": "alert"},
	} {
		p := socialtest.Post("x")
		p.Options = o
		if _, err := (Provider{}).Publish(t.Context(), account(), p); social.KindOf(err) != social.Invalid {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestResumeAndReject(t *testing.T) {
	f := fake(t)
	f.JSON(getRoute, 503, `{"error":{"code":503,"message":"The service is currently unavailable.","status":"UNAVAILABLE"}}`)
	p := socialtest.Post("Hello")
	if _, err := (Provider{}).Publish(t.Context(), account(), p); social.KindOf(err) != social.Transient {
		t.Fatalf("a failed check gave %v", err)
	}
	f.JSON(getRoute, 200, strings.Replace(live, "LIVE", "PROCESSING", 1))
	out, err := Provider{}.Publish(t.Context(), account(), p)
	if err != nil || len(out.Warnings) != 1 || f.Count(createRoute) != 1 {
		t.Errorf("%+v, %v, %d posts", out, err, f.Count(createRoute))
	}
	f.JSON(getRoute, 403, `{"error":{"code":403,"message":"The caller does not have permission","status":"PERMISSION_DENIED"}}`)
	if out, err := (Provider{}).Publish(t.Context(), account(), p); err != nil || out.ID != postName || len(out.Warnings) != 1 {
		t.Errorf("an unreadable post gave %+v, %v", out, err)
	}
	f.JSON(getRoute, 200, strings.Replace(live, "LIVE", "REJECTED", 1))
	if _, err := (Provider{}).Publish(t.Context(), account(), p); social.KindOf(err) != social.Invalid || p.State[statePost] != "" {
		t.Errorf("a rejected post gave %v and kept %q", err, p.State[statePost])
	}
}

func TestErrors(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		kind   social.Kind
		text   string
	}{
		{401, `{"error":{"code":401,"message":"Request had invalid authentication credentials.","status":"UNAUTHENTICATED"}}`, social.Auth, "Reconnect"},
		{429, `{"error":{"code":429,"message":"Quota exceeded","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","metadata":{"quota_limit_value":"0"}}]}}`,
			social.Invalid, accessForm},
		{429, `{"error":{"code":429,"message":"Quota exceeded","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","metadata":{"quota_limit_value":"300"}}]}}`,
			social.RateLimit, "quota"},
		{400, `{"error":{"code":400,"message":"Request contains an invalid argument.","status":"INVALID_ARGUMENT","details":[{"errorDetails":[{"code":3,"field":"summary","message":"Too long."}]}]}}`,
			social.Invalid, "Too long."},
		{500, `{"error":{"code":500,"message":"Internal error encountered.","status":"INTERNAL"}}`, social.Uncertain, "problem"},
	} {
		f := fake(t)
		f.JSON(createRoute, c.status, c.body)
		_, err := Provider{}.Publish(t.Context(), account(), socialtest.Post("Hello"))
		var e *social.Error
		if !errors.As(err, &e) || e.Kind != c.kind || !strings.Contains(e.Error(), c.text) {
			t.Errorf("%s: %+v", c.body, e)
		}
	}
}

func TestExchangeListsLocations(t *testing.T) {
	f := fake(t)
	f.JSON("POST oauth2.googleapis.com/token", 200, `{"access_token":"ya29.a","expires_in":3599,"refresh_token":"1//r","scope":"`+scope+`","token_type":"Bearer"}`)
	f.JSON("GET mybusinessaccountmanagement.googleapis.com/v1/accounts", 200, `{"accounts":[{"name":"accounts/100","accountName":"Ana","type":"PERSONAL"},{"name":"accounts/101","accountName":"Group","type":"LOCATION_GROUP"}]}`)
	info := "GET mybusinessbusinessinformation.googleapis.com/v1/accounts/"
	first := `{"name":"locations/200","title":"Café","languageCode":"es","storefrontAddress":{"addressLines":["Calle 1"],"locality":"Madrid"},"metadata":{"mapsUri":"https://maps.google.com/?cid=1"}}`
	f.JSON(info+"100/locations", 200, `{"locations":[`+first+`]}`)
	f.On(info+"101/locations", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pageToken") == "" {
			fmt.Fprint(w, `{"locations":[`+first+`],"nextPageToken":"n"}`)
			return
		}
		fmt.Fprint(w, `{"locations":[{"name":"locations/201","title":"Café","storefrontAddress":{"locality":"Sevilla"}}]}`)
	})
	r := social.AuthRequest{App: account().App, Redirect: "https://vocero.test/cb", State: "st", Verifier: "v"}
	accs, err := Provider{}.Exchange(t.Context(), r, url.Values{"code": {"c"}})
	if err != nil || len(accs) != 2 {
		t.Fatalf("%+v, %v", accs, err)
	}
	if a := accs[0]; a.ExternalID != "200" || a.Name != "Café (Calle 1, Madrid)" || a.Meta["account"] != "accounts/100" || a.URL == "" || a.Token.Refresh != "1//r" {
		t.Errorf("first %+v", a)
	}
	if a := accs[1]; a.ExternalID != "201" || a.Name != "Café (Sevilla)" || a.Meta["account"] != "accounts/101" {
		t.Errorf("second %+v", a)
	}
	link, err := Provider{}.AuthURL(t.Context(), r)
	if err != nil || !strings.Contains(link, url.QueryEscape(scope)) {
		t.Errorf("%s, %v", link, err)
	}
	if tok, err := (Provider{}).Refresh(t.Context(), account()); err != nil || tok.Access != "ya29.a" {
		t.Errorf("%+v, %v", tok, err)
	}
}

func TestEditAndDelete(t *testing.T) {
	f := fake(t)
	f.JSON("PATCH "+place+"/localPosts/300", 200, live)
	if err := (Provider{}).Edit(t.Context(), account(), postName, "New"); err != nil {
		t.Error(err)
	}
	if c := f.Last("PATCH " + place + "/localPosts/300"); c.Query.Get("updateMask") != "summary" || c.Body != `{"summary":"New"}` {
		t.Errorf("edit %+v", c)
	}
	f.JSON("DELETE "+place+"/localPosts/300", 200, `{}`)
	if err := (Provider{}).Delete(t.Context(), account(), postName); err != nil {
		t.Error(err)
	}
}

func TestReviews(t *testing.T) {
	f := fake(t)
	f.JSON(reviewRoute, 200, `{"reviews":[
		{"name":"accounts/100/locations/200/reviews/r1","reviewId":"r1","reviewer":{"profilePhotoUrl":"https://lh3.test/a.jpg","displayName":"Bo"},"starRating":"FOUR","comment":"Good soup",
		 "createTime":"2026-12-02T10:00:00Z","updateTime":"2026-12-03T10:00:00Z","reviewReply":{"comment":"Thanks","updateTime":"2026-12-03T11:00:00Z"}},
		{"name":"accounts/100/locations/200/reviews/r0","reviewId":"r0","starRating":"ONE","createTime":"2025-01-01T10:00:00Z","updateTime":"2025-01-01T10:00:00Z"}],
		"averageRating":4.5,"totalReviewCount":2,"nextPageToken":"n"}`)
	got, err := Provider{}.Reviews(t.Context(), account(), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(got) != 1 || f.Count(reviewRoute) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	if r := got[0]; r.Rating != 4 || r.Author.Name != "Bo" || r.Text != "Good soup" || r.Reply != "Thanks" || r.At.Day() != 2 {
		t.Errorf("review %+v", r)
	}
	reply := "PUT " + place + "/reviews/r1/reply"
	f.JSON(reply, 200, `{"comment":"Hi","updateTime":"2026-12-03T11:00:00Z"}`)
	if err := (Provider{}).ReplyReview(t.Context(), account(), got[0].ID, "Hi"); err != nil || f.Last(reply).Body != `{"comment":"Hi"}` {
		t.Error(err)
	}
	if err := (Provider{}).ReplyReview(t.Context(), account(), got[0].ID, strings.Repeat("é", 2049)); social.KindOf(err) != social.Invalid {
		t.Errorf("a long reply gave %v", err)
	}
}

func TestAccountMetrics(t *testing.T) {
	f := fake(t)
	route := "GET businessprofileperformance.googleapis.com/v1/locations/200:fetchMultiDailyMetricsTimeSeries"
	series := func(name, values string) string {
		return `{"dailyMetric":"` + name + `","timeSeries":{"datedValues":[` + values + `]}}`
	}
	f.JSON(route, 200, `{"multiDailyMetricTimeSeries":[{"dailyMetricTimeSeries":[`+
		series("BUSINESS_IMPRESSIONS_MOBILE_MAPS", `{"date":{"year":2026,"month":12,"day":1},"value":"5"},{"date":{"year":2026,"month":12,"day":2}}`)+`,`+
		series("BUSINESS_IMPRESSIONS_DESKTOP_SEARCH", `{"date":{"year":2026,"month":12,"day":1},"value":"7"}`)+`,`+
		series("CALL_CLICKS", `{"date":{"year":2026,"month":12,"day":1},"value":"2"}`)+`]}]}`)
	f.JSON(reviewRoute, 200, `{"reviews":[],"averageRating":4.5,"totalReviewCount":31}`)
	m, err := Provider{}.AccountMetrics(t.Context(), account())
	if _, reported := m[social.Clicks]; err != nil || reported || m[social.Impressions] != 12 || m["calls"] != 2 || m["reviews"] != 31 {
		t.Errorf("%v, %v", m, err)
	}
	if q := f.Last(route).Query; len(q["dailyMetrics"]) != 7 || q.Get("dailyRange.start_date.year") == "" || q.Get("dailyRange.end_date.day") == "" {
		t.Errorf("query %v", q)
	}
}

func TestRecentPosts(t *testing.T) {
	f := fake(t)
	f.JSON("GET "+place+"/localPosts", 200, `{"localPosts":[`+live+`,{"name":"accounts/100/locations/200/localPosts/1","state":"LIVE","createTime":"2024-01-01T10:00:00Z"}]}`)
	got, err := Provider{}.RecentPosts(t.Context(), account(), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 10)
	if err != nil || len(got) != 1 || got[0].ID != postName || got[0].Text != "Hello" || got[0].Image != "https://lh3.test/p.jpg" {
		t.Errorf("%+v, %v", got, err)
	}
}
