//go:build darwin

package main

import (
	"encoding/xml"
	"strings"
	"testing"
)

// TestLaunchAgentPlist: generates valid XML with KeepAlive.SuccessfulExit=false, RunAtLoad=true, the daemon run
// arguments, and properly XML-escaped paths.
func TestLaunchAgentPlist(t *testing.T) {
	data, err := launchAgentPlist("/usr/local/bin/tack", "/Users/a&b/.config/tack/config.toml", "/Users/a&b/.local/share/tack/logs/daemon.log")
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	for _, want := range []string{
		"<string>dev.tack.daemon</string>",
		"<string>/usr/local/bin/tack</string>",
		"<string>daemon</string>",
		"<string>run</string>",
		"<string>-config</string>",
		"<string>/Users/a&amp;b/.config/tack/config.toml</string>",
		"<key>SuccessfulExit</key>\n\t\t<false/>",
		"<key>RunAtLoad</key>\n\t<true/>",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("plist missing %q:\n%s", want, s)
		}
	}
	var root any
	if err := xml.Unmarshal(data, &root); err != nil {
		t.Fatalf("invalid XML: %v\n%s", err, s)
	}
}
