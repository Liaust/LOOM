package buzztransport

import (
	"errors"
	"strings"
)

const defaultInboxHost = "buzz.invalid"

// InboxOrigin binds the Host header and signed HTTPS origin for inbox and
// mailbox operations. Its zero value uses buzz.invalid.
type InboxOrigin struct {
	host string
}

// NewInboxOrigin validates a bare hostname selected by the protected caller.
// It takes no network address and keeps requests on the pinned relay listener.
func NewInboxOrigin(host string) (InboxOrigin, error) {
	if len(host) > 253 || !strings.Contains(host, ".") ||
		!tenantOrigin.MatchString("https://"+host) || looksLikeInboxIPv4(host) {
		return InboxOrigin{}, errors.New("invalid Buzz inbox signed host")
	}
	return InboxOrigin{host: host}, nil
}

func (origin InboxOrigin) hostname() string {
	if origin.host == "" {
		return defaultInboxHost
	}
	return origin.host
}

// Reject dotted IPv4 spellings, including shortened, octal and hex forms.
// IPv6 and single-label spellings already fail the hostname check.
func looksLikeInboxIPv4(host string) bool {
	labels := strings.Split(host, ".")
	if len(labels) > 4 {
		return false
	}
	for _, label := range labels {
		hex, prefixed := strings.CutPrefix(label, "0x")
		if prefixed && hex != "" && strings.Trim(hex, "0123456789abcdef") == "" {
			continue
		}
		if strings.Trim(label, "0123456789") != "" {
			return false
		}
	}
	return true
}
