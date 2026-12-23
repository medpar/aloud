package youtube

import (
	"context"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/google"
)

func call(ctx context.Context, a *social.Account, r social.Request, out any) error {
	r.Bearer = a.Token.Access
	_, err := social.Call(ctx, r, out, readError)
	return err
}

func readError(r *social.Response, e *social.Error) {
	google.ReadError(r, e)
	switch e.Code {
	case "quotaExceeded", "dailyLimitExceeded":
		e.Kind, e.Message = social.RateLimit, "Your Google Cloud project used up its YouTube quota for today."
		e.Fix = "It starts over at midnight Pacific time. You can ask Google for more quota."
		e.RetryAfter = untilMidnight(time.Now())
	case "rateLimitExceeded", "userRequestsExceedRateLimit", "uploadRateLimitExceeded":
		e.Kind, e.Message = social.RateLimit, "YouTube asks to slow down."
		e.RetryAfter = max(e.RetryAfter, 5*time.Minute)
	case "uploadLimitExceeded":
		e.Kind, e.Message = social.RateLimit, "This channel reached the number of videos YouTube lets it upload for now."
		e.RetryAfter = 6 * time.Hour
	case "youtubeSignupRequired":
		e.Kind, e.Message, e.Fix = social.Auth, "This Google account has no YouTube channel.", "Create a channel on YouTube, then reconnect the account."
	case "channelSuspended", "channelClosed", "accountSuspended", "authenticatedUserAccountSuspended", "authenticatedUserAccountClosed":
		e.Kind, e.Message, e.Fix = social.Auth, "YouTube has suspended or closed this channel.", "Open YouTube Studio to see why."
	case "commentsDisabled":
		e.Kind, e.Message, e.Fix = social.Invalid, "Comments are turned off for this video.", ""
	case "ineligibleAccount":
		e.Kind, e.Message = social.Invalid, "This YouTube channel cannot write comments yet."
		e.Fix = "Open YouTube with this account and finish setting up the channel."
	case "videoNotFound":
		e.Kind, e.Message, e.Fix = social.Invalid, "This video is no longer on YouTube.", ""
	}
}

// untilMidnight returns the time left until the quota starts over.
func untilMidnight(now time.Time) time.Duration {
	pacific, err := time.LoadLocation("America/Los_Angeles")
	if err != nil { // small containers ship without time zone data
		pacific = time.FixedZone("PST", -8*60*60)
	}
	t := now.In(pacific)
	return time.Date(t.Year(), t.Month(), t.Day()+1, 0, 1, 0, 0, pacific).Sub(now)
}
