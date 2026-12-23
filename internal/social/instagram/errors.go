package instagram

import (
	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/meta"
)

// faults explains the codes of instagram-graph-api/reference/error-codes and
// of the messaging guide. The status of a failed container uses them too.
var faults = meta.Faults{
	"2207001": {Kind: social.Transient, Message: "Instagram had a temporary problem."},
	"2207003": {Kind: social.Transient, Message: "Instagram took too long to download the media."},
	"2207032": {Kind: social.Transient, Message: "Instagram could not take the media this time."},
	"2207053": {Kind: social.Transient, Message: "Instagram could not take the media this time."},
	"2207020": {Kind: social.Transient, Message: "Instagram dropped the upload. It will be sent again."},
	"2207008": {Kind: social.Transient, Message: "Instagram was not ready to publish the media."},
	"2207027": {Kind: social.Transient, Message: "Instagram was still processing the media."},
	"2207004": {Kind: social.Invalid, Message: "The image is too large for Instagram.", Fix: "Use a JPEG of at most 8 MB."},
	"2207005": {Kind: social.Invalid, Message: "Instagram does not accept this image format.", Fix: "Use a JPEG."},
	"2207006": {Kind: social.Invalid, Message: "Instagram no longer finds the media of this post.", Fix: "Reconnect the account, then create the post again."},
	"2207009": {Kind: social.Invalid, Message: "The shape of the image does not fit the Instagram feed.", Fix: "Crop it to between 4:5 and 1.91:1, or post it as a story."},
	"2207010": {Kind: social.Invalid, Message: "The caption is too long for Instagram.", Fix: "Use at most 2,200 characters, 30 hashtags and 20 mentions."},
	"2207023": {Kind: social.Invalid, Message: "Instagram does not know this kind of media."},
	"2207026": {Kind: social.Invalid, Message: "Instagram does not accept this video format.", Fix: "Export the video as MP4 with H.264 and AAC."},
	"2207028": {Kind: social.Invalid, Message: "Instagram does not accept this number of files in a carousel.", Fix: "Use fewer files."},
	"2207040": {Kind: social.Invalid, Message: "The post tags or mentions too many people.", Fix: "Use at most 20 mentions."},
	"2207042": {Kind: social.RateLimit, Message: "This account reached the number of posts Instagram allows through apps in 24 hours."},
	"2207050": {Kind: social.Auth, Message: "Instagram restricted this account.", Fix: "Open the Instagram app, do what it asks, then reconnect the account."},
	"2207051": {Kind: social.Invalid, Message: "Instagram blocked this because it looked like spam.", Fix: "Wait some hours and change the text before you try again."},
	"2207052": {Kind: social.Invalid, Message: "Instagram could not download the media from this server.", Fix: "Check that the public address opens from outside your network, over HTTPS and without a login."},
	"2207057": {Kind: social.Invalid, Message: "The cover frame is after the end of the video.", Fix: "Choose an earlier frame."},
	"2534022": {Kind: social.Invalid, Message: "More than 24 hours passed since this person last wrote, and Instagram allows no answer after that.", Fix: "Answer in the Instagram app, or wait until they write again."},
	"551":     {Kind: social.Invalid, Message: "This person cannot receive messages from this account right now."},
}
