package x

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// Prices in US dollars, from docs.x.com/x-api/getting-started/pricing. X lists
// no price for deleting a post or hiding a reply, so those are the closest.
const (
	pricePost     = 0.015
	priceLinkPost = 0.200
	priceAltText  = 0.005
	priceMessage  = 0.015
	priceAct      = 0.015 // repost
	priceUndo     = 0.010 // take a repost back, delete
	priceManage   = 0.005 // bookmark, hide

	priceReadOwn     = 0.001 // the account's own posts and mentions, when it owns the app
	priceReadPost    = 0.005
	priceReadUser    = 0.010
	priceReadMessage = 0.010
)

// read counts things X returned. It charges once per day for each of them.
func read(a *social.Account, what, id string, usd float64) {
	a.Charge("read "+time.Now().UTC().Format(time.DateOnly)+" "+what+" "+id, usd)
}

// did counts one request that changed something.
func did(a *social.Account, what string, usd float64) {
	a.Charge(what+" "+strconv.FormatInt(time.Now().UnixNano(), 36), usd)
}

// readOwn is the price of the account's own posts and mentions.
func readOwn(a *social.Account) float64 {
	if owner := strings.TrimPrefix(strings.TrimSpace(a.App["owner"]), "@"); owner != "" && strings.EqualFold(owner, a.Username) {
		return priceReadOwn
	}
	return priceReadPost
}

func priceOf(text string) float64 {
	if len(links(text)) > 0 {
		return priceLinkPost
	}
	return pricePost
}

// Cost prices the main post, its thread and its replies. X bills each one.
func (provider) Cost(a *social.Account, p *social.Post) (float64, string) {
	if viaBuffer(a) {
		return 0, ""
	}
	texts, alts := []string{}, 0
	count := func(media []social.Media) {
		for _, m := range media {
			if m.Alt != "" {
				alts++
			}
		}
	}
	text, replies := split(p)
	texts = append(append(texts, text), replies...)
	count(p.Media)
	for _, t := range p.Thread {
		texts = append(texts, t.Text)
		count(t.Media)
	}
	plain, linked := 0, 0
	for _, t := range texts {
		if len(links(t)) > 0 {
			linked++
		} else {
			plain++
		}
	}
	var why []string
	if linked > 0 {
		why = append(why, plural(linked, "post")+" with a link at "+social.Dollars(priceLinkPost))
	}
	if plain > 0 {
		why = append(why, plural(plain, "post")+" at "+social.Dollars(pricePost))
	}
	if alts > 0 {
		why = append(why, plural(alts, "image description")+" at "+social.Dollars(priceAltText))
	}
	usd := float64(linked)*priceLinkPost + float64(plain)*pricePost + float64(alts)*priceAltText
	if plain == 1 && len(why) == 1 {
		return usd, "" // nothing to explain
	}
	s := strings.ToUpper(why[0][:1]) + strings.Join(why, ", ")[1:] + "."
	if linked > 0 {
		s += " Without links it would cost " + social.Dollars(usd-float64(linked)*(priceLinkPost-pricePost)) + "."
	}
	return usd, s
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// bareLink matches the common domains X turns into links without https://.
// It leaves out rare ones, where a sentence is more likely than an address.
var bareLink = regexp.MustCompile(`(?i)^(?:[a-z0-9][a-z0-9-]*\.)+(?:com|net|org|info|biz|co|tv|io|ai|app|dev|xyz|shop|store|online|site|blog|news|tech|cloud|link|page)(?:/\S*)?$`)

// links returns the web addresses in text as X would link them.
func links(text string) []string {
	out := social.URLPattern.FindAllString(text, -1)
	for i, l := range out {
		out[i] = strings.TrimRight(l, ".,;:!?)")
	}
	for _, w := range strings.Fields(social.URLPattern.ReplaceAllString(text, " ")) {
		if w = strings.Trim(w, `.,;:!?()"'`); bareLink.MatchString(w) {
			out = append(out, w)
		}
	}
	return out
}

var spaces = regexp.MustCompile(`[ \t]{2,}`)

// split separates what goes in the main post from the replies under it: the
// first comment, and the links when link_in_reply asks for that.
func split(p *social.Post) (text string, replies []string) {
	text = p.Text
	if p.FirstComment != "" {
		replies = append(replies, p.FirstComment)
	}
	if !p.Options.Bool("link_in_reply", false) {
		return text, replies
	}
	found := links(text)
	rest := text
	for _, l := range found {
		rest = strings.Replace(rest, l, "", 1)
	}
	rest = strings.TrimSpace(spaces.ReplaceAllString(rest, " "))
	if len(found) == 0 || rest == "" && len(p.Media) == 0 {
		return text, replies // nothing to move, or nothing would be left
	}
	moved := strings.Join(found, "\n")
	if len(replies) > 0 && social.Count(replies[0]+"\n\n"+moved, social.XWeighted) <= 280 {
		return rest, []string{replies[0] + "\n\n" + moved} // one reply is cheaper than two
	}
	return rest, append([]string{moved}, replies...)
}
