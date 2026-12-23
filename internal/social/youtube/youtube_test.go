package youtube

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
	base          = "youtube.googleapis.com/youtube/v3"
	openRoute     = "POST youtube.googleapis.com/upload/youtube/v3/videos"
	sessionRoute  = "PUT youtube.googleapis.com/upload/session"
	thumbRoute    = "POST youtube.googleapis.com/upload/youtube/v3/thumbnails/set"
	playlistRoute = "POST " + base + "/playlistItems"
	threadRoute   = "POST " + base + "/commentThreads"
	listThreads   = "GET " + base + "/commentThreads"

	uploaded = `{"kind":"youtube#video","etag":"e","id":"dQw4w9WgXcQ","snippet":{"title":"T"},"status":{"uploadStatus":"uploaded","privacyStatus":"public"}}`
	created  = `{"kind":"youtube#commentThread","id":"Ugx1","snippet":{"videoId":"dQw4w9WgXcQ","topLevelComment":{"kind":"youtube#comment","id":"Ugx1",
		"snippet":{"textDisplay":"First!","textOriginal":"First!","authorDisplayName":"@ana","authorChannelId":{"value":"UC1"},"likeCount":0,"publishedAt":"2026-12-01T10:00:00Z"}},"totalReplyCount":0}}`
	// A thread with more replies than the listing includes.
	longThread = `{"items":[{"id":"Ugx1","snippet":{"videoId":"v1","totalReplyCount":2,"topLevelComment":{"id":"Ugx1","snippet":{"textDisplay":"Nice","publishedAt":"2026-12-02T10:00:00Z"}}}}]}`
)

func fake(t *testing.T) *socialtest.Fake {
	every, most := pollEvery, pollMax
	pollEvery, pollMax = 0, 20*time.Millisecond
	t.Cleanup(func() { pollEvery, pollMax = every, most })
	f := socialtest.NewFake(t)
	f.On(openRoute, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://youtube.googleapis.com/upload/session?upload_id=xa298sd_f")
	})
	f.JSON(sessionRoute, 200, uploaded)
	return f
}

func account() *social.Account {
	return &social.Account{ID: "acc", Platform: id, ExternalID: "UC1", Username: "ana", Token: social.Token{Access: "ya29.a", Refresh: "1//r"},
		Meta: map[string]string{"uploads": "UU1"}, App: map[string]string{"client_id": "cid", "client_secret": "sec"}}
}

func post(t *testing.T, size int) *social.Post {
	return socialtest.Post("My title\nMore about it", socialtest.File(t, social.Video, "video/mp4", size))
}

func apiError(status int, reason string) string {
	return fmt.Sprintf(`{"error":{"code":%d,"message":"The reason.","errors":[{"message":"The reason.","domain":"youtube","reason":%q}]}}`, status, reason)
}

