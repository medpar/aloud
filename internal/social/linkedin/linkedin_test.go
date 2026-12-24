package linkedin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/socialtest"
)

const (
	posts    = "POST api.linkedin.com/rest/posts"
	share    = "urn:li:share:6844785523593134080"
	activity = "urn:li:activity:6631349431612559360"
	parent   = "urn:li:comment:(" + activity + ",6636062862760562688)"
	reply    = "urn:li:comment:(" + activity + ",6850752781414875136)"
	page     = "urn:li:organization:2414183"
	person   = "urn:li:person:782bbtaQ"
	comments = "api.linkedin.com/rest/socialActions/" + share + "/comments"
)

var ctx = context.Background()

func member1() *social.Account {
	return &social.Account{ExternalID: person, Name: "John Doe", Token: social.Token{Access: "tok"}, Meta: map[string]string{"kind": "person"},
		App: map[string]string{"client_id": "cid", "client_secret": "sec"}}
}

func org() *social.Account {
	return &social.Account{ExternalID: page, Name: "DevtestCo", Token: social.Token{Access: "tok"}, Meta: map[string]string{"kind": "organization"},
		App: map[string]string{"client_id": "cid", "client_secret": "sec", "product": "community"}}
}

// created answers like LinkedIn does to a new post: only a header.
func created(f *socialtest.Fake) {
	f.On(posts, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("x-restli-id", share)
		w.WriteHeader(201)
	})
}

func same(t *testing.T, got, want any) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Fatalf("got  %s\nwant %s", g, w)
	}
}

