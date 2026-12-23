package tiktok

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
	host         = "open.tiktokapis.com/v2"
	tokenRoute   = "POST " + host + "/oauth/token/"
	userRoute    = "GET " + host + "/user/info/"
	creatorRoute = "POST " + host + "/post/publish/creator_info/query/"
	directRoute  = "POST " + host + "/post/publish/video/init/"
	inboxRoute   = "POST " + host + "/post/publish/inbox/video/init/"
	photoRoute   = "POST " + host + "/post/publish/content/init/"
	statusRoute  = "POST " + host + "/post/publish/status/fetch/"
	uploadRoute  = "PUT open-upload.tiktokapis.com/video/"

	okError    = `"error":{"code":"ok","message":"","log_id":"202508010000"}`
	initVideo  = `{"data":{"publish_id":"v_pub_file~v2-1.123","upload_url":"https://open-upload.tiktokapis.com/video/?upload_id=67890&upload_token=Xza123"},` + okError + `}`
	complete   = `{"data":{"status":"PUBLISH_COMPLETE","publicaly_available_post_id":[7300000000000000001],"uploaded_bytes":10000},` + okError + `}`
	processing = `{"data":{"status":"PROCESSING_UPLOAD","publicaly_available_post_id":[],"uploaded_bytes":0},` + okError + `}`
)

func fake(t *testing.T) *socialtest.Fake {
	every, most, forID := pollEvery, pollMax, pollID
	pollEvery, pollMax, pollID = 0, 20*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { pollEvery, pollMax, pollID = every, most, forID })
	f := socialtest.NewFake(t)
	f.JSON(creatorRoute, 200, `{"data":{"creator_avatar_url":"https://p16.test/a.webp","creator_username":"tiktok","creator_nickname":"TikTok Official",
		"privacy_level_options":["PUBLIC_TO_EVERYONE","MUTUAL_FOLLOW_FRIENDS","SELF_ONLY"],"comment_disabled":false,"duet_disabled":false,"stitch_disabled":true,"max_video_post_duration_sec":300},`+okError+`}`)
	f.JSON(directRoute, 200, initVideo)
	f.JSON(statusRoute, 200, complete)
	f.On(uploadRoute, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(201) })
	return f
}

func account() *social.Account {
	return &social.Account{ID: "acc", Platform: id, ExternalID: "open-1", Username: "ana",
		Token: social.Token{Access: "act.1", Refresh: "rft.1"}, App: map[string]string{"client_id": "key", "client_secret": "sec"}}
}

func videoPost(t *testing.T, size int) *social.Post {
	p := socialtest.Post("A #funny cat", socialtest.File(t, social.Video, "video/mp4", size))
	p.Options["privacy_level"] = "PUBLIC_TO_EVERYONE"
	return p
}

func decode(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPublishVideo(t *testing.T) {
	f := fake(t)
	p := videoPost(t, 10000)
	p.Options["allow_comment"] = true
	p.Options["allow_stitch"] = true
	p.Options["cover_seconds"] = 1.5
	out, err := Provider{}.Publish(t.Context(), account(), p)
	if err != nil {
		t.Fatal(err)
	}
	if out.ID != "7300000000000000001" || out.URL != "https://www.tiktok.com/@ana/video/7300000000000000001" {
		t.Errorf("published %+v", out)
	}
	if len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "Stitches") {
		t.Errorf("warnings %q", out.Warnings)
	}
	info := decode(t, f.Last(directRoute).Body)["post_info"].(map[string]any)
	for k, want := range map[string]any{"title": "A #funny cat", "privacy_level": "PUBLIC_TO_EVERYONE", "disable_comment": false,
		"disable_duet": true, "disable_stitch": true, "video_cover_timestamp_ms": 1500.0, "brand_content_toggle": false, "is_aigc": false} {
		if info[k] != want {
			t.Errorf("%s = %v, want %v", k, info[k], want)
		}
	}
	if up := f.Last(uploadRoute); up.Header.Get("Content-Range") != "bytes 0-9999/10000" || up.Header.Get("Content-Type") != "video/mp4" || len(up.Body) != 10000 {
		t.Errorf("upload %v, %d bytes", up.Header, len(up.Body))
	}
}

func TestPublishRules(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*social.Post)
		text   string
	}{
		"no privacy":  {func(p *social.Post) { delete(p.Options, "privacy_level") }, "This account offers: Everyone, Friends, Only me."},
		"not offered": {func(p *social.Post) { p.Options["privacy_level"] = "FOLLOWER_OF_CREATOR" }, "Followers"},
		"private partner": {func(p *social.Post) {
			p.Options["privacy_level"], p.Options["brand_content_toggle"] = "SELF_ONLY", true
		}, "paid partnership"},
		"too long": {func(p *social.Post) { p.Media[0].Seconds = 301 }, "301 seconds"},
	} {
		f := fake(t)
		p := videoPost(t, 100)
		c.change(p)
		_, err := Provider{}.Publish(t.Context(), account(), p)
		if social.KindOf(err) != social.Invalid || !strings.Contains(err.Error(), c.text) {
			t.Errorf("%s: %v", name, err)
		}
		if f.Count(directRoute) != 0 {
			t.Errorf("%s: the post was started anyway", name)
		}
	}
}