func TestPublish(t *testing.T) {
	f := fake(t)
	f.JSON(playlistRoute, 200, `{"kind":"youtube#playlistItem","id":"UEx1"}`)
	f.JSON(threadRoute, 200, created)
	f.JSON(thumbRoute, 200, `{"kind":"youtube#thumbnailSetResponse","items":[{}]}`)
	p := post(t, 1000)
	p.Media[0].Width, p.Media[0].Cover = 1920, socialtest.File(t, social.Image, "image/png", 20).Path
	p.FirstComment = "First!"
	p.Options = social.Options{"tags": []any{"go", "small tools"}, "privacy": "unlisted", "playlist": "PL1", "synthetic_media": true,
		"notify_subscribers": false, "paid_promotion": true}
	out, err := Provider{}.Publish(t.Context(), account(), p)
	if err != nil || out.ID != "dQw4w9WgXcQ" || out.URL != "https://www.youtube.com/watch?v=dQw4w9WgXcQ" || len(out.Warnings) != 0 {
		t.Fatalf("%+v, %v", out, err)
	}
	start := f.Last(openRoute)
	if start.Query.Get("notifySubscribers") != "false" || start.Query.Get("uploadType") != "resumable" ||
		start.Query.Get("part") != "snippet,status,paidProductPlacementDetails" || start.Header.Get("X-Upload-Content-Length") != "1000" {
		t.Errorf("start %v %v", start.Query, start.Header)
	}
	var video struct {
		Snippet snippet        `json:"snippet"`
		Status  map[string]any `json:"status"`
	}
	if err := json.Unmarshal([]byte(start.Body), &video); err != nil {
		t.Fatal(err)
	}
	if s := video.Snippet; s.Title != "My title" || s.Description != "My title\nMore about it" || len(s.Tags) != 2 || s.Category != "22" {
		t.Errorf("snippet %+v", s)
	}
	if s := video.Status; s["privacyStatus"] != "unlisted" || s["containsSyntheticMedia"] != true || s["selfDeclaredMadeForKids"] != false {
		t.Errorf("status %v", s)
	}
	if up := f.Last(sessionRoute); up.Header.Get("Content-Range") != "bytes 0-999/1000" || len(up.Body) != 1000 {
		t.Errorf("upload %v", up.Header)
	}
	if f.Last(thumbRoute).Query.Get("videoId") != "dQw4w9WgXcQ" || !strings.Contains(f.Last(playlistRoute).Body, `"playlistId":"PL1"`) || !strings.Contains(f.Last(threadRoute).Body, "First!") {
		t.Error("the thumbnail, playlist or first comment was wrong")
	}

	// Everything is already done, so a second run sends nothing.
	calls := len(f.Calls)
	if _, err := (Provider{}).Publish(t.Context(), account(), p); err != nil || len(f.Calls) != calls {
		t.Errorf("%d more calls, %v", len(f.Calls)-calls, err)
	}
}

func TestResume(t *testing.T) {
	f := fake(t)
	const size = chunkSize + 500
	p := post(t, size)
	n := 0
	var ranges []string
	f.On(sessionRoute, func(w http.ResponseWriter, r *http.Request) {
		n++
		ranges = append(ranges, r.Header.Get("Content-Range"))
		switch n {
		case 1:
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", chunkSize-1))
			w.WriteHeader(308)
		case 2:
			w.WriteHeader(503)
		case 3: // the status query of the second attempt
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", chunkSize+99))
			w.WriteHeader(308)
		default:
			w.WriteHeader(201)
			fmt.Fprint(w, uploaded)
		}
	})
	if _, err := (Provider{}).Publish(t.Context(), account(), p); social.KindOf(err) != social.Transient {
		t.Fatalf("a failed last chunk gave %v", err)
	}
	out, err := Provider{}.Publish(t.Context(), account(), p)
	if err != nil || out.ID != "dQw4w9WgXcQ" || f.Count(openRoute) != 1 {
		t.Fatalf("%+v, %v, %d sessions", out, err, f.Count(openRoute))
	}
	want := fmt.Sprintf("bytes 0-%d/%d|bytes %d-%d/%d|bytes */%d|bytes %d-%d/%d", chunkSize-1, size, chunkSize, size-1, size, size, chunkSize+100, size-1, size)
	if got := strings.Join(ranges, "|"); got != want {
		t.Errorf("ranges\n%s\nwant\n%s", got, want)
	}
}

func TestResumeFinishedUpload(t *testing.T) {
	f := fake(t)
	p := post(t, 100)
	p.State[stateSession] = "https://youtube.googleapis.com/upload/session?upload_id=1"
	if out, err := (Provider{}).Publish(t.Context(), account(), p); err != nil || out.ID != "dQw4w9WgXcQ" {
		t.Fatalf("%+v, %v", out, err)
	}
	if f.Count(sessionRoute) != 1 || f.Last(sessionRoute).Body != "" || f.Count(openRoute) != 0 {
		t.Error("a finished upload was sent again")
	}
	// A session YouTube forgot starts over.
	p = post(t, 100)
	p.State[stateSession] = "https://youtube.googleapis.com/upload/old"
	f.JSON("PUT youtube.googleapis.com/upload/old", 404, "")
	if _, err := (Provider{}).Publish(t.Context(), account(), p); err != nil || f.Count(openRoute) != 1 {
		t.Errorf("%d sessions, %v", f.Count(openRoute), err)
	}
}