func kind(t *testing.T, err error, want social.Kind) {
	t.Helper()
	if err == nil || social.KindOf(err) != want {
		t.Fatalf("got %v (%s), want kind %s", err, social.KindOf(err), want)
	}
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// sent returns the body of the last post.
func sent(t *testing.T, f *socialtest.Fake) (body struct {
	Author, Commentary, Visibility string
	IsReshareDisabledByAuthor      bool
	Content                        map[string]any
}) {
	t.Helper()
	ok(t, json.Unmarshal([]byte(f.Last(posts).Body), &body))
	return
}

func TestText(t *testing.T) {
	f := socialtest.NewFake(t)
	created(f)
	p := socialtest.Post("Hello (world) #GoLang @[DevtestCo](urn:li:organization:2414183)")
	p.Options = social.Options{"visibility": "LOGGED_IN", "no_reshares": true}
	out, err := provider{}.Publish(ctx, member1(), p)
	ok(t, err)
	same(t, out, social.Published{ID: share, URL: "https://www.linkedin.com/feed/update/" + share + "/"})
	c := f.Last(posts)
	if c.Header.Get("Linkedin-Version") != version || c.Header.Get("X-Restli-Protocol-Version") != "2.0.0" || c.Header.Get("Authorization") != "Bearer tok" {
		t.Fatal(c.Header)
	}
	b := sent(t, f)
	if b.Author != person || b.Visibility != "LOGGED_IN" || !b.IsReshareDisabledByAuthor || b.Content != nil {
		t.Fatal(c.Body)
	}
	same(t, b.Commentary, `Hello \(world\) {hashtag|\#|GoLang} @[DevtestCo](urn:li:organization:2414183)`)
}

func TestLittleText(t *testing.T) {
	for in, want := range map[string]string{
		"* Point_1 <b> ~ {x} a|b \\": `\* Point\_1 \<b\> \~ \{x\} a\|b \\`,
		"#uno #dos":                  `{hashtag|\#|uno} {hashtag|\#|dos}`,
		"(#año_nuevo) C# #1":         `\({hashtag|\#|año\_nuevo}\) C\# \#1`,
		"https://a.dev/p_1#top":      `https://a.dev/p\_1\#top`,
		"me@a.dev @[x] (y)":          `me\@a.dev \@\[x\] \(y\)`,
	} {
		if got := format(in); got != want {
			t.Errorf("format(%q) = %s, want %s", in, got, want)
		}
		if back := plain(format(in)); back != in {
			t.Errorf("plain gives %q for %q", back, in)
		}
	}
	same(t, plain(`Hi @[Dev\(test\)](urn:li:organization:1) {hashtag|#|go}`), "Hi @Dev(test) #go")
}

func TestCommentMentions(t *testing.T) {
	same(t, message("Hi 👋 @[Dunder Mifflin](urn:li:organization:2414183) #go"), map[string]any{"text": "Hi 👋 Dunder Mifflin #go", "attributes": []any{
		map[string]any{"start": 6, "length": 14, "value": map[string]any{"organization": map[string]any{"organization": "urn:li:organization:2414183"}}}}})
}

func images(f *socialtest.Fake) {
	n := 0
	f.On("POST api.linkedin.com/rest/images", func(w http.ResponseWriter, _ *http.Request) {
		n++
		id := string(rune('0' + n))
		_, _ = w.Write([]byte(`{"value":{"uploadUrlExpiresAt":1650567510704,"uploadUrl":"https://www.linkedin.com/dms-uploads/` + id + `?ca=vector","image":"urn:li:image:` + id + `"}}`))
	})
	for _, id := range []string{"1", "2"} {
		f.JSON("PUT www.linkedin.com/dms-uploads/"+id, 201, "")
	}
}

func TestImages(t *testing.T) {
	f := socialtest.NewFake(t)
	created(f)
	images(f)
	a, b := socialtest.File(t, social.Image, "image/jpeg", 2000), socialtest.File(t, social.Image, "image/png", 10)
	a.Alt = "A cat"
	_, err := provider{}.Publish(ctx, org(), socialtest.Post("Two", a, b))
	ok(t, err)
	same(t, sent(t, f).Content, map[string]any{"multiImage": map[string]any{"images": []any{map[string]any{"id": "urn:li:image:1", "altText": "A cat"}, map[string]any{"id": "urn:li:image:2"}}}})
	init := f.Last("POST api.linkedin.com/rest/images")
	same(t, init.Body, `{"initializeUploadRequest":{"owner":"`+page+`"}}`)
	if put := f.Last("PUT www.linkedin.com/dms-uploads/1"); len(put.Body) != 2000 || init.Query.Get("action") != "initializeUpload" {
		t.Fatal(len(put.Body), init.Query)
	}

	_, err = provider{}.Publish(ctx, org(), socialtest.Post("Mixed", a, socialtest.File(t, social.Video, "video/mp4", 10)))
	kind(t, err, social.Invalid)
}

func TestVideo(t *testing.T) {
	mediaPoll = time.Millisecond
	f := socialtest.NewFake(t)
	created(f)
	v := socialtest.File(t, social.Video, "video/mp4", 5<<20)
	v.Cover = socialtest.File(t, social.Image, "image/jpeg", 30).Path
	f.On("POST api.linkedin.com/rest/videos", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("action") == "initializeUpload" {
			_, _ = w.Write([]byte(`{"value":{"uploadUrlsExpireAt":1633234498985,"video":"urn:li:video:C55","uploadToken":"tk","thumbnailUploadUrl":"https://www.linkedin.com/dms-uploads/thumb",
				"uploadInstructions":[{"uploadUrl":"https://www.linkedin.com/dms-uploads/a","firstByte":0,"lastByte":4194303},{"uploadUrl":"https://www.linkedin.com/dms-uploads/b","firstByte":4194304,"lastByte":5242879}]}}`))
		}
	})
	part := func(route, tag string) {
		f.On("PUT www.linkedin.com/dms-uploads/"+route, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("etag", tag) })
	}
	part("a", "/ambry/1")
	part("b", "/ambry/2")
	part("thumb", "")
	checks := 0
	f.On("GET api.linkedin.com/rest/videos/urn:li:video:C55", func(w http.ResponseWriter, _ *http.Request) {
		checks++
		_, _ = w.Write([]byte(`{"id":"urn:li:video:C55","status":"` + []string{"PROCESSING", "AVAILABLE"}[min(checks, 2)-1] + `"}`))
	})
	p := socialtest.Post("Clip", v)
	p.Options = social.Options{"title": "My clip"}
	_, err := provider{}.Publish(ctx, org(), p)
	ok(t, err)
	same(t, f.Last("POST api.linkedin.com/rest/videos").Body, `{"finalizeUploadRequest":{"uploadToken":"tk","uploadedPartIds":["/ambry/1","/ambry/2"],"video":"urn:li:video:C55"}}`)
	same(t, sent(t, f).Content, map[string]any{"media": map[string]any{"id": "urn:li:video:C55", "title": "My clip"}})
	if a, b := len(f.Last("PUT www.linkedin.com/dms-uploads/a").Body), len(f.Last("PUT www.linkedin.com/dms-uploads/b").Body); a != 4<<20 || b != 1<<20 {
		t.Fatal(a, b)
	}
	if f.Last("PUT www.linkedin.com/dms-uploads/thumb").Header.Get("media-type-family") != "STILLIMAGE" || checks != 2 {
		t.Fatal(checks)
	}
}

