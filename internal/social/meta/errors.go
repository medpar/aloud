package meta

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// Faults explains error codes. Keys are subcodes, codes or the names some
// status fields use.
type Faults map[string]social.Error

const (
	reconnect = "Reconnect the account."
	allowAll  = "Reconnect the account and accept every permission."
)

var (
	expired  = social.Error{Kind: social.Auth, Message: "The connection to this account has expired or was revoked.", Fix: reconnect}
	denied   = social.Error{Kind: social.Auth, Message: "The connection lacks the permission this needs.", Fix: allowAll}
	throttle = social.Error{Kind: social.RateLimit, Message: "Meta is limiting how much this app can do right now."}
	hiccup   = social.Error{Kind: social.Transient, Message: "Meta had a temporary problem."}
)

// common holds the codes every Graph API shares.
var common = Faults{
	"-2": hiccup, "-1": hiccup, "1": hiccup, "2": hiccup,
	"3": denied, "10": denied,
	"4": throttle, "17": throttle, "32": throttle, "341": throttle, "613": throttle,
	"80001": throttle, "80002": throttle, "80006": throttle,
	"102": expired, "190": expired,
	"459":     {Kind: social.Auth, Message: "Meta wants this person to confirm their account.", Fix: "Sign in at facebook.com, follow the instructions there, then reconnect the account."},
	"464":     {Kind: social.Auth, Message: "Meta wants this person to confirm their account.", Fix: "Sign in at facebook.com, follow the instructions there, then reconnect the account."},
	"492":     {Kind: social.Auth, Message: "The person who connected this Page no longer has a role on it.", Fix: "Reconnect it with someone who manages the Page."},
	"33":      {Kind: social.Invalid, Message: "This item no longer exists, or this account cannot see it."},
	"368":     {Kind: social.Invalid, Message: "Meta blocked this because it looked like spam or against its rules.", Fix: "Change the text or wait some hours before you try again."},
	"506":     {Kind: social.Invalid, Message: "This is the same as the last post, and Meta does not publish duplicates.", Fix: "Change the text."},
	"1609005": {Kind: social.Invalid, Message: "Meta could not read the link in this post.", Fix: "Check that the link opens without signing in."},
}

// numbered matches the "(#100) " some messages start with.
var numbered = regexp.MustCompile(`^\(#\d+\)\s*`)

// Read is the social.ErrorReader of a Graph API.
func (f Faults) Read(r *social.Response, e *social.Error) {
	var body struct {
		Error *struct {
			Message   string `json:"message"`
			Code      int    `json:"code"`
			Subcode   int    `json:"error_subcode"`
			Transient bool   `json:"is_transient"`
			UserMsg   string `json:"error_user_msg"`
		} `json:"error"`
		// The token endpoints of Instagram and Threads answer without a wrapper.
		SignIn string `json:"error_message"`
	}
	if json.Unmarshal(r.Body, &body) != nil {
		return
	}
	g := body.Error
	if g == nil {
		if body.SignIn != "" {
			e.Message, e.Fix = "Meta refused the sign-in: "+sentence(body.SignIn), "Check the app id, the app secret and the redirect URL, then connect again."
		}
		return
	}
	// The core never retries a publish that failed without a clear answer, and
	// "temporary problem" is not one: the post may be live.
	unsure := e.Kind == social.Uncertain
	code, sub := strconv.Itoa(g.Code), strconv.Itoa(g.Subcode)
	e.Code = code
	if g.Subcode != 0 {
		e.Code += "/" + sub
	}
	known, ok := f.find(sub, code)
	switch {
	case ok:
		e.Kind, e.Message, e.Fix = known.Kind, known.Message, known.Fix
	case g.Code >= 200 && g.Code <= 299:
		e.Kind, e.Message, e.Fix = denied.Kind, denied.Message, denied.Fix
	case g.Transient:
		e.Kind, e.Message = hiccup.Kind, hiccup.Message
	case g.UserMsg != "":
		e.Message = sentence(g.UserMsg)
	case g.Message != "":
		e.Message = "Meta refused this: " + sentence(numbered.ReplaceAllString(g.Message, ""))
	}
	if unsure && e.Kind == social.Transient {
		e.Kind, e.Fix = social.Uncertain, "The post may be live. Check the account before you retry."
	}
	if e.Kind == social.RateLimit && e.RetryAfter == 0 {
		e.RetryAfter = regain(r.Header.Get("X-Business-Use-Case-Usage"))
	}
}

func (f Faults) find(keys ...string) (social.Error, bool) {
	for _, k := range keys {
		for _, table := range []Faults{f, common} {
			if e, ok := table[k]; ok {
				return e, true
			}
		}
	}
	return social.Error{}, false
}

// word matches the code or name inside a container's status text.
var word = regexp.MustCompile(`[A-Z]+(?:_[A-Z]+)+|\d{5,}`)

// explain turns the status text of a failed upload into an error.
func (f Faults) explain(detail string) *social.Error {
	key := word.FindString(detail)
	if e, ok := f.find(key); ok {
		e.Code = key
		return &e
	}
	e := social.Errf(social.Invalid, "Meta could not process the media.").WithFix("Export the file again as MP4 (H.264 and AAC) or JPEG, then retry.")
	if e.Code = key; detail != "" {
		e.Message = "Meta could not process the media: " + sentence(detail)
	}
	return e
}

// regain reads how long a rate limit lasts, which Meta reports in minutes.
func regain(header string) time.Duration {
	var usage map[string][]struct {
		Minutes int `json:"estimated_time_to_regain_access"`
	}
	json.Unmarshal([]byte(header), &usage)
	most := 0
	for _, limits := range usage {
		for _, l := range limits {
			most = max(most, l.Minutes)
		}
	}
	return time.Duration(most) * time.Minute
}

func sentence(s string) string {
	if s = strings.TrimSpace(s); s != "" && strings.TrimRight(s, ".!?") == s {
		s += "."
	}
	return s
}

// Code returns the network's error code of err without its subcode.
func Code(err error) string {
	var e *social.Error
	if !errors.As(err, &e) {
		return ""
	}
	code, _, _ := strings.Cut(e.Code, "/")
	return code
}

// Refused reports whether Meta said no to one object, as opposed to being
// unreachable or rejecting the token.
func Refused(err error) bool {
	code := Code(err)
	return social.KindOf(err) == social.Invalid || code == "10" || code == "3" || len(code) == 3 && code[0] == '2'
}

// Declined turns the parameters of a cancelled consent screen into an error,
// or returns nil when there is a code to exchange.
func Declined(network string, callback map[string][]string) error {
	get := func(k string) string {
		if v := callback[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	if get("code") != "" {
		return nil
	}
	if get("error") == "access_denied" {
		return social.Errf(social.Auth, "The %s permission request was declined.", network)
	}
	why := get("error_description")
	if why == "" {
		why = get("error_message") // the dialog itself failed, for example with a wrong redirect URL
	}
	if why == "" {
		why = "It sent no authorization code."
	}
	return social.Errf(social.Invalid, "%s did not authorize the connection. %s", network, sentence(why))
}