func TestExtrasOnlyWarn(t *testing.T) {
	f := fake(t)
	f.JSON(threadRoute, 403, apiError(403, "commentsDisabled"))
	f.JSON(playlistRoute, 409, apiError(409, "videoAlreadyInPlaylist"))
	f.JSON("GET "+base+"/videos", 200, `{"items":[{"id":"dQw4w9WgXcQ","processingDetails":{"processingStatus":"succeeded"}}]}`)
	f.JSON(thumbRoute, 403, apiError(403, "forbidden"))
	p := post(t, 100) // 1080x1080 and 10 seconds: a Short
	p.Media[0].Cover = socialtest.File(t, social.Image, "image/png", 20).Path
	p.Options["playlist"], p.FirstComment = "PL1", "First!"
	out, err := Provider{}.Publish(t.Context(), account(), p)
	if err != nil || len(out.Warnings) != 2 || !strings.Contains(out.Warnings[1], "Comments are turned off") {
		t.Fatalf("%+v, %v", out, err)
	}
	if f.Count("GET "+base+"/videos") != 1 {
		t.Error("the thumbnail of a Short did not wait for processing")
	}
}

func TestMetadata(t *testing.T) {
	for name, p := range map[string]*social.Post{
		"no title":    socialtest.Post(""),
		"angle":       socialtest.Post("a <b> title"),
		"long title":  {Text: "x", Options: social.Options{"title": strings.Repeat("a", 101)}},
		"many tags":   {Text: "x", Options: social.Options{"tags": strings.Repeat("a", 499) + ",b"}},
		"description": {Text: "fine\n1 < 2", Options: social.Options{"title": "ok"}},
	} {
		if _, err := metadata(p); social.KindOf(err) != social.Invalid || err == nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := tagLength([]string{"go", "small tools"}); n != 16 {
		t.Errorf("tagLength = %d", n)
	}
}

func TestErrors(t *testing.T) {
	for _, c := range []struct {
		status int
		reason string
		kind   social.Kind
	}{
		{401, "authError", social.Auth},
		{401, "youtubeSignupRequired", social.Auth},
		{403, "quotaExceeded", social.RateLimit},
		{400, "uploadLimitExceeded", social.RateLimit},
		{400, "invalidTitle", social.Invalid},
		{503, "backendError", social.Transient},
	} {
		f := fake(t)
		f.JSON(openRoute, c.status, apiError(c.status, c.reason))
		_, err := Provider{}.Publish(t.Context(), account(), post(t, 10))
		var e *social.Error
		if !errors.As(err, &e) || e.Kind != c.kind || e.Code != c.reason {
			t.Errorf("%s: %+v", c.reason, e)
		}
		if c.reason == "quotaExceeded" && (e.RetryAfter <= 0 || e.RetryAfter > 25*time.Hour) {
			t.Errorf("retry after %s", e.RetryAfter)
		}
	}
	if d := untilMidnight(time.Date(2026, 12, 23, 7, 0, 0, 0, time.UTC)); d != time.Hour+time.Minute {
		t.Errorf("untilMidnight = %s", d)
	}
}

func TestOAuth(t *testing.T) {
	r := social.AuthRequest{App: account().App, Redirect: "https://vocero.test/cb", State: "st", Verifier: "v"}
	link, err := Provider{}.AuthURL(t.Context(), r)
	if err != nil || !strings.Contains(link, url.QueryEscape(scope)) {
		t.Fatalf("%s, %v", link, err)
	}
	f := fake(t)
	f.JSON("POST oauth2.googleapis.com/token", 200, `{"access_token":"ya29.a","expires_in":3599,"refresh_token":"1//r","scope":"`+scope+`","token_type":"Bearer"}`)
	f.JSON("GET "+base+"/channels", 200, `{"kind":"youtube#channelListResponse","items":[{"id":"UC1","snippet":{"title":"Ana","customUrl":"@ana","country":"ES",
		"thumbnails":{"default":{"url":"https://yt3.test/s.jpg"},"high":{"url":"https://yt3.test/l.jpg"}}},"contentDetails":{"relatedPlaylists":{"likes":"LL","uploads":"UU1"}}}]}`)
	accs, err := Provider{}.Exchange(t.Context(), r, url.Values{"code": {"c"}})
	if err != nil || len(accs) != 1 {
		t.Fatalf("%v, %v", accs, err)
	}
	if a := accs[0]; a.ExternalID != "UC1" || a.Username != "ana" || a.Avatar != "https://yt3.test/l.jpg" || a.Meta["uploads"] != "UU1" || a.Token.Refresh != "1//r" {
		t.Errorf("account %+v", a)
	}
	f.JSON("GET "+base+"/channels", 200, `{"kind":"youtube#channelListResponse","pageInfo":{"totalResults":0}}`)
	if _, err = (Provider{}).Exchange(t.Context(), r, url.Values{"code": {"c"}}); social.KindOf(err) != social.Invalid {
		t.Errorf("an account without a channel gave %v", err)
	}
	tok, err := Provider{}.Refresh(t.Context(), account())
	if err != nil || tok.Access != "ya29.a" {
		t.Errorf("%+v, %v", tok, err)
	}
}

func TestChoices(t *testing.T) {
	f := fake(t)
	f.JSON("GET "+base+"/playlists", 200, `{"items":[{"id":"PL1","snippet":{"title":"Demos"}},{"id":"PL2","snippet":{"title":"Talks"}}]}`)
	got, err := Provider{}.Choices(t.Context(), account(), "playlist", "dem")
	if err != nil || len(got) != 1 || got[0].Value != "PL1" {
		t.Errorf("%v, %v", got, err)
	}
	f.JSON("GET "+base+"/videoCategories", 200, `{"items":[{"id":"18","snippet":{"title":"Short Movies","assignable":false}},{"id":"22","snippet":{"title":"People & Blogs","assignable":true}}]}`)
	got, err = Provider{}.Choices(t.Context(), account(), "category", "")
	if err != nil || len(got) != 1 || got[0].Value != "22" || f.Last("GET "+base+"/videoCategories").Query.Get("regionCode") != "US" {
		t.Errorf("%v, %v", got, err)
	}
}

func TestEditKeepsTheRest(t *testing.T) {
	f := fake(t)
	f.JSON("GET "+base+"/videos", 200, `{"items":[{"id":"v1","snippet":{"title":"T","description":"old","tags":["a"],"categoryId":"28","defaultAudioLanguage":"es"}}]}`)
	f.JSON("PUT "+base+"/videos", 200, `{"id":"v1"}`)
	if err := (Provider{}).Edit(t.Context(), account(), "v1", "new"); err != nil {
		t.Fatal(err)
	}
	want := `{"id":"v1","snippet":{"title":"T","description":"new","tags":["a"],"categoryId":"28","defaultAudioLanguage":"es"}}`
	if got := f.Last("PUT " + base + "/videos").Body; got != want {
		t.Errorf("body %s", got)
	}
}

func TestDelete(t *testing.T) {
	f := fake(t)
	f.JSON("DELETE "+base+"/videos", 204, "")
	if err := (Provider{}).Delete(t.Context(), account(), "v1"); err != nil || f.Last("DELETE "+base+"/videos").Query.Get("id") != "v1" {
		t.Error(err)
	}
	f.JSON("DELETE "+base+"/videos", 404, apiError(404, "videoNotFound"))
	if err := (Provider{}).Delete(t.Context(), account(), "v1"); err != nil {
		t.Errorf("deleting twice gave %v", err)
	}
}

func TestComments(t *testing.T) {
	f := fake(t)
	f.JSON(listThreads, 200, `{"items":[{"id":"Ugx1","snippet":{"channelId":"UC1","videoId":"v1","totalReplyCount":6,"topLevelComment":{"id":"Ugx1","snippet":{
		"textDisplay":"Nice","authorDisplayName":"@bo","authorChannelId":{"value":"UC2"},"authorChannelUrl":"http://www.youtube.com/@bo","likeCount":2,"publishedAt":"2026-12-02T10:00:00Z"}}},
		"replies":{"comments":[{"id":"Ugx1.r1","snippet":{"textDisplay":"Thanks","parentId":"Ugx1","authorDisplayName":"@ana","authorChannelId":{"value":"UC1"},"publishedAt":"2026-12-03T10:00:00Z"}}]}},
		{"id":"Ugx0","snippet":{"videoId":"v1","topLevelComment":{"id":"Ugx0","snippet":{"textDisplay":"old","publishedAt":"2026-11-01T10:00:00Z"}}}}],"nextPageToken":"more"}`)
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	got, err := Provider{}.Comments(t.Context(), account(), social.CommentQuery{PostIDs: []string{"v1"}, Since: since})
	if err != nil || len(got) != 2 || f.Count(listThreads) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	if c := got[0]; c.PostID != "v1" || c.Author.ID != "UC2" || c.Mine || c.Likes != 2 || c.URL != "https://www.youtube.com/watch?v=v1&lc=Ugx1" {
		t.Errorf("comment %+v", c)
	}
	if c := got[1]; !c.Mine || c.ParentID != "Ugx1" || c.PostID != "v1" {
		t.Errorf("reply %+v", c)
	}
	if f.Last(listThreads).Query.Get("allThreadsRelatedToChannelId") != "UC1" {
		t.Error("the channel feed was not used")
	}

	// By post, every reply is read.
	f.JSON("GET "+base+"/comments", 200, `{"items":[{"id":"Ugx1.r1","snippet":{"parentId":"Ugx1","textDisplay":"1"}},{"id":"Ugx1.r2","snippet":{"parentId":"Ugx1","textDisplay":"2"}}]}`)
	f.JSON(listThreads, 200, longThread)
	got, err = Provider{}.Comments(t.Context(), account(), social.CommentQuery{PostIDs: []string{"v1"}})
	if err != nil || len(got) != 3 || f.Last(listThreads).Query.Get("videoId") != "v1" {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestReplyAndModerate(t *testing.T) {
	f := fake(t)
	f.JSON("POST "+base+"/comments", 200, `{"id":"Ugx1.r9","snippet":{"parentId":"Ugx1","textDisplay":"Hi","textOriginal":"Hi","authorDisplayName":"@ana","authorChannelId":{"value":"UC1"},"publishedAt":"2026-12-03T10:00:00Z"}}`)
	c := social.Comment{ID: "Ugx1.r1", ParentID: "Ugx1", PostID: "v1"}
	r, err := Provider{}.Reply(t.Context(), account(), c, "Hi")
	if err != nil || r.ID != "Ugx1.r9" || !r.Mine || r.PostID != "v1" || !strings.Contains(f.Last("POST "+base+"/comments").Body, `"parentId":"Ugx1"`) {
		t.Errorf("%+v, %v", r, err)
	}
	f.JSON(threadRoute, 200, created)
	if r, err = (Provider{}).Reply(t.Context(), account(), social.Comment{PostID: "dQw4w9WgXcQ"}, "First!"); err != nil || r.ID != "Ugx1" {
		t.Errorf("%+v, %v", r, err)
	}

	moderation := "POST " + base + "/comments/setModerationStatus"
	f.JSON(moderation, 204, "")
	f.JSON("DELETE "+base+"/comments", 204, "")
	for _, step := range []struct {
		do   func() error
		want string
	}{
		{func() error { return Provider{}.HideComment(t.Context(), account(), c, true) }, "heldForReview"},
		{func() error { return Provider{}.HideComment(t.Context(), account(), c, false) }, "published"},
		{func() error { return Provider{}.DeleteComment(t.Context(), account(), c) }, "rejected"},
	} {
		if err := step.do(); err != nil || f.Last(moderation).Query.Get("moderationStatus") != step.want {
			t.Errorf("%s: %v", step.want, err)
		}
	}
	c.Mine = true
	if err := (Provider{}).DeleteComment(t.Context(), account(), c); err != nil || f.Count("DELETE "+base+"/comments") != 1 {
		t.Errorf("deleting an own comment: %v", err)
	}
}

func TestMetrics(t *testing.T) {
	f := fake(t)
	f.JSON("GET "+base+"/videos:batchGetStats", 200, `{"items":[{"id":"v1","statistics":{"viewCount":"120","commentCount":"4"}}]}`)
	got, err := Provider{}.PostMetrics(t.Context(), account(), []string{"v1", "gone"})
	if err != nil || len(got) != 1 || got["v1"][social.Views] != 120 || len(got["v1"]) != 2 {
		t.Errorf("%v, %v", got, err)
	}
	f.JSON("GET "+base+"/channels", 200, `{"items":[{"id":"UC1","statistics":{"viewCount":"5000","subscriberCount":"321","hiddenSubscriberCount":false,"videoCount":"9"}}]}`)
	m, err := Provider{}.AccountMetrics(t.Context(), account())
	if err != nil || m[social.Followers] != 321 || m[social.Views] != 5000 || m[social.Posts] != 9 {
		t.Errorf("%v, %v", m, err)
	}
}

func TestRecentPosts(t *testing.T) {
	f := fake(t)
	f.JSON("GET "+base+"/playlistItems", 200, `{"items":[
		{"snippet":{"title":"New","description":"About it","publishedAt":"2026-12-02T10:00:00Z","thumbnails":{"high":{"url":"https://i.ytimg.test/v2.jpg"}}},"contentDetails":{"videoId":"v2","videoPublishedAt":"2026-12-02T10:00:00Z"}},
		{"snippet":{"title":"Old","description":""},"contentDetails":{"videoId":"v1","videoPublishedAt":"2026-01-01T10:00:00Z"}}]}`)
	f.JSON("GET "+base+"/videos:batchGetStats", 200, `{"items":[{"id":"v2","statistics":{"viewCount":"7"}}]}`)
	got, err := Provider{}.RecentPosts(t.Context(), account(), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 10)
	if err != nil || len(got) != 1 || got[0].Text != "New\n\nAbout it" || got[0].Stats[social.Views] != 7 {
		t.Fatalf("%+v, %v", got, err)
	}
	if f.Last("GET "+base+"/playlistItems").Query.Get("playlistId") != "UU1" {
		t.Error("the uploads playlist was not used")
	}
}

func TestEngage(t *testing.T) {
	f := fake(t)
	f.JSON("POST "+base+"/videos/rate", 204, "")
	for _, target := range []string{"dQw4w9WgXcQ", "https://youtu.be/dQw4w9WgXcQ?si=1", "https://www.youtube.com/shorts/dQw4w9WgXcQ", "https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=3"} {
		if err := (Provider{}).Engage(t.Context(), account(), social.Like, target); err != nil || f.Last("POST "+base+"/videos/rate").Query.Get("id") != "dQw4w9WgXcQ" {
			t.Errorf("%s: %v", target, err)
		}
	}
	f.JSON("GET "+base+"/channels", 200, `{"items":[{"id":"UC9"}]}`)
	f.JSON("POST "+base+"/subscriptions", 200, `{"id":"sub1"}`)
	if err := (Provider{}).Engage(t.Context(), account(), social.Follow, "https://www.youtube.com/@bo"); err != nil ||
		f.Last("GET "+base+"/channels").Query.Get("forHandle") != "@bo" || !strings.Contains(f.Last("POST "+base+"/subscriptions").Body, `"channelId":"UC9"`) {
		t.Errorf("follow: %v", err)
	}
	f.JSON("GET "+base+"/subscriptions", 200, `{"items":[{"id":"sub1"}]}`)
	f.JSON("DELETE "+base+"/subscriptions", 204, "")
	if err := (Provider{}).Engage(t.Context(), account(), social.Unfollow, "bo"); err != nil || f.Last("DELETE "+base+"/subscriptions").Query.Get("id") != "sub1" {
		t.Errorf("unfollow: %v", err)
	}
}