func TestDocument(t *testing.T) {
	f := socialtest.NewFake(t)
	created(f)
	f.JSON("POST api.linkedin.com/rest/documents", 200, `{"value":{"uploadUrlExpiresAt":1650567510704,"uploadUrl":"https://www.linkedin.com/dms-uploads/doc","document":"urn:li:document:C5F"}}`)
	f.JSON("PUT www.linkedin.com/dms-uploads/doc", 201, "")
	// An app with only w_member_social may not look at the document.
	f.JSON("GET api.linkedin.com/rest/documents/urn:li:document:C5F", 403, `{"message":"Accessing this document resource is forbidden. Please check your permissions for this resource","status":403}`)
	d := socialtest.File(t, social.Document, "application/pdf", 50)
	d.Name = "Slides.pdf"
	_, err := provider{}.Publish(ctx, member1(), socialtest.Post("Deck", d))
	ok(t, err)
	same(t, sent(t, f).Content, map[string]any{"media": map[string]any{"id": "urn:li:document:C5F", "title": "Slides.pdf"}})
}

func TestBrokenFileIsSentAgain(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("POST api.linkedin.com/rest/documents", 200, `{"value":{"uploadUrl":"https://www.linkedin.com/dms-uploads/doc","document":"urn:li:document:C5F"}}`)
	f.JSON("PUT www.linkedin.com/dms-uploads/doc", 201, "")
	f.JSON("GET api.linkedin.com/rest/documents/urn:li:document:C5F", 200, `{"status":"PROCESSING_FAILED"}`)
	p := socialtest.Post("Deck", socialtest.File(t, social.Document, "application/pdf", 50))
	_, err := provider{}.Publish(ctx, org(), p)
	kind(t, err, social.Invalid)
	if p.State["media.0"] != "" || f.Count(posts) != 0 {
		t.Fatal(p.State)
	}
}

func TestLinkCardAndPoll(t *testing.T) {
	f := socialtest.NewFake(t)
	created(f)
	images(f)
	p := socialtest.Post("Read this", socialtest.File(t, social.Image, "image/jpeg", 5))
	p.Options = social.Options{"link": "https://go.dev/blog", "link_description": "News"}
	_, err := provider{}.Publish(ctx, member1(), p)
	ok(t, err)
	same(t, sent(t, f).Content, map[string]any{"article": map[string]any{"source": "https://go.dev/blog", "title": "go.dev", "description": "News", "thumbnail": "urn:li:image:1"}})

	p = socialtest.Post("Tabs or spaces?")
	p.Options = social.Options{"poll_options": []any{"Tabs", "Spaces"}}
	_, err = provider{}.Publish(ctx, member1(), p)
	ok(t, err)
	same(t, sent(t, f).Content, map[string]any{"poll": map[string]any{"question": "Tabs or spaces?", "options": []any{map[string]any{"text": "Tabs"}, map[string]any{"text": "Spaces"}},
		"settings": map[string]any{"duration": "THREE_DAYS"}}})

	for _, o := range []social.Options{{"poll_options": []any{"One"}}, {"poll_options": []any{"One", strings.Repeat("x", 31)}}, {"link": "go.dev"}, {"visibility": "CONNECTIONS"}} {
		p = socialtest.Post("No")
		p.Options = o
		_, err = provider{}.Publish(ctx, org(), p)
		kind(t, err, social.Invalid)
	}
}

func TestResume(t *testing.T) {
	f := socialtest.NewFake(t)
	images(f)
	f.JSON(posts, 503, `{"message":"Service Unavailable","status":503}`)
	p := socialtest.Post("Hello", socialtest.File(t, social.Image, "image/jpeg", 5))
	p.FirstComment = "First"
	_, err := provider{}.Publish(ctx, member1(), p)
	kind(t, err, social.Uncertain) // it may be live, so the core asks before it tries again

	created(f)
	f.JSON("POST "+comments, 403, `{"message":"Not enough permissions to access: partnerApiSocialActions.CREATE","status":403,"code":"ACCESS_DENIED"}`)
	out, err := provider{}.Publish(ctx, member1(), p)
	ok(t, err)
	if len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "first comment") {
		t.Fatal(out.Warnings)
	}
	_, err = provider{}.Publish(ctx, member1(), p)
	ok(t, err)
	if f.Count("POST api.linkedin.com/rest/images") != 1 || f.Count(posts) != 2 || f.Count("POST "+comments) != 2 {
		t.Fatal(f.Calls)
	}
}

const newComment = `{"actor":"` + page + `","commentUrn":"` + reply + `","created":{"actor":"` + page + `","time":1582160678569},"id":"6850752781414875136",
	"message":{"attributes":[],"text":"Thanks"},"object":"` + activity + `"}`