func TestChunks(t *testing.T) {
	for _, c := range []struct{ size, chunk, count int64 }{
		{10, 10, 1}, {wholeFile, wholeFile, 1}, {wholeFile + 1, chunkSize, 2}, {100_000_123, chunkSize, 3}, {4_000_000_000, chunkSize, 125},
	} {
		chunk, count := chunks(c.size)
		if chunk != c.chunk || count != c.count {
			t.Errorf("chunks(%d) = %d, %d", c.size, chunk, count)
		}
		if last := c.size - (count-1)*chunk; last > 128_000_000 || count > 1 && last < 5_000_000 {
			t.Errorf("chunks(%d): the last chunk has %d bytes", c.size, last)
		}
	}
}

func TestResumeUpload(t *testing.T) {
	f := fake(t)
	const size = 70_000_000
	p := videoPost(t, size)
	n := 0
	var ranges []string
	f.On(uploadRoute, func(w http.ResponseWriter, r *http.Request) {
		n++
		ranges = append(ranges, r.Header.Get("Content-Range"))
		switch n {
		case 1:
			w.WriteHeader(206)
		case 2:
			w.WriteHeader(502)
		default:
			w.WriteHeader(201)
		}
	})
	if _, err := (Provider{}).Publish(t.Context(), account(), p); social.KindOf(err) != social.Transient {
		t.Fatalf("a failed last chunk gave %v", err)
	}
	asked := 0
	f.On(statusRoute, func(w http.ResponseWriter, _ *http.Request) {
		if asked++; asked == 1 {
			fmt.Fprint(w, strings.Replace(processing, `"uploaded_bytes":0`, `"uploaded_bytes":32000000`, 1))
			return
		}
		fmt.Fprint(w, complete)
	})
	out, err := Provider{}.Publish(t.Context(), account(), p)
	if err != nil || out.ID != "7300000000000000001" {
		t.Fatalf("resume: %+v, %v", out, err)
	}
	if f.Count(directRoute) != 1 {
		t.Errorf("the post was started %d times", f.Count(directRoute))
	}
	want := []string{"bytes 0-31999999/70000000", "bytes 32000000-69999999/70000000", "bytes 32000000-69999999/70000000"}
	if strings.Join(ranges, "|") != strings.Join(want, "|") {
		t.Errorf("ranges %q", ranges)
	}
}

func TestExpiredUploadStartsOver(t *testing.T) {
	f := fake(t)
	p := videoPost(t, 100)
	f.On(uploadRoute, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) })
	if _, err := (Provider{}).Publish(t.Context(), account(), p); social.KindOf(err) != social.Transient {
		t.Fatalf("an expired upload gave %v", err)
	}
	f.On(uploadRoute, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(201) })
	if _, err := (Provider{}).Publish(t.Context(), account(), p); err != nil {
		t.Fatal(err)
	}
	if f.Count(directRoute) != 2 {
		t.Errorf("the post was started %d times", f.Count(directRoute))
	}
}

func TestStillProcessing(t *testing.T) {
	f := fake(t)
	f.JSON(statusRoute, 200, processing)
	out, err := Provider{}.Publish(t.Context(), account(), videoPost(t, 100))
	if err != nil || out.ID != "v_pub_file~v2-1.123" || len(out.Warnings) != 1 {
		t.Fatalf("%+v, %v", out, err)
	}
}

func TestFailedPostCanBeRetried(t *testing.T) {
	f := fake(t)
	f.JSON(statusRoute, 200, `{"data":{"status":"FAILED","fail_reason":"frame_rate_check_failed"},`+okError+`}`)
	p := videoPost(t, 100)
	_, err := Provider{}.Publish(t.Context(), account(), p)
	if social.KindOf(err) != social.Invalid || !strings.Contains(err.Error(), "frames per second") {
		t.Fatalf("got %v", err)
	}
	if p.State[statePublish] != "" {
		t.Error("a failed publish id was kept")
	}
}

