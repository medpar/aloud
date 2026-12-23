package pinterest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/socialtest"
)

const (
	host       = "api.pinterest.com/v5"
	pinsRoute  = "POST " + host + "/pins"
	listRoute  = "GET " + host + "/pins"
	mediaRoute = "POST " + host + "/media"
	pollRoute  = "GET " + host + "/media/12345"
	s3Route    = "POST pinterest-media-upload.s3-accelerate.amazonaws.com/"
	tokenRoute = "POST " + host + "/oauth/token"
	userRoute  = "GET " + host + "/user_account"

	created = `{"id":"813744226420795884","created_at":"2026-12-01T10:00:00","board_id":"549755885175","title":"T"}`
	onePin  = `{"id":"813744226420795884","created_at":"2026-12-01T10:00:00","title":"Soup","description":"Hot","media":{"media_type":"image","images":{
		"600x":{"width":600,"height":900,"url":"https://i.pinimg.com/600x/0d.jpg"}}},"pin_metrics":{"90d":{"pin_click":1,"impression":2,"clickthrough":0},
		"lifetime_metrics":{"pin_click":7,"impression":20,"clickthrough":3,"reaction":10,"comment":2}}}`
)

func fake(t *testing.T) *socialtest.Fake {
	every, most := pollEvery, pollMax
	pollEvery, pollMax = 0, 20*time.Millisecond
	t.Cleanup(func() { pollEvery, pollMax = every, most })
	f := socialtest.NewFake(t)
	f.JSON(pinsRoute, 201, created)
	f.JSON(mediaRoute, 201, `{"media_id":"12345","media_type":"video","upload_url":"https://pinterest-media-upload.s3-accelerate.amazonaws.com/",
		"upload_parameters":{"x-amz-date":"20260127T185143Z","key":"uploads/abc","policy":"eyJ","Content-Type":"multipart/form-data"}}`)
	f.JSON(s3Route, 204, "")
	f.JSON(pollRoute, 200, `{"media_id":"12345","media_type":"video","status":"succeeded"}`)
	return f
}

func account() *social.Account {
	return &social.Account{ID: "acc", Platform: id, ExternalID: "2783136121146311751", Username: "ana",
		Token: social.Token{Access: "pina_1", Refresh: "pinr_1"}, App: map[string]string{"client_id": "cid", "client_secret": "sec"}}
}

func post(media ...social.Media) *social.Post {
	p := socialtest.Post("A soup", media...)
	p.Options["board"] = "549755885175"
	return p
}

func sent(t *testing.T, f *socialtest.Fake) (body, source map[string]any) {
	t.Helper()
	if err := json.Unmarshal([]byte(f.Last(pinsRoute).Body), &body); err != nil {
		t.Fatal(err)
	}
	return body, body["media_source"].(map[string]any)
}

func TestPublishImage(t *testing.T) {
	f := fake(t)
	p := post(socialtest.File(t, social.Image, "image/jpeg", 9))
	p.Media[0].Alt = "A bowl"
	p.Options["title"], p.Options["link"], p.Options["ai_modified"] = "Soup", "https://example.com/soup", true
	out, err := Provider{}.Publish(t.Context(), account(), p)
	if err != nil || out.ID != "813744226420795884" || out.URL != "https://www.pinterest.com/pin/813744226420795884/" {
		t.Fatalf("%+v, %v", out, err)
	}
	body, src := sent(t, f)
	if body["board_id"] != "549755885175" || body["title"] != "Soup" || body["description"] != "A soup" || body["alt_text"] != "A bowl" || body["link"] != "https://example.com/soup" {
		t.Errorf("body %v", body)
	}
	if fmt.Sprint(body["ai_disclosures"]) != "map[values:[AI_MODIFIED]]" {
		t.Errorf("disclosures %v", body["ai_disclosures"])
	}
	if src["source_type"] != "image_base64" || src["content_type"] != "image/jpeg" || src["data"] != base64.StdEncoding.EncodeToString(make([]byte, 9)) {
		t.Errorf("source %v", src)
	}
	if _, err := (Provider{}).Publish(t.Context(), account(), p); err != nil || f.Count(pinsRoute) != 1 {
		t.Errorf("a second run made %d Pins, %v", f.Count(pinsRoute), err)
	}
}