func TestFirstComment(t *testing.T) {
	f := socialtest.NewFake(t)
	created(f)
	f.JSON("POST "+comments, 201, newComment)
	p := socialtest.Post("Hello")
	p.FirstComment = "Thanks"
	for range 2 {
		out, err := provider{}.Publish(ctx, org(), p)
		ok(t, err)
		if len(out.Warnings) > 0 || p.State["comment"] != reply {
			t.Fatal(out, p.State)
		}
	}
	if f.Count(posts) != 1 || f.Count("POST "+comments) != 1 {
		t.Fatal("published twice")
	}
	same(t, f.Last("POST "+comments).Body, `{"actor":"`+page+`","message":{"text":"Thanks"},"object":"`+share+`"}`)
}

func TestErrors(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		want   social.Kind
	}{
		{401, `{"message":"The token used in the request has expired","status":401,"code":"EXPIRED_ACCESS_TOKEN","serviceErrorCode":65602}`, social.Auth},
		{403, `{"message":"Not enough permissions to access: posts.CREATE.20261101","status":403,"code":"ACCESS_DENIED","serviceErrorCode":100}`, social.Unsupported},
		{422, `{"message":"Content is a duplicate of urn:li:share:7000","status":422,"code":"DUPLICATE_POST"}`, social.Invalid},
		{400, `{"message":"commentary length exceeds the allowed maximum","status":400,"code":"FIELD_LENGTH_TOO_LONG"}`, social.Invalid},
		{426, `{"message":"Requested version 20251101 is not active","status":426,"code":"NONEXISTENT_VERSION"}`, social.Invalid},
		{429, `{"message":"Resource level throttle APPLICATION_AND_MEMBER DAY limit for calls to this resource is reached.","status":429,"code":"TOO_MANY_REQUESTS"}`, social.RateLimit},
	} {
		f := socialtest.NewFake(t)
		f.JSON(posts, c.status, c.body)
		_, err := provider{}.Publish(ctx, member1(), socialtest.Post("Hi"))
		kind(t, err, c.want)
		if e := err.(*social.Error); c.status == 429 && (e.RetryAfter <= 0 || e.RetryAfter > 24*time.Hour) {
			t.Fatal(e.RetryAfter)
		}
	}
}

func TestConnectMember(t *testing.T) {
	f := socialtest.NewFake(t)
	r := social.AuthRequest{App: map[string]string{"client_id": "cid", "client_secret": "sec"}, Redirect: "https://v.test/cb", State: "st"}
	link, err := provider{}.AuthURL(ctx, r)
	ok(t, err)
	u, _ := url.Parse(link)
	same(t, u.Query(), url.Values{"response_type": {"code"}, "client_id": {"cid"}, "redirect_uri": {"https://v.test/cb"}, "state": {"st"}, "scope": {"openid profile w_member_social"}})

	f.JSON("POST www.linkedin.com/oauth/v2/accessToken", 200, `{"access_token":"new","expires_in":5184000,"scope":"openid profile w_member_social"}`)
	f.JSON("GET api.linkedin.com/v2/userinfo", 200, `{"sub":"782bbtaQ","name":"John Doe","given_name":"John","family_name":"Doe","picture":"https://media.licdn-ei.com/dms/image/x/","locale":"en-US"}`)
	got, err := provider{}.Exchange(ctx, r, url.Values{"code": {"abc"}})
	ok(t, err)
	if len(got) != 1 || got[0].ExternalID != person || got[0].Name != "John Doe" || got[0].Meta["kind"] != "person" || got[0].Avatar == "" || got[0].Token.Access != "new" || time.Until(got[0].Token.ExpiresAt) < 59*24*time.Hour {
		t.Fatalf("%+v", got)
	}
	form, _ := url.ParseQuery(f.Last("POST www.linkedin.com/oauth/v2/accessToken").Body)
	same(t, form, url.Values{"grant_type": {"authorization_code"}, "code": {"abc"}, "client_id": {"cid"}, "client_secret": {"sec"}, "redirect_uri": {"https://v.test/cb"}})

	f.JSON("POST www.linkedin.com/oauth/v2/accessToken", 401, `{"error":"invalid_client","error_description":"Client authentication failed"}`)
	_, err = provider{}.Exchange(ctx, r, url.Values{"code": {"abc"}})
	kind(t, err, social.Invalid)
}