func TestPublishPhotos(t *testing.T) {
	f := fake(t)
	f.JSON(photoRoute, 200, `{"data":{"publish_id":"p_pub_url~v2.123456789"},`+okError+`}`)
	img := socialtest.File(t, social.Image, "image/jpeg", 10)
	p := socialtest.Post("Two photos", img, img)
	p.Options["privacy_level"] = "PUBLIC_TO_EVERYONE"
	p.Options["title"] = "Trip"
	p.Options["auto_add_music"] = true
	out, err := Provider{}.Publish(t.Context(), account(), p)
	if err != nil || out.URL != "https://www.tiktok.com/@ana/photo/7300000000000000001" {
		t.Fatalf("%+v, %v", out, err)
	}
	body := decode(t, f.Last(photoRoute).Body)
	info, src := body["post_info"].(map[string]any), body["source_info"].(map[string]any)
	if body["post_mode"] != "DIRECT_POST" || info["title"] != "Trip" || info["description"] != "Two photos" || info["auto_add_music"] != true || len(src["photo_images"].([]any)) != 2 {
		t.Errorf("body %v", body)
	}

	// The second attempt only asks for the status.
	if _, err := (Provider{}).Publish(t.Context(), account(), p); err != nil || f.Count(photoRoute) != 1 {
		t.Errorf("%d photo posts, %v", f.Count(photoRoute), err)
	}

	p = socialtest.Post("No address", img)
	p.Media[0].URL = ""
	p.Options["privacy_level"] = "SELF_ONLY"
	if _, err := (Provider{}).Publish(t.Context(), account(), p); social.KindOf(err) != social.Invalid {
		t.Errorf("a photo without a public address gave %v", err)
	}
}

func TestPublishInbox(t *testing.T) {
	f := fake(t)
	f.JSON(inboxRoute, 200, strings.Replace(initVideo, "v_pub_file", "v_inbox_file", 1))
	f.JSON(statusRoute, 200, `{"data":{"status":"SEND_TO_USER_INBOX","uploaded_bytes":100},`+okError+`}`)
	p := socialtest.Post("Caption", socialtest.File(t, social.Video, "video/mp4", 100))
	p.Options["mode"] = "inbox"
	out, err := Provider{}.Publish(t.Context(), account(), p)
	if err != nil || out.ID != "v_inbox_file~v2-1.123" || out.URL != "" || len(out.Warnings) != 2 {
		t.Fatalf("%+v, %v", out, err)
	}
	if f.Count(creatorRoute) != 0 || strings.Contains(f.Last(inboxRoute).Body, "post_info") {
		t.Error("a draft must not send post settings")
	}
}

func TestErrors(t *testing.T) {
	for _, c := range []struct {
		code   string
		status int
		kind   social.Kind
	}{
		{"access_token_invalid", 401, social.Auth},
		{"scope_not_authorized", 401, social.Auth},
		{"rate_limit_exceeded", 429, social.RateLimit},
		{"spam_risk_too_many_posts", 200, social.RateLimit},
		{"reached_active_user_cap", 200, social.RateLimit},
		{"spam_risk_user_banned_from_posting", 200, social.Invalid},
		{"internal_error", 500, social.Transient},
	} {
		f := fake(t)
		f.JSON(creatorRoute, c.status, `{"data":{},"error":{"code":"`+c.code+`","message":"The reason.","log_id":"1"}}`)
		_, err := Provider{}.Publish(t.Context(), account(), videoPost(t, 10))
		var e *social.Error
		if !errors.As(err, &e) || e.Kind != c.kind || e.Code != c.code {
			t.Errorf("%s: %+v", c.code, e)
		}
	}
	f := fake(t)
	f.JSON(directRoute, 403, `{"error":{"code":"unaudited_client_can_only_post_to_private_accounts","message":"Please review our integration guidelines","log_id":"1"}}`)
	_, err := Provider{}.Publish(t.Context(), account(), videoPost(t, 10))
	if social.KindOf(err) != social.Invalid || !strings.Contains(err.Error(), "audited") {
		t.Errorf("unaudited app: %v", err)
	}
	// A photo post that dies without an answer may be live.
	f = fake(t)
	f.JSON(photoRoute, 500, `{"error":{"code":"internal_error","message":"","log_id":"1"}}`)
	p := socialtest.Post("x", socialtest.File(t, social.Image, "image/jpeg", 10))
	p.Options["privacy_level"] = "SELF_ONLY"
	if _, err := (Provider{}).Publish(t.Context(), account(), p); social.KindOf(err) != social.Uncertain {
		t.Errorf("a photo post without an answer gave %v", err)
	}
}

