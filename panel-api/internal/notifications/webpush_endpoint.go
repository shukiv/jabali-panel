package notifications

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// WebPushHosts lists the browser push services a Web Push endpoint may point
// at. An entry starting with "*." matches any sub-domain of the rest, never
// the bare domain.
//
//	fcm.googleapis.com                Chrome, Edge (Chromium, Android), Opera, Brave, Samsung Internet
//	updates.push.services.mozilla.com Firefox
//	*.notify.windows.com              Edge on Windows
//	*.push.apple.com                  Safari
var WebPushHosts = []string{
	"fcm.googleapis.com",
	"updates.push.services.mozilla.com",
	"*.notify.windows.com",
	"*.push.apple.com",
}

// ErrWebPushEndpoint is returned for an endpoint that is not a browser push
// service URL.
var ErrWebPushEndpoint = errors.New("web push endpoint not allowed")

// ValidateWebPushEndpoint accepts only https URLs without credentials, on the
// default port, whose host is a name on WebPushHosts.
func ValidateWebPushEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return ErrWebPushEndpoint
	}
	if p := u.Port(); p != "" && p != "443" {
		return ErrWebPushEndpoint
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || net.ParseIP(host) != nil {
		return ErrWebPushEndpoint
	}
	for _, allowed := range WebPushHosts {
		if suffix, ok := strings.CutPrefix(allowed, "*"); ok {
			if len(host) > len(suffix) && strings.HasSuffix(host, suffix) {
				return nil
			}
		} else if host == allowed {
			return nil
		}
	}
	return ErrWebPushEndpoint
}
