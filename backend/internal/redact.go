package internal

import (
	"errors"
	"net/url"
	"strings"
)

// redactedMark replaces the secret part of a webhook URL in log lines.
const redactedMark = "<redacted>"

// RedactWebhookURL returns webhookURL for a log line, without its secret: a
// Discord or Slack webhook URL carries its token in the path, and anyone
// holding it can post to the channel. It keeps the scheme, the host and the
// non-secret ids (Discord .../webhooks/<id>, Slack /services/<team>/<bot>)
// and replaces the rest, query included, with "<redacted>". Any other path is
// dropped whole. A URL that does not parse, or has no host, gives
// "<redacted>".
func RedactWebhookURL(webhookURL string) string {
	u, err := url.Parse(webhookURL)
	if err != nil || u.Host == "" {
		return redactedMark
	}
	segs := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if len(segs) == 1 && segs[0] == "" {
		segs = nil
	}
	keep := 0
	for i, seg := range segs {
		if seg == "webhooks" {
			keep = i + 2 // Discord: /api[/v10]/webhooks/<id>/<token>[/slack|/github]
			break
		}
	}
	if len(segs) > 0 && segs[0] == "services" {
		keep = 3 // Slack: /services/<team>/<bot>/<token>
	}
	if keep > len(segs)-1 {
		keep = len(segs) - 1 // the last segment is always redacted
	}
	if keep < 0 {
		keep = 0
	}
	out := u.Scheme + "://" + u.Host
	if keep > 0 {
		out += "/" + strings.Join(segs[:keep], "/")
	}
	return out + "/" + redactedMark
}

// scrubURLError rewrites the URL of a *url.Error inside err (what
// http.Client returns on a transport failure) to its RedactWebhookURL form,
// since the error message quotes it, and returns err.
func scrubURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		ue.URL = RedactWebhookURL(ue.URL)
	}
	return err
}
