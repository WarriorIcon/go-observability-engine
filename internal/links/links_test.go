// Check the workload and local browser policies for creating and resolving short links.

package links

import (
	"strings"
	"testing"
)

func TestAllowedDestination(t *testing.T) {
	workload := Store{}
	browser := Store{AllowPublicDomains: true}
	for _, url := range []string{"https://example.com", "https://example.com/alpha?a=b", "https://EXAMPLE.com/beta"} {
		if !workload.allowed(url) || !browser.allowed(url) {
			t.Errorf("unexpected rejection of %q", url)
		}
	}
	for _, url := range []string{
		"https://www.google.com/", "https://google.com", "https://go.dev/doc/",
		"https://Foo-23.co.uk/docs?q=test%20link#top",
	} {
		if !browser.allowed(url) || workload.allowed(url) {
			t.Errorf("expected %q only on the local browser listener", url)
		}
	}
	for _, url := range []string{
		"", "http://example.com", "//example.com", "https://example.com:1234",
		"https://example.com.evil.test", "https://example.com@evil.test",
		"https://user:pass@example.com", "https://example.com/a\r\nAnother-Header: yes",
		"https://example.com/a b", "https://example.com\\@otherhost", "https://example.com/#\n",
		"https://www.google.com@go.dev", "https://google.com:", "https://google.com:443",
		"https://google.com\\@go.dev", "https://google.com./", "https://goo..com",
		"https://-abc.com", "https://abc-.com", "https://" + strings.Repeat("a", 64) + ".org",
		"https://127.0.0.1", "https://[::1]", "https://2130706433", "https://127.1",
		"https://0x7f000001", "https://localhost", "https://app.Localhost", "https://host.local",
		"https://metadata.google.internal", "https://db.home.arpa", "https://untrusted.invalid",
	} {
		if workload.allowed(url) || browser.allowed(url) {
			t.Errorf("allowed %q", url)
		}
	}
}
