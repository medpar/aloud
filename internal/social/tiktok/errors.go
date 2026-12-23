package tiktok

import (
	"context"
	"encoding/json"
	"time"

	"github.com/medpar/vocero/internal/social"
)

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// call sends an API request and unwraps TikTok's envelope. Some refusals (a
// banned account, a used up daily quota) come with HTTP 200, so the error
// object is checked whatever the status.
func call(ctx context.Context, a *social.Account, r social.Request, out any) error {
	r.Bearer = a.Token.Access
	var env struct {
		Data  json.RawMessage `json:"data"`
		Error apiError        `json:"error"`
	}
	_, err := social.Call(ctx, r, &env, readError)
	if err != nil {
		return err
	}
	if env.Error.Code != "" && env.Error.Code != "ok" {
		e := social.Errf(social.Invalid, "TikTok refused the request.")
		explain(env.Error, e)
		return e
	}
	if out == nil || len(env.Data) == 0 {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		e := social.Errf(social.Transient, "TikTok sent an answer Vocero could not read.")
		if r.Publishes {
			e.Kind = social.Uncertain
		}
		e.Err = err
		return e
	}
	return nil
}

func readError(r *social.Response, e *social.Error) {
	var body struct {
		Error apiError `json:"error"`
	}
	if json.Unmarshal(r.Body, &body) == nil && body.Error.Code != "" {
		explain(body.Error, e)
	}
}

func readOAuthError(r *social.Response, e *social.Error) {
	var body struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if json.Unmarshal(r.Body, &body) != nil || body.Error == "" {
		return
	}
	e.Code = body.Error
	switch body.Error {
	case "invalid_grant", "access_denied":
		e.Kind, e.Message, e.Fix = social.Auth, "The connection to TikTok has ended.", "Reconnect the account."
	case "invalid_client", "unauthorized_client":
		e.Kind, e.Message = social.Invalid, "TikTok does not accept the client key and secret."
		e.Fix = "Check both in the TikTok app settings."
	default:
		if body.Description != "" {
			e.Message = "TikTok refused the connection: " + body.Description
		}
	}
}

// explain turns TikTok's codes into words. Server errors keep the kind that
// social.Call chose, because it knows whether a post may have gone out.
func explain(in apiError, e *social.Error) {
	e.Code = in.Code
	switch in.Code {
	case "access_token_invalid", "auth_removed":
		e.Kind, e.Message, e.Fix = social.Auth, "The connection to TikTok has expired.", "Reconnect the account."
	case "scope_not_authorized", "scope_permission_missed":
		e.Kind, e.Message = social.Auth, "TikTok did not grant a permission Vocero needs for this."
		e.Fix = "Add the missing scope to your TikTok app, then reconnect the account and leave every permission on."
	case "rate_limit_exceeded":
		e.Kind, e.Message = social.RateLimit, "TikTok is rate limiting this account."
		e.RetryAfter = max(e.RetryAfter, time.Minute)
	case "spam_risk_too_many_posts":
		e.Kind, e.Message = social.RateLimit, "This account reached TikTok's daily limit of posts made through apps."
		e.RetryAfter = 3 * time.Hour
	case "spam_risk_too_many_pending_share":
		e.Kind, e.Message = social.RateLimit, "This account has 5 unfinished drafts waiting in TikTok, the most TikTok holds in 24 hours."
		e.Fix = "Post or discard a draft in the TikTok app."
		e.RetryAfter = 3 * time.Hour
	case "reached_active_user_cap":
		e.Kind, e.Message = social.RateLimit, "Your TikTok app reached its daily limit of accounts that can post."
		e.Fix = "TikTok raises the limit once it audits your app."
		e.RetryAfter = 3 * time.Hour
	case "spam_risk_user_banned_from_posting":
		e.Kind, e.Message = social.Invalid, "TikTok has banned this account from posting."
		e.Fix = "Open the TikTok app to see why."
	case "spam_risk", "spam_risk_text":
		e.Kind, e.Message = social.Invalid, "TikTok considers this post spam or against its rules."
		e.Fix = "Change the text or media and try again."
	case "unaudited_client_can_only_post_to_private_accounts":
		e.Kind, e.Message = social.Invalid, "TikTok has not audited your app, so it can only post to private accounts."
		e.Fix = "Make the TikTok account private and choose \"Only me\", or send the post to the TikTok app as a draft."
	case "privacy_level_option_mismatch":
		e.Kind, e.Message = social.Invalid, "TikTok does not offer that visibility for this account."
		e.Fix = "Choose who can see the post again."
	case "url_ownership_unverified":
		e.Kind, e.Message = social.Invalid, "TikTok only downloads photos from addresses you verified."
		e.Fix = "Verify the address of this Vocero server under URL properties in the TikTok developer portal."
	case "app_version_check_failed":
		e.Kind, e.Message = social.Invalid, "The TikTok app on this account's phone is too old to receive drafts."
		e.Fix = "Update the TikTok app to version 31.8 or later."
	case "file_format_check_failed":
		e.Kind, e.Message = social.Invalid, "TikTok does not support this file format."
		e.Fix = "Use an MP4 video with H.264, or JPEG photos."
	case "duration_check_failed":
		e.Kind, e.Message = social.Invalid, "TikTok does not accept videos of this length for this account."
	case "frame_rate_check_failed":
		e.Kind, e.Message = social.Invalid, "TikTok does not accept this frame rate. Videos need 23 to 60 frames per second."
	case "picture_size_check_failed":
		e.Kind, e.Message = social.Invalid, "TikTok does not accept these dimensions. Each side needs 360 to 4096 pixels, and photos at most 1080p."
	case "photo_pull_failed", "video_pull_failed":
		e.Kind, e.Message = social.Transient, "TikTok could not download the media from this server."
		e.Fix = "Check that the public address of Vocero opens from the internet over HTTPS."
	case "publish_cancelled":
		e.Kind, e.Message = social.Invalid, "TikTok cancelled this post."
	case "internal", "internal_error":
		if e.Kind != social.Uncertain {
			e.Kind = social.Transient
		}
		e.Message = "TikTok had an internal problem."
	default:
		if in.Message != "" {
			e.Message = "TikTok refused the request: " + in.Message
		}
	}
}
