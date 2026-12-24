// Command docs prints docs/networks.md from what the adapters say about
// themselves, so the page and the app never disagree. Run it with make docs.
package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/medpar/aloud/internal/social"
	_ "github.com/medpar/aloud/internal/social/all"
)

const intro = `<!-- Made by "make docs" from the adapters. Do not edit it here. -->

# Connect a network

Open **Accounts** and choose the network under **Add an account**. Aloud shows the same steps you find here, with your own addresses filled in.

Most networks want you to create a developer app of your own. It is free, you do it once, and it means that nobody stands between you and the network. Bluesky, Mastodon, Telegram, Discord and Slack need no app and connect in a minute or two, so they are a good place to start.

**Public address.** Some networks download your pictures from your server or call it when something happens. They need ` + "`ALOUD_URL`" + ` to be a public HTTPS address. [Run it on a server](deploy.md) shows how.

**Keys as variables.** You can enter the app keys in Aloud, where they are stored encrypted, or set them as environment variables. Variables win.

## What each network allows

| Network | Comments | Private messages | Results | Edit | Delete | Public address |
| --- | --- | --- | --- | --- | --- | --- |
`

func main() {
	fmt.Print(intro)
	all := social.All()
	for _, n := range all {
		has := func(f ...string) string {
			for _, x := range f {
				if slices.Contains(n.Features, x) {
					return "Yes"
				}
			}
			return "No"
		}
		results := "No"
		switch {
		case slices.Contains(n.Features, "post_metrics"):
			results = "Yes"
		case slices.Contains(n.Features, "account_metrics"):
			results = "Account only"
		}
		comments := has("comments")
		if has("reviews") == "Yes" {
			comments = "Reviews"
		}
		public := "Not needed"
		if n.Callback {
			public = "Needed"
		}
		fmt.Printf("| [%s](#%s) | %s | %s | %s | %s | %s | %s |\n", n.Name, strings.ReplaceAll(strings.ToLower(n.Name), " ", "-"), comments, has("messages"), results, has("edit"), has("delete"), public)
	}
	for _, n := range all {
		fmt.Printf("\n## %s\n\n", n.Name)
		fill := strings.NewReplacer("{callback}", "`https://your-address/connect/callback`", "{webhook}", "`https://your-address/hooks/"+n.ID+"`", "{verify}", "shown in Aloud", "<", "&lt;", "@[Name](urn:li:organization:123)", "`@[Name](urn:li:organization:123)`",
			"return here", "return to Aloud", "secret here", "secret into Aloud", "secret key here", "secret key into Aloud", "from the Auth tab here", "from the Auth tab into Aloud", " here", " in Aloud")
		for i, s := range n.Setup {
			fmt.Printf("%d. %s\n", i+1, fill.Replace(s))
		}
		where, _, _ := strings.Cut(strings.TrimPrefix(n.SetupURL, "https://"), "?")
		fmt.Printf("\nThe link: [%s](%s)\n\n", strings.TrimSuffix(where, "/"), n.SetupURL)
		for _, s := range n.Notes {
			fmt.Println("- " + fill.Replace(s))
		}
		var keys []string
		for _, f := range n.App {
			if f.Key != "webhook_secret" && f.Key != "verify_token" { // Aloud makes these
				keys = append(keys, "`ALOUD_"+strings.ToUpper(n.ID+"_"+f.Key)+"`")
			}
		}
		if len(keys) > 0 {
			fmt.Printf("\nVariables: %s\n", strings.Join(keys, ", "))
		}
	}
}
