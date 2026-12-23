package googlebusiness

import (
	"context"
	"net/url"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// Variables so tests do not wait.
var (
	pollEvery = 5 * time.Second
	pollMax   = time.Minute
)

const statePost = "post" // resource name of the created post

type localPost struct {
	Name    string    `json:"name"`
	Summary string    `json:"summary"`
	State   string    `json:"state"`
	URL     string    `json:"searchUrl"`
	Created time.Time `json:"createTime"`
	Media   []struct {
		Google string `json:"googleUrl"`
	} `json:"media"`
}

// Publish implements social.Provider. Google checks the post after accepting
// it, so the result is read back to catch a rejection.
func (Provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	if p.State[statePost] == "" {
		body, err := describe(a, p)
		if err != nil {
			return nil, err
		}
		var made localPost
		if err := call(ctx, a, social.Request{URL: parent(a) + "/localPosts", JSON: body, Publishes: true}, &made); err != nil {
			return nil, err
		}
		if err := p.Save(statePost, made.Name); err != nil {
			return nil, err
		}
	}
	var post localPost
	var failed error
	err := social.Poll(ctx, pollEvery, pollMax, func() (bool, error) {
		failed = call(ctx, a, social.Request{URL: v4 + p.State[statePost]}, &post)
		return post.State != "PROCESSING", failed
	})
	if k := social.KindOf(failed); failed != nil && (k == social.Transient || k == social.RateLimit) {
		return nil, failed // the next attempt only repeats this check
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if post.State == "REJECTED" {
		if err := p.Save(statePost, ""); err != nil {
			return nil, err
		}
		return nil, social.Errf(social.Invalid, "Google rejected this post because of its content policy.").
			WithFix("Change the text, link or photo and try again. Google may reject phone numbers in the text.")
	}
	out := &social.Published{ID: p.State[statePost], URL: post.URL}
	if failed != nil {
		out.Warnings = append(out.Warnings, "Google took the post, but Vocero could not check whether it is visible: "+failed.Error())
	} else if err != nil {
		out.Warnings = append(out.Warnings, "Google is still checking this post, so it may take a while to appear.")
	}
	return out, nil
}

// Check implements social.Checker.
func (Provider) Check(a *social.Account, p *social.Post) error {
	_, err := describe(a, p)
	return err
}

func describe(a *social.Account, p *social.Post) (map[string]any, error) {
	body := map[string]any{}
	if a.Meta["language"] != "" {
		body["languageCode"] = a.Meta["language"]
	}
	if p.Text != "" {
		body["summary"] = p.Text
	}
	topic := p.Options.Str("topic", "standard")
	switch topic {
	case "standard":
		body["topicType"] = "STANDARD"
	case "event", "offer":
		event, err := event(p.Options, topic)
		if err != nil {
			return nil, err
		}
		body["topicType"], body["event"] = "EVENT", event
		if topic == "offer" {
			body["topicType"] = "OFFER"
			offer := map[string]string{}
			for option, field := range map[string]string{"coupon": "couponCode", "redeem_url": "redeemOnlineUrl", "terms": "termsConditions"} {
				if v := p.Options.Str(option, ""); v != "" {
					offer[field] = v
				}
			}
			body["offer"] = offer
		}
	default:
		return nil, social.Errf(social.Invalid, "Google Business Profile has no post of the kind %q.", topic)
	}
	if button := p.Options.Str("button", ""); button != "" && topic != "offer" {
		cta := map[string]string{"actionType": button}
		if button != "CALL" {
			link := p.Options.Str("button_url", "")
			if link == "" {
				return nil, social.Errf(social.Invalid, "The button of this Google post needs a link.")
			}
			cta["url"] = link
		}
		body["callToAction"] = cta
	}
	if len(p.Media) > 0 {
		m := p.Media[0]
		if m.Kind != social.Image {
			return nil, social.Errf(social.Invalid, "Google Business Profile only accepts photos through its API.")
		}
		if m.URL == "" {
			return nil, social.Errf(social.Invalid, "Google downloads photos from this server, which has no public address.").
				WithFix("Set the public HTTPS address of Vocero, or post without a photo.")
		}
		body["media"] = []map[string]string{{"mediaFormat": "PHOTO", "sourceUrl": m.URL}}
	} else if p.Text == "" && topic == "standard" {
		return nil, social.Errf(social.Invalid, "Write a text or add a photo.")
	}
	return body, nil
}

func event(o social.Options, topic string) (map[string]any, error) {
	title := o.Str("event_title", "")
	if title == "" {
		return nil, social.Errf(social.Invalid, "Give the %s a title.", topic)
	}
	start, _, err := moment(o.Str("start", ""), "start", topic)
	if err != nil {
		return nil, err
	}
	end, dayOnly, err := moment(o.Str("end", ""), "end", topic)
	if err != nil {
		return nil, err
	}
	if dayOnly {
		end = end.Add(23*time.Hour + 59*time.Minute)
	}
	if !end.After(start) {
		return nil, social.Errf(social.Invalid, "The %s ends before it starts.", topic)
	}
	date := func(t time.Time) map[string]int {
		return map[string]int{"year": t.Year(), "month": int(t.Month()), "day": t.Day()}
	}
	clock := func(t time.Time) map[string]int {
		return map[string]int{"hours": t.Hour(), "minutes": t.Minute(), "seconds": 0, "nanos": 0}
	}
	return map[string]any{"title": title, "schedule": map[string]any{
		"startDate": date(start), "startTime": clock(start), "endDate": date(end), "endTime": clock(end)}}, nil
}

// moment reads a date with or without a time. Google wants local wall clock
// values, so a zone in the input is not converted.
func moment(s, which, topic string) (t time.Time, dayOnly bool, err error) {
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02T15:04:05", time.RFC3339} {
		if t, err = time.Parse(layout, s); err == nil {
			return t, false, nil
		}
	}
	if t, err = time.Parse(time.DateOnly, s); err == nil {
		return t, true, nil
	}
	return t, false, social.Errf(social.Invalid, "The %s needs a valid %s date.", topic, which).WithFix("Write it like 2026-12-31 18:00.")
}

// Edit implements social.Editor.
func (Provider) Edit(ctx context.Context, a *social.Account, postID, text string) error {
	return call(ctx, a, social.Request{Method: "PATCH", URL: v4 + postID, Query: url.Values{"updateMask": {"summary"}},
		JSON: map[string]string{"summary": text}}, nil)
}

// Delete implements social.Deleter.
func (Provider) Delete(ctx context.Context, a *social.Account, postID string) error {
	err := call(ctx, a, social.Request{Method: "DELETE", URL: v4 + postID}, nil)
	if e, ok := err.(*social.Error); ok && e.Status == 404 {
		return nil // already gone
	}
	return err
}

// RecentPosts implements social.PostLister.
func (Provider) RecentPosts(ctx context.Context, a *social.Account, since time.Time, limit int) ([]social.ExternalPost, error) {
	var out []social.ExternalPost
	q := url.Values{"pageSize": {"100"}}
	for {
		var page struct {
			Posts []localPost `json:"localPosts"`
			Next  string      `json:"nextPageToken"`
		}
		if err := call(ctx, a, social.Request{URL: parent(a) + "/localPosts", Query: q}, &page); err != nil {
			return nil, err
		}
		fresh := false
		for _, v := range page.Posts {
			if v.Created.Before(since) || v.State == "REJECTED" {
				continue
			}
			fresh = true
			if limit > 0 && len(out) == limit {
				return out, nil
			}
			post := social.ExternalPost{ID: v.Name, URL: v.URL, Text: v.Summary, At: v.Created}
			if len(v.Media) > 0 {
				post.Image = v.Media[0].Google
			}
			out = append(out, post)
		}
		// Google does not document an order, so a page without anything
		// recent is what ends the search.
		if page.Next == "" || !fresh {
			return out, nil
		}
		q.Set("pageToken", page.Next)
	}
}
