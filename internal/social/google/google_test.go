package google

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/socialtest"
)

const (
	tokenRoute = "POST oauth2.googleapis.com/token"
	scope      = "https://www.googleapis.com/auth/youtube.force-ssl"
)

func request() social.AuthRequest {
	return social.AuthRequest{App: map[string]string{"client_id": "cid", "client_secret": "sec"},
		Redirect: "https://vocero.test/oauth/youtube", State: "st", Verifier: "ver"}
}

func TestAuthURL(t *testing.T) {
	u, err := url.Parse(AuthURL(request(), scope))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	for k, want := range map[string]string{"client_id": "cid", "state": "st", "access_type": "offline", "prompt": "select_account consent",
		"scope": scope, "code_challenge": social.Challenge("ver"), "redirect_uri": "https://vocero.test/oauth/youtube"} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
}

func TestExchange(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON(tokenRoute, 200, `{"access_token":"ya29.a","expires_in":3599,"refresh_token":"1//r","scope":"`+scope+`","token_type":"Bearer"}`)
	tok, err := Exchange(t.Context(), request(), url.Values{"code": {"4/P7q7W91"}}, scope)
	if err != nil || tok.Access != "ya29.a" || tok.Refresh != "1//r" || tok.ExpiresAt.IsZero() {
		t.Fatalf("token %+v, %v", tok, err)
	}
	form, _ := url.ParseQuery(f.Last(tokenRoute).Body)
	if form.Get("code_verifier") != "ver" || form.Get("code") != "4/P7q7W91" {
		t.Errorf("form %v", form)
	}

	f.JSON(tokenRoute, 200, `{"access_token":"ya29.a","expires_in":3599,"scope":"openid"}`)
	if _, err = Exchange(t.Context(), request(), url.Values{"code": {"c"}}, scope); social.KindOf(err) != social.Auth {
		t.Errorf("a missing scope gave %v", err)
	}
	if _, err = Exchange(t.Context(), request(), url.Values{"error": {"access_denied"}}, scope); social.KindOf(err) != social.Auth {
		t.Errorf("a declined consent gave %v", err)
	}
}

func TestRefreshKeepsRefreshToken(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON(tokenRoute, 200, `{"access_token":"ya29.b","expires_in":3599,"scope":"`+scope+`","token_type":"Bearer"}`)
	a := &social.Account{App: request().App, Token: social.Token{Refresh: "1//r"}}
	tok, err := Refresh(t.Context(), a)
	if err != nil || tok.Access != "ya29.b" || tok.Refresh != "1//r" {
		t.Fatalf("token %+v, %v", tok, err)
	}
	f.JSON(tokenRoute, 400, `{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`)
	if _, err = Refresh(t.Context(), a); social.KindOf(err) != social.Auth {
		t.Errorf("a revoked token gave %v", err)
	}
}

func TestReadError(t *testing.T) {
	for _, c := range []struct {
		name, body, code, text string
		status                 int
		kind                   social.Kind
	}{
		{"expired", `{"error":{"code":401,"message":"Request had invalid authentication credentials.","status":"UNAUTHENTICATED","errors":[{"message":"Invalid Credentials","domain":"global","reason":"authError"}]}}`,
			"authError", "expired", 401, social.Auth},
		{"scope", `{"error":{"code":403,"message":"Request had insufficient authentication scopes.","status":"PERMISSION_DENIED","errors":[{"reason":"insufficientPermissions"}],"details":[{"reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT"}]}}`,
			"insufficientPermissions", "permission", 403, social.Auth},
		{"quota", `{"error":{"code":403,"message":"The request cannot be completed because you have exceeded your quota.","errors":[{"domain":"youtube.quota","reason":"quotaExceeded"}]}}`,
			"quotaExceeded", "quota", 403, social.RateLimit},
		{"no access", `{"error":{"code":429,"message":"Quota exceeded for quota metric 'Requests'","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","metadata":{"quota_limit_value":"0"}}]}}`,
			"RATE_LIMIT_EXCEEDED", "access", 429, social.Invalid},
		{"disabled", `{"error":{"code":403,"message":"YouTube Data API v3 has not been used in project 1 before or it is disabled.","status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED","metadata":{"activationUrl":"https://console.developers.google.com/apis/api/youtube.googleapis.com"}}]}}`,
			"SERVICE_DISABLED", "console.developers", 403, social.Invalid},
		{"other", `{"error":{"code":400,"message":"Request contains an invalid argument.","status":"INVALID_ARGUMENT"}}`,
			"INVALID_ARGUMENT", "invalid argument", 400, social.Invalid},
		{"down", `{"error":{"code":503,"message":"The service is currently unavailable.","status":"UNAVAILABLE"}}`,
			"UNAVAILABLE", "problem", 503, social.Transient},
	} {
		f := socialtest.NewFake(t)
		f.JSON("GET api.test/x", c.status, c.body)
		_, err := social.Call(t.Context(), social.Request{URL: "https://api.test/x"}, nil, ReadError)
		var e *social.Error
		if !errors.As(err, &e) || e.Kind != c.kind || e.Code != c.code || !strings.Contains(e.Error(), c.text) {
			t.Errorf("%s: %+v", c.name, e)
		}
	}
}
