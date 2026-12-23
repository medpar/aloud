package slack

import (
	"context"
	"errors"
	"strings"

	"github.com/medpar/vocero/internal/social"
)

// loginWebhook checks the URL by sending nothing: Slack complains about the
// missing text when the webhook works, and about the webhook when it does not.
func loginWebhook(ctx context.Context, hook string) ([]social.Account, error) {
	m := webhookURL.FindStringSubmatch(hook)
	if m == nil {
		return nil, social.Errf(social.Invalid, "That is not a Slack webhook URL.").WithFix("It starts with https://hooks.slack.com/services/.")
	}
	a := social.Account{
		Platform: "slack", ExternalID: m[1] + "/" + m[2], Name: "Incoming webhook", Username: m[1],
		Token: social.Token{Access: m[3]}, Meta: map[string]string{"via": "webhook"},
	}
	if err := sendHook(ctx, &a, map[string]any{}, false); err != nil && social.KindOf(err) != social.Invalid {
		return nil, err
	}
	return []social.Account{a}, nil
}

func sendHook(ctx context.Context, a *social.Account, body map[string]any, publishes bool) error {
	r := social.Request{URL: "https://hooks.slack.com/services/" + a.ExternalID + "/" + a.Token.Access, JSON: body, Publishes: publishes}
	_, err := social.Call(ctx, r, nil, readHookError)
	var e *social.Error
	if errors.As(err, &e) && e.Err != nil {
		// The secret is part of the address, and Go puts it in errors.
		e.Err = errors.New(strings.ReplaceAll(e.Err.Error(), a.Token.Access, "<token>"))
	}
	return err
}

// readHookError reads webhook failures, which are a single word of plain text.
func readHookError(r *social.Response, e *social.Error) {
	word := strings.TrimSpace(string(r.Body))
	if len(word) > 80 || strings.ContainsAny(word, "<{ ") {
		return
	}
	e.Code = word
	switch word {
	case "no_service", "no_service_id", "no_team", "invalid_token", "no_active_hooks", "team_disabled", "channel_not_found", "user_not_found":
		e.Kind, e.Message = social.Auth, "This Slack webhook no longer works."
		e.Fix = "Create a new one in your Slack app and connect it."
	case "channel_is_archived":
		e.Kind, e.Message = social.Auth, "The channel of this Slack webhook is archived."
	case "action_prohibited", "posting_to_general_channel_denied":
		e.Kind, e.Message = social.Invalid, "The workspace's settings do not let this webhook post."
		e.Fix = "Ask a workspace admin to allow it."
	case "":
	default:
		if e.Kind == social.Invalid {
			e.Message = "Slack refused the message: " + strings.ReplaceAll(word, "_", " ") + "."
		}
	}
}

// publishWebhook sends one message. Slack only answers "ok", so the post has
// no id and nothing can be done with it later.
func publishWebhook(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	switch {
	case len(p.Media) > 0:
		return nil, social.Errf(social.Unsupported, "A Slack webhook cannot send files.").WithFix("Connect Slack with a bot token instead.")
	case len(p.Thread) > 0:
		return nil, social.Errf(social.Unsupported, "A Slack webhook cannot write a thread.").WithFix("Connect Slack with a bot token instead.")
	}
	if p.State["sent"] == "" {
		body, err := message(p.Text, p.Options)
		if err != nil {
			return nil, err
		}
		if text, ok := body["markdown_text"]; ok {
			// Webhooks know Markdown only as a block.
			delete(body, "markdown_text")
			body["text"] = escape(p.Text, false)
			body["blocks"] = []any{map[string]any{"type": "markdown", "text": text}}
		}
		if t := p.Options.Str("thread", ""); t != "" {
			_, ts, err := messageLink(t)
			if err != nil {
				return nil, err
			}
			body["thread_ts"] = ts
		}
		if err := sendHook(ctx, a, body, true); err != nil {
			return nil, err
		}
		if err := p.Save("sent", "yes"); err != nil {
			return nil, err
		}
	}
	out := &social.Published{}
	if p.FirstComment != "" {
		out.Warnings = append(out.Warnings, "The post is live, but a Slack webhook cannot add the first comment.")
	}
	return out, nil
}
