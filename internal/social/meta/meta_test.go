package meta

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/socialtest"
)

func TestTimeAndID(t *testing.T) {
	at := time.Date(2025, 12, 1, 14, 40, 0, 0, time.UTC)
	for _, s := range []string{`"2025-12-01T14:40:00+0000"`, `"2025-12-01T14:40:00Z"`, `1764600000`, `"1764600000"`, `1764600000000`} {
		var got Time
		if err := json.Unmarshal([]byte(s), &got); err != nil || !got.Equal(at) {
			t.Errorf("%s = %v, %v", s, got, err)
		}
	}
	var got struct {
		At          Time
		A, B, C     ID
		Unreachable ID
	}
	if err := json.Unmarshal([]byte(`{"At":"soon","A":17841405822304914,"B":"5","C":null}`), &got); err != nil {
		t.Fatal(err)
	}
	if !got.At.IsZero() || got.A != "17841405822304914" || got.B != "5" || got.C != "" {
		t.Errorf("got %+v", got)
	}
}

func TestRead(t *testing.T) {
	read := func(kind social.Kind, header, body string) *social.Error {
		e := &social.Error{Kind: kind}
		h := http.Header{}
		h.Set("X-Business-Use-Case-Usage", header)
		Faults{"7": {Kind: social.Invalid, Message: "Seven."}}.Read(&social.Response{Header: h, Body: []byte(body)}, e)
		return e
	}
	e := read(social.Invalid, `{"108":[{"type":"pages","call_count":100,"estimated_time_to_regain_access":19}]}`, `{"error":{"code":80001,"message":"x"}}`)
	if e.Kind != social.RateLimit || e.RetryAfter != 19*time.Minute {
		t.Errorf("rate limit = %+v", e)
	}
	if e = read(social.Invalid, "", `{"error":{"code":100,"error_subcode":7,"message":"x"}}`); e.Message != "Seven." || e.Code != "100/7" || Code(e) != "100" {
		t.Errorf("subcode = %+v", e)
	}
	if e = read(social.Invalid, "", `{"error":{"code":100,"message":"(#100) Param is missing"}}`); e.Message != "Meta refused this: Param is missing." {
		t.Errorf("unknown code = %q", e.Message)
	}
	// "Try again later" is no proof that nothing was published.
	if e = read(social.Uncertain, "", `{"error":{"code":2,"message":"x","is_transient":true}}`); e.Kind != social.Uncertain {
		t.Errorf("unanswered publish = %+v", e)
	}
	if e = read(social.Uncertain, "", `{"error":{"code":190,"message":"x"}}`); e.Kind != social.Auth {
		t.Errorf("dead token while publishing = %+v", e)
	}
}

func TestListFollowsCursors(t *testing.T) {
	f := socialtest.NewFake(t)
	f.On("GET graph.facebook.com/v27.0/x", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") == "" {
			w.Write([]byte(`{"data":[1,2],"paging":{"cursors":{"after":"A"},"next":"https://graph.facebook.com/v27.0/x?access_token=secret&after=A"}}`))
			return
		}
		w.Write([]byte(`{"data":[3],"paging":{"cursors":{"after":"B"}}}`))
	})
	sum := 0
	if err := List(context.Background(), API{Base: Graph}, "/x", url.Values{}, func(n int) bool { sum += n; return true }); err != nil || sum != 6 {
		t.Errorf("sum = %d, %v", sum, err)
	}
}

func TestExpiredContainerIsForgotten(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("GET graph.facebook.com/v27.0/c1", 200, `{"status_code":"EXPIRED"}`)
	p := socialtest.Post("x")
	p.State["container"], p.State["other"] = "c1", "keep"
	flow := Flow{API: API{Base: Graph}, Status: "status_code", Detail: "status", Post: p}
	if _, err := flow.Wait(context.Background(), "c1"); social.KindOf(err) != social.Transient {
		t.Errorf("err = %v", err)
	}
	if p.State["container"] != "" || p.State["other"] != "keep" {
		t.Errorf("state = %v", p.State)
	}
}

func TestWebhookSecurity(t *testing.T) {
	r := httptest.NewRequest("GET", "/?hub.mode=subscribe&hub.challenge=1&hub.verify_token=", nil)
	if code, _, _ := Challenge(r, map[string]string{}); code != http.StatusForbidden {
		t.Errorf("without a verify token = %d", code)
	}
	r = httptest.NewRequest("POST", "/", nil)
	if Verify(r, nil, map[string]string{"client_secret": "s"}) == nil {
		t.Error("an unsigned delivery passed")
	}
	// HMAC with an empty key: must not pass when no secret is set.
	r.Header.Set("X-Hub-Signature-256", "sha256=b613679a0814d9ec772f95d778c35fc5ff1697c493715653c6c712144292c5ad")
	if Verify(r, nil, map[string]string{}) == nil {
		t.Error("a delivery passed without a secret")
	}
}
