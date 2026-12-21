package buzztransport

import (
	"strings"
	"testing"
)

const inboxTestHost = "relay-1.example.invalid"

func TestNewInboxOrigin(t *testing.T) {
	label := strings.Repeat("a", 63)
	longest := strings.Join([]string{label, label, label, label[:61]}, ".")
	for _, host := range []string{inboxTestHost, "a.b", "192.0.2.example", longest} {
		origin, err := NewInboxOrigin(host)
		if err != nil || origin.hostname() != host {
			t.Errorf("valid host %q was not preserved: %v", host, err)
		}
	}
	for _, host := range []string{
		"", "localhost", "Relay.example", "rélay.example", "relay。example", "relay.example.",
		".relay.example", "relay..example", "relay_example.test", "-relay.example", "relay-.example",
		"relay.example:443", "https://relay.example", "user@relay.example", "relay.example/path",
		"relay.example?x=1", "relay.example#x", `relay.example\x`, "relay%2eexample", " relay.example",
		"relay.example\n", "relay.example\x00", "relay.\texample",
		"192.0.2.1", "127.1", "127.000.0.1", "0x7f.0.0.1", "127.0x1", "2130706433", "[::1]", "::1",
		label + "a.example", longest + "a",
	} {
		if _, err := NewInboxOrigin(host); err == nil {
			t.Errorf("accepted invalid host %q", host)
		}
	}
}

func testBoundInboxOrigin(t *testing.T) InboxOrigin {
	t.Helper()
	origin, err := NewInboxOrigin(inboxTestHost)
	if err != nil {
		t.Fatal(err)
	}
	return origin
}