func TestPublishCarousel(t *testing.T) {
	f := fake(t)
	img := socialtest.File(t, social.Image, "image/png", 5)
	if _, err := (Provider{}).Publish(t.Context(), account(), post(img, img, img)); err != nil {
		t.Fatal(err)
	}
	if _, src := sent(t, f); src["source_type"] != "multiple_image_base64" || len(src["items"].([]any)) != 3 {
		t.Errorf("source %v", src)
	}
}

func TestPublishVideo(t *testing.T) {
	f := fake(t)
	p := post(socialtest.File(t, social.Video, "video/mp4", 500))
	p.Options["cover_seconds"] = 3.0
	if _, err := (Provider{}).Publish(t.Context(), account(), p); err != nil {
		t.Fatal(err)
	}
	up := f.Last(s3Route)
	if up.Header.Get("Authorization") != "" {
		t.Error("the Pinterest token was sent to S3")
	}
	if i, j := strings.Index(up.Body, `name="policy"`), strings.Index(up.Body, `name="file"`); i < 0 || j < i {
		t.Error("the file must come after the upload parameters")
	}
	if _, src := sent(t, f); src["source_type"] != "video_id" || src["media_id"] != "12345" || src["cover_image_key_frame_time"] != 3.0 {
		t.Errorf("source %v", src)
	}

	p = post(socialtest.File(t, social.Video, "video/mp4", 500))
	p.Media[0].Cover = socialtest.File(t, social.Image, "image/jpeg", 1).Path
	if err := os.WriteFile(p.Media[0].Cover, []byte("\xff\xd8\xff\xe0cover"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (Provider{}).Publish(t.Context(), account(), p); err != nil {
		t.Fatal(err)
	}
	if _, src := sent(t, f); src["cover_image_content_type"] != "image/jpeg" || src["cover_image_data"] == nil {
		t.Errorf("source %v", src)
	}
}

func TestResumeVideo(t *testing.T) {
	f := fake(t)
	f.JSON(pollRoute, 200, `{"media_id":"12345","media_type":"video","status":"processing"}`)
	p := post(socialtest.File(t, social.Video, "video/mp4", 500))
	if _, err := (Provider{}).Publish(t.Context(), account(), p); social.KindOf(err) != social.Transient || f.Count(pinsRoute) != 0 {
		t.Fatalf("a video in process gave %v", err)
	}
	f.JSON(pollRoute, 200, `{"media_id":"12345","media_type":"video","status":"succeeded"}`)
	if _, err := (Provider{}).Publish(t.Context(), account(), p); err != nil || f.Count(s3Route) != 1 || f.Count(pinsRoute) != 1 {
		t.Errorf("%d uploads, %d Pins, %v", f.Count(s3Route), f.Count(pinsRoute), err)
	}

	f.JSON(pollRoute, 200, `{"media_id":"12345","media_type":"video","status":"failed"}`)
	p = post(socialtest.File(t, social.Video, "video/mp4", 500))
	if _, err := (Provider{}).Publish(t.Context(), account(), p); social.KindOf(err) != social.Invalid || p.State[stateMedia] != "" {
		t.Errorf("a failed video gave %v and kept %q", err, p.State[stateMedia])
	}
}

func TestErrors(t *testing.T) {
	img := socialtest.File(t, social.Image, "image/jpeg", 9)
	for _, c := range []struct {
		status int
		body   string
		kind   social.Kind
		text   string
	}{
		{401, `{"code":2,"message":"Authentication failed."}`, social.Auth, "Reconnect"},
		{403, `{"code":29,"message":"You are not permitted to access that resource. Apps with Trial access may not create Pins in production"}`, social.Invalid, "trial access"},
		{403, `{"code":3,"message":"Your application consumer type is not supported, please contact support."}`, social.Invalid, "approved"},
		{403, `{"code":0,"message":"PINNER_DATA_ACCESS_DENIED"}`, social.Invalid, "business account"},
		{429, `{"code":8,"message":"You have exceeded your rate limit. Try again later."}`, social.RateLimit, "1,000"},
		{400, `{"code":1,"message":"Invalid board."}`, social.Invalid, "Invalid board."},
		{500, `{"code":0,"message":"Oops"}`, social.Uncertain, "problem"},
	} {
		f := fake(t)
		f.JSON(pinsRoute, c.status, c.body)
		_, err := Provider{}.Publish(t.Context(), account(), post(img))
		if social.KindOf(err) != c.kind || !strings.Contains(err.Error(), c.text) {
			t.Errorf("%s: %v (%s)", c.body, err, social.KindOf(err))
		}
	}
	fake(t)
	for name, p := range map[string]*social.Post{
		"no board": socialtest.Post("x", img),
		"no media": post(),
		"title":    {Text: "x", Media: []social.Media{img}, Options: social.Options{"board": "1", "title": strings.Repeat("a", 101)}},
	} {
		if _, err := (Provider{}).Publish(t.Context(), account(), p); social.KindOf(err) != social.Invalid {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSandbox(t *testing.T) {
	f := fake(t)
	f.JSON("POST api-sandbox.pinterest.com/v5/pins", 201, created)
	a := account()
	a.App["sandbox"] = "true"
	if _, err := (Provider{}).Publish(t.Context(), a, post(socialtest.File(t, social.Image, "image/jpeg", 9))); err != nil || f.Count(pinsRoute) != 0 {
		t.Error(err)
	}
}

func TestOAuth(t *testing.T) {
	r := social.AuthRequest{App: account().App, Redirect: "https://vocero.test/cb", State: "st", Verifier: "v"}
	link, err := Provider{}.AuthURL(t.Context(), r)
	u, _ := url.Parse(link)
	if q := u.Query(); err != nil || q.Get("state") != "st" || q.Get("client_id") != "cid" || !strings.Contains(q.Get("scope"), "pins:write") {
		t.Errorf("%s, %v", link, err)
	}
	f := fake(t)
	f.JSON(tokenRoute, 200, `{"access_token":"pina_1","refresh_token":"pinr_1","response_type":"authorization_code","token_type":"bearer","expires_in":2592000,
		"refresh_token_expires_in":5184000,"scope":"boards:read boards:write pins:read pins:write user_accounts:read"}`)
	f.JSON(userRoute, 200, `{"id":"2783136121146311751","username":"ana","account_type":"BUSINESS","business_name":"Ana's kitchen","profile_image":"https://i.pinimg.com/a.jpg"}`)
	accs, err := Provider{}.Exchange(t.Context(), r, url.Values{"code": {"c"}})
	if err != nil || len(accs) != 1 {
		t.Fatalf("%v, %v", accs, err)
	}
	if a := accs[0]; a.ExternalID != "2783136121146311751" || a.Name != "Ana's kitchen" || a.URL != "https://www.pinterest.com/ana/" || len(a.Token.Scopes) != 5 {
		t.Errorf("account %+v", a)
	}
	if name, pass, ok := basicAuth(f.Last(tokenRoute).Header); !ok || name != "cid" || pass != "sec" {
		t.Error("the app credentials were not sent with basic authentication")
	}
	if _, err = (Provider{}).Exchange(t.Context(), r, url.Values{}); social.KindOf(err) != social.Auth {
		t.Errorf("a declined consent gave %v", err)
	}
}

func basicAuth(h http.Header) (string, string, bool) {
	r := http.Request{Header: h}
	return r.BasicAuth()
}

func TestRefresh(t *testing.T) {
	f := fake(t)
	f.JSON(tokenRoute, 200, `{"access_token":"pina_2","refresh_token":"pinr_2","expires_in":2592000,"scope":"pins:read"}`)
	tok, err := Provider{}.Refresh(t.Context(), account())
	if err != nil || tok.Access != "pina_2" || tok.Refresh != "pinr_2" || tok.ExpiresAt.IsZero() {
		t.Errorf("%+v, %v", tok, err)
	}
	f.JSON(tokenRoute, 400, `{"code":1,"message":"Invalid refresh token"}`)
	if _, err = (Provider{}).Refresh(t.Context(), account()); social.KindOf(err) != social.Auth {
		t.Errorf("a dead refresh token gave %v", err)
	}
}

func TestChoices(t *testing.T) {
	f := fake(t)
	f.On("GET "+host+"/boards", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("bookmark") == "" {
			fmt.Fprint(w, `{"items":[],"bookmark":"next"}`)
			return
		}
		fmt.Fprint(w, `{"items":[{"id":"1","name":"Recipes","privacy":"PUBLIC"},{"id":"2","name":"Gift ideas","privacy":"SECRET"}],"bookmark":null}`)
	})
	got, err := Provider{}.Choices(t.Context(), account(), "board", "")
	if err != nil || len(got) != 2 || got[1] != (social.Choice{Value: "2", Label: "Gift ideas (secret)"}) {
		t.Errorf("%v, %v", got, err)
	}
}

func TestDeleteAndEdit(t *testing.T) {
	f := fake(t)
	f.JSON("DELETE "+host+"/pins/1", 204, "")
	if err := (Provider{}).Delete(t.Context(), account(), "1"); err != nil {
		t.Error(err)
	}
	f.JSON("DELETE "+host+"/pins/1", 404, `{"code":50,"message":"Pin not found."}`)
	if err := (Provider{}).Delete(t.Context(), account(), "1"); err != nil {
		t.Errorf("deleting twice gave %v", err)
	}
	f.JSON("PATCH "+host+"/pins/1", 200, created)
	if err := (Provider{}).Edit(t.Context(), account(), "1", "new"); err != nil || f.Last("PATCH "+host+"/pins/1").Body != `{"description":"new"}` {
		t.Error(err)
	}
	f.JSON("PATCH "+host+"/pins/1", 403, `{"code":29,"message":"You are not permitted to access that resource."}`)
	if err := (Provider{}).Edit(t.Context(), account(), "1", "new"); social.KindOf(err) != social.Unsupported {
		t.Errorf("an app without edit access gave %v", err)
	}
}

func TestPostMetrics(t *testing.T) {
	f := fake(t)
	f.JSON(listRoute, 200, `{"items":[`+onePin+`],"bookmark":null}`)
	f.JSON("GET "+host+"/pins/1", 200, `{"id":"1","pin_metrics":{"lifetime_metrics":{"impression":4}}}`)
	f.JSON("GET "+host+"/pins/2", 404, `{"code":50,"message":"Pin not found."}`)
	got, err := Provider{}.PostMetrics(t.Context(), account(), []string{"813744226420795884", "1", "2"})
	if err != nil || len(got) != 2 || got["1"][social.Impressions] != 4 {
		t.Fatalf("%v, %v", got, err)
	}
	m := got["813744226420795884"]
	if _, reported := m[social.Saves]; reported || m[social.Impressions] != 20 || m[social.Likes] != 10 || m[social.Comments] != 2 || m[social.Clicks] != 3 || m["pin_clicks"] != 7 {
		t.Errorf("metrics %v", m)
	}
}

func TestAccountMetrics(t *testing.T) {
	f := fake(t)
	f.JSON(userRoute, 200, `{"id":"1","username":"ana","follower_count":10,"following_count":8,"pin_count":63,"monthly_views":163}`)
	f.JSON(userRoute+"/analytics", 200, `{"all":{"summary_metrics":{"IMPRESSION":240,"SAVE":20,"OUTBOUND_CLICK":5},"daily_metrics":[]}}`)
	m, err := Provider{}.AccountMetrics(t.Context(), account())
	if err != nil || m[social.Followers] != 10 || m[social.Posts] != 63 || m[social.Impressions] != 240 || m[social.Clicks] != 5 {
		t.Errorf("%v, %v", m, err)
	}
	f.JSON(userRoute+"/analytics", 403, `{"code":7,"message":"Not allowed."}`)
	m, err = Provider{}.AccountMetrics(t.Context(), account())
	if _, reported := m[social.Impressions]; err != nil || reported || m[social.Followers] != 10 {
		t.Errorf("%v, %v", m, err)
	}
}

func TestRecentPosts(t *testing.T) {
	f := fake(t)
	f.JSON(listRoute, 200, `{"items":[`+onePin+`,{"id":"2","created_at":"2025-01-01T10:00:00"}],"bookmark":null}`)
	got, err := Provider{}.RecentPosts(t.Context(), account(), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 20)
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	if p := got[0]; p.Text != "Soup\n\nHot" || p.Image != "https://i.pinimg.com/600x/0d.jpg" || p.Stats[social.Impressions] != 20 || p.At.Day() != 1 {
		t.Errorf("post %+v", p)
	}
}
