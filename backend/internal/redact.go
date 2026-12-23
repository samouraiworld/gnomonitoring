package internal

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// redactedMark replaces the secret part of a webhook URL in log lines.
const redactedMark = "<redacted>"

// RedactWebhookURL returns webhookURL for a log line, without its secret: a
// Discord or Slack webhook URL carries its token in the path, and anyone
// holding it can post to the channel. It keeps the scheme, the host and the
// non-secret ids of the two known path shapes only (Discord
// /api[/v<n>]/webhooks/<numeric id>, Slack /services/<team>/<bot> with
// upper-case alphanumeric ids) and replaces the rest, query included, with
// "<redacted>". Any other path is dropped whole. A URL that does not parse,
// or has no host, gives "<redacted>".
func RedactWebhookURL(webhookURL string) string {
	u, err := url.Parse(webhookURL)
	if err != nil || u.Host == "" {
		return redactedMark
	}
	segs := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	keep := 0
	switch {
	case len(segs) > 0 && segs[0] == "api":
		i := 1
		if len(segs) > i && isAPIVersion(segs[i]) {
			i++
		}
		if len(segs) > i+1 && segs[i] == "webhooks" && isDigits(segs[i+1]) {
			keep = i + 2
		}
	case len(segs) > 2 && segs[0] == "services" && isUpperAlnum(segs[1]) && isUpperAlnum(segs[2]):
		keep = 3
	}
	if keep > len(segs)-1 {
		keep = len(segs) - 1 // the last segment is always redacted
	}
	out := u.Scheme + "://" + u.Host
	if keep > 0 {
		out += "/" + strings.Join(segs[:keep], "/")
	}
	return out + "/" + redactedMark
}

// isAPIVersion matches a Discord API version segment such as "v10".
func isAPIVersion(s string) bool { return len(s) > 1 && s[0] == 'v' && isDigits(s[1:]) }

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func isUpperAlnum(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// scrubURLError rewrites a *url.Error inside err (what http.Client returns
// on a transport failure) so its message quotes no secret: the URL becomes
// its RedactWebhookURL form, and the wrapped cause keeps its text only when
// it is a network error or a timeout (those name a host or an address, never
// a path); any other cause, such as a bad redirect Location quoted in full,
// is replaced by its Go type. Call it before wrapping err: fmt.Errorf
// copies the message it wraps.
func scrubURLError(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	ue.URL = RedactWebhookURL(ue.URL)
	var netErr net.Error
	var opErr *net.OpError
	var dnsErr *net.DNSError
	switch {
	case ue.Err == nil:
	case errors.As(ue.Err, &opErr), errors.As(ue.Err, &dnsErr):
	case errors.As(ue.Err, &netErr) && netErr.Timeout():
	case errors.Is(ue.Err, errRefusedAddress):
	default:
		ue.Err = fmt.Errorf("%T", ue.Err)
	}
	return err
}
