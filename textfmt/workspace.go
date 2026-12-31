package textfmt

import (
	"net/url"
	"strings"
)

// WorkspaceURL never embeds credentials or reuses parameters from config.
// Return an empty link when no secure public workspace is configured.
func WorkspaceURL(base, view string) string {
	parsed, err := url.Parse(strings.TrimSpace(base))
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return ""
	}
	return strings.TrimRight(parsed.String(), "/") + "/?view=" + url.QueryEscape(view)
}
