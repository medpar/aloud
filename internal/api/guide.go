package api

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/medpar/vocero/internal/social"
)

//go:embed skill.md
var skill string

// Skill is the instructions file agents install, with the address filled in.
func Skill(url string) string { return strings.ReplaceAll(skill, "{{url}}", url) }

// Guide is llms.txt: everything an agent needs to use the API without MCP.
func (s *Server) Guide() string {
	var b strings.Builder
	url := s.app.URL
	fmt.Fprintf(&b, `# Vocero

> Self-hosted social media: schedule and publish posts, answer comments and messages, automate and measure, on %d networks. Made for AI agents.

- MCP server: %s/mcp (sign in, or send an API key as a bearer token)
- REST API: %s/v1, described in %s/openapi.json
- Skill for agents: %s/skill.md
- Key: Authorization: Bearer voc_… Create one in Settings, API keys.

## The one request that matters

`+"```"+`
curl %s/v1/posts -H "Authorization: Bearer $VOCERO_KEY" -d '{
  "text": "We just shipped version 2.",
  "to": ["x", "linkedin:acme"],
  "at": "tomorrow 09:00",
  "media": ["https://example.com/cover.png"],
  "custom": {"x": {"text": "Version 2 is out."}}
}'
`+"```"+`

at is now, queue, a time, or absent for a draft. Errors say what is wrong (message) and what to do (fix).

## Networks

`, len(social.All()), url, url, url, url, url)
	for _, p := range social.All() {
		fmt.Fprintf(&b, "- %s (`%s`): %s\n", p.Name, p.ID, strings.Join(p.Features, ", "))
	}
	group := ""
	for _, o := range s.ops {
		if o.group != group {
			group = o.group
			fmt.Fprintf(&b, "\n## %s\n\n", group)
		}
		fmt.Fprintf(&b, "- `%s %s` %s\n", o.method, o.path, o.summary)
	}
	return b.String()
}