func TestOAuth(t *testing.T) {
	r := social.AuthRequest{App: account().App, Redirect: "https://vocero.test/cb", State: "st", Verifier: "v"}
	link, err := Provider{}.AuthURL(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	if q := u.Query(); q.Get("client_key") != "key" || q.Get("state") != "st" || !strings.Contains(q.Get("scope"), "video.publish,video.upload") {
		t.Errorf("auth url %s", link)
	}
	f := fake(t)
	f.JSON(tokenRoute, 200, `{"access_token":"act.1","expires_in":86400,"open_id":"afd97af1-b87b-48b9-ac98-410aghda5344","refresh_expires_in":31536000,
		"refresh_token":"rft.1","scope":"user.info.basic,user.info.profile,video.publish","token_type":"Bearer"}`)
	f.JSON(userRoute, 200, `{"data":{"user":{"open_id":"afd97af1-b87b-48b9-ac98-410aghda5344","avatar_url":"https://p19.test/a.jpeg","display_name":"Ana","username":"ana"}},`+okError+`}`)
	accs, err := Provider{}.Exchange(t.Context(), r, url.Values{"code": {"c"}, "state": {"st"}})
	if err != nil || len(accs) != 1 {
		t.Fatalf("%v, %v", accs, err)
	}
	if a := accs[0]; a.ExternalID != "afd97af1-b87b-48b9-ac98-410aghda5344" || a.Username != "ana" || a.URL != "https://www.tiktok.com/@ana" || a.Token.Refresh != "rft.1" || a.Token.ExpiresAt.IsZero() {
		t.Errorf("account %+v", a)
	}
	if _, err = (Provider{}).Exchange(t.Context(), r, url.Values{"error": {"access_denied"}}); social.KindOf(err) != social.Auth {
		t.Errorf("a declined consent gave %v", err)
	}
}

func TestRefresh(t *testing.T) {
	f := fake(t)
	f.JSON(tokenRoute, 200, `{"access_token":"act.2","expires_in":86400,"open_id":"o","refresh_expires_in":31536000,"refresh_token":"rft.2","scope":"user.info.basic,video.publish","token_type":"Bearer"}`)
	tok, err := Provider{}.Refresh(t.Context(), account())
	if err != nil || tok.Access != "act.2" || tok.Refresh != "rft.2" {
		t.Fatalf("%+v, %v", tok, err)
	}
	// TikTok reports a dead refresh token with HTTP 200.
	f.JSON(tokenRoute, 200, `{"error":"invalid_grant","error_description":"Refresh token is invalid or expired.","log_id":"1"}`)
	if _, err = (Provider{}).Refresh(t.Context(), account()); social.KindOf(err) != social.Auth {
		t.Errorf("a dead refresh token gave %v", err)
	}
}

func TestChoices(t *testing.T) {
	fake(t)
	got, err := Provider{}.Choices(t.Context(), account(), "privacy_level", "")
	if err != nil || len(got) != 3 || got[0] != (social.Choice{Value: "PUBLIC_TO_EVERYONE", Label: "Everyone"}) {
		t.Fatalf("%v, %v", got, err)
	}
}

func TestMetrics(t *testing.T) {
	f := fake(t)
	f.JSON("POST "+host+"/video/query/", 200, `{"data":{"videos":[{"id":"7300000000000000001","like_count":3,"comment_count":1,"share_count":0,"view_count":90}]},`+okError+`}`)
	got, err := Provider{}.PostMetrics(t.Context(), account(), []string{"v_pub_file~v2-1.123", "7300000000000000009"})
	if err != nil || len(got) != 1 {
		t.Fatalf("%v, %v", got, err)
	}
	if m := got["v_pub_file~v2-1.123"]; m[social.Views] != 90 || m[social.Likes] != 3 || len(m) != 4 {
		t.Errorf("metrics %v", m)
	}
	f.JSON(userRoute, 200, `{"data":{"user":{"follower_count":12,"following_count":3,"video_count":7}},`+okError+`}`)
	m, err := Provider{}.AccountMetrics(t.Context(), account())
	if _, reported := m[social.Likes]; err != nil || m[social.Followers] != 12 || m[social.Posts] != 7 || reported {
		t.Errorf("%v, %v", m, err)
	}
}

func TestRecentPosts(t *testing.T) {
	f := fake(t)
	n := 0
	f.On("POST "+host+"/video/list/", func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 1 {
			fmt.Fprint(w, `{"data":{"videos":[{"id":"3","create_time":1766000300,"cover_image_url":"https://p.test/3.jpg","share_url":"https://www.tiktok.com/@ana/video/3","video_description":"three","view_count":5}],"cursor":1766000300000,"has_more":true},`+okError+`}`)
			return
		}
		fmt.Fprint(w, `{"data":{"videos":[{"id":"2","create_time":1766000200,"title":"two"},{"id":"1","create_time":1766000100}],"cursor":1,"has_more":true},`+okError+`}`)
	})
	got, err := Provider{}.RecentPosts(t.Context(), account(), time.Unix(1766000200, 0), 50)
	if err != nil || len(got) != 2 || got[0].Stats[social.Views] != 5 || got[1].Text != "two" {
		t.Fatalf("%+v, %v", got, err)
	}
	if !strings.Contains(f.Last("POST "+host+"/video/list/").Body, `"cursor":1766000300000`) {
		t.Error("the second page did not use the cursor")
	}
}