func TestConnectPages(t *testing.T) {
	f := socialtest.NewFake(t)
	r := social.AuthRequest{App: map[string]string{"client_id": "cid", "client_secret": "sec", "product": "community"}}
	if link, _ := (provider{}).AuthURL(ctx, r); !strings.Contains(link, "w_organization_social_feed") || strings.Contains(link, "openid") {
		t.Fatal(link)
	}
	// The Advertising API connects Pages too, and LinkedIn refuses scopes the app does not have.
	r.App["product"] = "advertising"
	link, _ := provider{}.AuthURL(ctx, r)
	u, _ := url.Parse(link)
	same(t, u.Query().Get("scope"), "r_basicprofile w_member_social w_organization_social r_organization_social rw_organization_admin")
	f.JSON("POST www.linkedin.com/oauth/v2/accessToken", 200, `{"access_token":"new","expires_in":5184000,"refresh_token":"r1","refresh_token_expires_in":31536059,"scope":"r_basicprofile,rw_organization_admin"}`)
	f.JSON("GET api.linkedin.com/v2/me", 200, `{"id":"yrZCpj2Z12","localizedFirstName":"Bob","localizedLastName":"Smith","vanityName":"bsmith",
		"profilePicture":{"displayImage":"urn:li:digitalmediaAsset:C4","displayImage~":{"elements":[{"identifiers":[{"identifier":"https://media.test/100"}]},{"identifiers":[{"identifier":"https://media.test/800"}]}]}}}`)
	f.JSON("GET api.linkedin.com/rest/organizationAcls", 200, `{"paging":{"start":0,"count":100,"links":[]},"elements":[
		{"state":"APPROVED","role":"ADMINISTRATOR","roleAssignee":"urn:li:person:yrZCpj2Z12","organizationTarget":"urn:li:organization:79988552"},
		{"state":"APPROVED","role":"ADMINISTRATOR","roleAssignee":"urn:li:person:yrZCpj2Z12","organization":"urn:li:organization:27056405"}]}`)
	f.JSON("GET api.linkedin.com/rest/organizations", 200, `{"results":{"79988552":{"vanityName":"firstdemocompany","localizedName":"FirstDemoCompany","id":79988552,
		"logoV2":{"cropped":"urn:li:digitalmediaAsset:C56","original":"urn:li:digitalmediaAsset:C56"}},"27056405":{"localizedName":"Second","id":27056405}},"statuses":{},"errors":{}}`)
	f.JSON("GET api.linkedin.com/rest/images", 200, `{"results":{"urn:li:image:C56":{"id":"urn:li:image:C56","status":"AVAILABLE","downloadUrl":"https://media.test/logo"}}}`)
	got, err := provider{}.Exchange(ctx, r, url.Values{"code": {"abc"}})
	ok(t, err)
	if len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	same(t, []string{got[0].ExternalID, got[0].Name, got[0].Username, got[0].Avatar, got[0].URL}, []string{"urn:li:person:yrZCpj2Z12", "Bob Smith", "bsmith", "https://media.test/800", "https://www.linkedin.com/in/bsmith"})
	same(t, []string{got[1].ExternalID, got[1].Name, got[1].Username, got[1].Avatar, got[1].URL, got[1].Meta["kind"], got[1].Token.Refresh},
		[]string{"urn:li:organization:79988552", "FirstDemoCompany", "firstdemocompany", "https://media.test/logo", "https://www.linkedin.com/company/firstdemocompany", "organization", "r1"})
	same(t, []string{got[2].Username, got[2].Avatar, got[2].URL}, []string{"Second", "", "https://www.linkedin.com/company/27056405"})
	same(t, got[2].Token.Scopes, []string{"r_basicprofile", "rw_organization_admin"})
	if q := f.Last("GET api.linkedin.com/rest/organizations").Query.Get("ids"); q != "List(79988552,27056405)" {
		t.Fatal(q)
	}
}

func TestRefresh(t *testing.T) {
	f := socialtest.NewFake(t)
	a := member1()
	a.Token.ExpiresAt = time.Date(2027, 2, 21, 0, 0, 0, 0, time.UTC)
	_, err := provider{}.Refresh(ctx, a)
	kind(t, err, social.Auth)
	if !strings.Contains(err.Error(), "February 21, 2027") {
		t.Fatal(err)
	}
	a.Token.Refresh = "r1"
	f.JSON("POST www.linkedin.com/oauth/v2/accessToken", 200, `{"access_token":"BBBB2kXITHELmWblJigbHEuoFdfRhOwGA0QNnumBI8XOVSs0HtOHEU-wvaKrkMLfxxaB1O4poRg2svCWWgwhebQhqrETYlLikJJMgRAvH1ostjXd3DP3BtwzCGeTQ7K9vvAqfQK5iG_eyS-q-y8WNt2SnZKZumGaeUw_zKqtgCQavfEVCddKHcHLaLPGVUvjCH_KW0DJIdUMXd90kWqwuw3UKH27ki5raFDPuMyQXLYxkqq4mYU-IUuZRwq1pcrYp1Vv-ltbA_svUxGt_xeWeSxKkmgivY_DlT3jQylL44q36ybGBSbaFn-UU7zzio4EmOzdmm2tlGwG7dDeivdPDsGbj5ig","expires_in":86400,"refresh_token":"r1","refresh_token_expires_in":439200}`)
	token, err := provider{}.Refresh(ctx, a)
	ok(t, err)
	if token.Refresh != "r1" || !strings.HasPrefix(token.Access, "BBBB") {
		t.Fatal(token)
	}
	f.JSON("POST www.linkedin.com/oauth/v2/accessToken", 400, `{"error":"invalid_request","error_description":"The provided authorization grant or refresh token is invalid, expired or revoked"}`)
	_, err = provider{}.Refresh(ctx, a)
	kind(t, err, social.Auth)
}

