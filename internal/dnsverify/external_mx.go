package dnsverify

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"
)

// LookupMXExternal resolves name's MX targets against the external resolvers,
// for the reason LookupNSExternal gives: the box's own recursor answers from its
// local zones, not the public delegation.
//
// Targets are lowercased without the trailing dot, in preference order. As with
// LookupNSExternal, queried=false means no resolver answered (inconclusive) and
// a definitive "no MX" is (nil, true).
func LookupMXExternal(ctx context.Context, name string) (targets []string, queried bool) {
	for _, addr := range externalResolvers {
		for _, proto := range []string{"udp", "tcp"} {
			r := newDirectResolver(addr, proto)
			lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			mxs, err := r.LookupMX(lookupCtx, name)
			cancel()
			if err == nil {
				out := make([]string, 0, len(mxs))
				for _, mx := range mxs {
					out = append(out, strings.ToLower(strings.TrimSuffix(mx.Host, ".")))
				}
				return out, true
			}
			var derr *net.DNSError
			if errors.As(err, &derr) && derr.IsNotFound {
				return nil, true
			}
		}
	}
	return nil, false
}