func TestEditAndDelete(t *testing.T) {
	f := socialtest.NewFake(t)
	route := "api.linkedin.com/rest/posts/" + share
	f.JSON("POST "+route, 204, "")
	ok(t, provider{}.Edit(ctx, org(), share, "New (text)"))
	c := f.Last("POST " + route)
	same(t, c.Body, `{"patch":{"$set":{"commentary":"New \\(text\\)"}}}`)
	if c.Header.Get("X-RestLi-Method") != "PARTIAL_UPDATE" {
		t.Fatal(c.Header)
	}
	f.JSON("DELETE "+route, 204, "")
	ok(t, provider{}.Delete(ctx, org(), share))
	f.JSON("DELETE "+route, 404, `{"message":"Not found","status":404}`)
	ok(t, provider{}.Delete(ctx, org(), share))
}

func TestComments(t *testing.T) {
	f := socialtest.NewFake(t)
	notifications := "GET api.linkedin.com/rest/organizationalEntityNotifications"
	f.JSON(notifications, 200, `{"elements":[],"paging":{"count":100,"start":0,"links":[]}}`)
	q := social.CommentQuery{PostIDs: []string{share}, Since: time.UnixMilli(1582160000000)}
	got, err := provider{}.Comments(ctx, org(), q)
	ok(t, err)
	if len(got) != 0 || len(f.Calls) != 1 {
		t.Fatal(got, f.Calls)
	}
	if r := f.Last(notifications).Query.Get("timeRange"); !strings.HasPrefix(r, "(start:1582160000000,end:") {
		t.Fatal(r)
	}

	f.JSON(notifications, 200, `{"elements":[
		{"generatedActivity":"`+reply+`","lastModifiedAt":1582160678570,"notificationId":4406045,"sourcePost":"`+activity+`","action":"ADMIN_COMMENT","organizationalEntity":"`+page+`"},
		{"generatedActivity":"`+parent+`","lastModifiedAt":1582160678569,"notificationId":4406044,"sourcePost":"`+activity+`","action":"COMMENT","organizationalEntity":"`+page+`"},
		{"generatedActivity":"urn:li:comment:(urn:li:activity:99,1)","lastModifiedAt":1582160678569,"notificationId":4406046,"sourcePost":"urn:li:activity:99","action":"COMMENT","organizationalEntity":"`+page+`"}]}`)
	f.JSON("GET api.linkedin.com/rest/socialMetadata", 200, `{"statuses":{},"results":{"`+share+`":{"commentsState":"OPEN","entity":"`+activity+`","reactionSummaries":{},"commentSummary":{"count":2,"topLevelCount":1}}},"errors":{}}`)
	f.JSON("GET "+comments, 200, `{"statuses":{},"errors":{},"results":{
		"6850752781414875136":{"actor":"`+page+`","commentUrn":"`+reply+`","created":{"actor":"`+page+`","time":1582160678570},"id":"6850752781414875136","message":{"attributes":[],"text":"Thanks"},"object":"`+activity+`","parentComment":"`+parent+`"},
		"6636062862760562688":{"actor":"urn:li:person:f49f2kf0","commentUrn":"`+parent+`","created":{"actor":"urn:li:person:f49f2kf0","time":1582160678569},"id":"6636062862760562688",
			"likesSummary":{"totalLikes":1},"message":{"attributes":[],"text":"Great"},"object":"`+activity+`"}}}`)
	f.JSON("GET api.linkedin.com/rest/socialActions/urn:li:activity:99/comments", 404, `{"message":"Not found","status":404}`)
	f.JSON("GET api.linkedin.com/v2/people", 200, `{"statuses":{},"errors":{},"results":{"(id:f49f2kf0)":{"id":"f49f2kf0","localizedFirstName":"Ana","localizedLastName":"Ruiz"}}}`)
	f.JSON("GET api.linkedin.com/rest/organizationsLookup", 200, `{"results":{"2414183":{"vanityName":"devtestco","localizedName":"DevtestCo","id":2414183}}}`)
	got, err = provider{}.Comments(ctx, org(), q)
	ok(t, err)
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	c, r := got[0], got[1]
	if c.ID != parent || c.PostID != share || c.ParentID != "" || c.Text != "Great" || c.Likes != 1 || c.Mine || c.Author.Name != "Ana Ruiz" || c.Author.ID != "urn:li:person:f49f2kf0" {
		t.Fatalf("%+v", c)
	}
	if r.ID != reply || r.ParentID != parent || !r.Mine || r.Author.Name != "DevtestCo" {
		t.Fatalf("%+v", r)
	}
	if ids := f.Last("GET " + comments).Query.Get("ids"); ids != "List(6850752781414875136,6636062862760562688)" {
		t.Fatal(ids)
	}

	// Members hide their names, and that must not lose the comment.
	f.JSON("GET api.linkedin.com/v2/people", 403, `{"message":"Not enough permissions","status":403}`)
	got, err = provider{}.Comments(ctx, org(), q)
	ok(t, err)
	if got[0].Author.ID != "urn:li:person:f49f2kf0" || got[0].Author.Name != "" {
		t.Fatalf("%+v", got[0])
	}

	_, err = provider{}.Comments(ctx, member1(), q)
	kind(t, err, social.Unsupported)
}

func TestAnswerComment(t *testing.T) {
	f := socialtest.NewFake(t)
	route := "api.linkedin.com/rest/socialActions/" + parent + "/comments"
	f.JSON("POST "+route, 201, newComment)
	// The answer to a reply goes under the comment that has the reply.
	for _, c := range []social.Comment{{ID: parent, PostID: share}, {ID: "urn:li:comment:(" + activity + ",5)", ParentID: parent, PostID: share}} {
		got, err := provider{}.Reply(ctx, org(), c, "Thanks")
		ok(t, err)
		if got.ID != reply || got.ParentID != parent || got.PostID != share || !got.Mine {
			t.Fatalf("%+v", got)
		}
	}
	same(t, f.Last("POST "+route).Body, `{"actor":"`+page+`","message":{"text":"Thanks"},"object":"`+share+`","parentComment":"`+parent+`"}`)

	f.JSON("DELETE "+comments+"/6850752781414875136", 204, "")
	ok(t, provider{}.DeleteComment(ctx, org(), social.Comment{ID: reply, PostID: share}))
	if f.Last("DELETE "+comments+"/6850752781414875136").Query.Get("actor") != page {
		t.Fatal("a Page must say who deletes")
	}

	f.JSON("POST api.linkedin.com/rest/reactions", 201, "")
	ok(t, provider{}.LikeComment(ctx, org(), social.Comment{ID: parent, PostID: share}, true))
	same(t, f.Last("POST api.linkedin.com/rest/reactions").Body, `{"reactionType":"LIKE","root":"`+parent+`"}`)
	unlike := "DELETE api.linkedin.com/rest/reactions/(actor:" + page + ",entity:" + parent + ")"
	f.JSON(unlike, 204, "")
	ok(t, provider{}.LikeComment(ctx, org(), social.Comment{ID: parent, PostID: share}, false))
}

func TestEngage(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("POST api.linkedin.com/rest/reactions", 201, "")
	for link, want := range map[string]string{
		"https://www.linkedin.com/feed/update/" + share + "/":                                  share,
		"https://www.linkedin.com/posts/devtestco_hello-activity-6631349431612559360-Ab1c?x=1": activity,
		share: share,
	} {
		ok(t, provider{}.Engage(ctx, org(), social.Like, link))
		same(t, f.Last("POST api.linkedin.com/rest/reactions").Body, `{"reactionType":"LIKE","root":"`+want+`"}`)
	}
	kind(t, provider{}.Engage(ctx, org(), social.Like, "https://www.linkedin.com/in/bsmith"), social.Invalid)
}

func TestPageStatistics(t *testing.T) {
	f := socialtest.NewFake(t)
	stats := "GET api.linkedin.com/rest/organizationalEntityShareStatistics"
	f.On(stats, func(w http.ResponseWriter, r *http.Request) {
		numbers := `"totalShareStatistics":{"clickCount":78,"commentCount":24,"engagement":0.0228,"impressionCount":5287,"likeCount":14,"shareCount":5`
		switch q := r.URL.Query(); {
		case q.Has("shares"):
			_, _ = w.Write([]byte(`{"elements":[{"organizationalEntity":"` + page + `","share":"urn:li:share:1000000",` + numbers + `}}]}`))
		case q.Has("ugcPosts"):
			_, _ = w.Write([]byte(`{"elements":[{"organizationalEntity":"` + page + `","ugcPost":"urn:li:ugcPost:7",` + numbers + `}}]}`))
		default:
			_, _ = w.Write([]byte(`{"elements":[{"organizationalEntity":"` + page + `",` + numbers + `,"uniqueImpressionsCount":9327}}]}`))
		}
	})
	got, err := provider{}.PostMetrics(ctx, org(), []string{"urn:li:share:1000000", "urn:li:share:1000001", "urn:li:ugcPost:7"})
	ok(t, err)
	want := social.Metrics{social.Clicks: 78, social.Comments: 24, social.Impressions: 5287, social.Likes: 14, social.Shares: 5}
	same(t, got["urn:li:share:1000000"], want)
	same(t, got["urn:li:ugcPost:7"], want)
	same(t, got["urn:li:share:1000001"], social.Metrics{social.Clicks: 0, social.Comments: 0, social.Impressions: 0, social.Likes: 0, social.Shares: 0})

	f.JSON("GET api.linkedin.com/rest/networkSizes/"+page, 200, `{"firstDegreeSize":219145}`)
	m, err := provider{}.AccountMetrics(ctx, org())
	ok(t, err)
	want[social.Followers], want[social.Reach] = 219145, 9327
	same(t, m, want)
}

func TestMemberStatistics(t *testing.T) {
	f := socialtest.NewFake(t)
	_, err := provider{}.PostMetrics(ctx, member1(), []string{share})
	kind(t, err, social.Unsupported)
	_, err = provider{}.AccountMetrics(ctx, member1())
	kind(t, err, social.Unsupported)

	a := member1()
	a.Token.Scopes = strings.Fields(communityScopes)
	n := 0
	f.On("GET api.linkedin.com/rest/memberCreatorPostAnalytics", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if n++; n > 7 {
			w.WriteHeader(429)
			_, _ = w.Write([]byte(`{"message":"DAY limit for calls to this resource is reached.","status":429}`))
			return
		}
		if q.Get("entity") != "(share:"+share+")" || q.Get("aggregation") != "TOTAL" {
			t.Error(q)
		}
		if q.Get("queryType") == "POST_SAVE" { // LinkedIn has no number, which is not zero
			_, _ = w.Write([]byte(`{"elements":[],"paging":{"count":10,"start":0,"links":[]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"elements":[{"targetEntity":{"share":"` + share + `"},"metricType":"` + q.Get("queryType") + `","count":4}],"paging":{"count":10,"start":0,"links":[]}}`))
	})
	got, err := provider{}.PostMetrics(ctx, a, []string{share, "urn:li:ugcPost:7"})
	ok(t, err)
	same(t, got, map[string]social.Metrics{share: {social.Impressions: 4, social.Likes: 4, social.Comments: 4, social.Shares: 4, social.Reach: 4, social.Clicks: 4}})

	f.JSON("GET api.linkedin.com/rest/memberFollowersCount", 200, `{"elements":[{"memberFollowersCount":3}],"paging":{"count":10,"start":0,"links":[]}}`)
	m, err := provider{}.AccountMetrics(ctx, a)
	ok(t, err)
	same(t, m, social.Metrics{social.Followers: 3})
}

func TestRecentPosts(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("GET api.linkedin.com/rest/posts", 200, `{"paging":{"start":0,"count":10,"links":[]},"elements":[
		{"id":"`+share+`","author":"`+page+`","commentary":"Hi \\(all\\) {hashtag|\\#|go}","publishedAt":1634790968774,"createdAt":1634790968743,"lifecycleState":"PUBLISHED","visibility":"PUBLIC"},
		{"id":"urn:li:share:1","commentary":"Old","publishedAt":1534790968774,"lifecycleState":"PUBLISHED"}]}`)
	got, err := provider{}.RecentPosts(ctx, org(), time.UnixMilli(1600000000000), 200)
	ok(t, err)
	same(t, got, []social.ExternalPost{{ID: share, URL: postURL(share), Text: "Hi (all) #go", At: time.UnixMilli(1634790968774).UTC()}})
	if c := f.Last("GET api.linkedin.com/rest/posts"); c.Header.Get("X-RestLi-Method") != "FINDER" || c.Query.Get("count") != "100" || c.Query.Get("author") != page {
		t.Fatal(c.Query)
	}
	_, err = provider{}.RecentPosts(ctx, member1(), time.Time{}, 10)
	kind(t, err, social.Unsupported)
}
