package collector

import (
	"net/netip"
	"strings"
	"testing"
)

func TestParseRSSAndAtom(t *testing.T) {
	rss := `<rss xmlns:content="http://purl.org/rss/1.0/modules/content/"><channel><item><guid>one</guid><link>/a?utm_source=x&amp;id=2</link><title>Title</title><pubDate>Thu, 31 Dec 2026 10:00:00 +0800</pubDate><content:encoded><![CDATA[<p>Evidence &amp; facts</p>]]></content:encoded></item></channel></rss>`
	page, err := Parse([]byte(rss), "https://example.org/feed")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].URL != "https://example.org/a?id=2" || page.Items[0].Text != "Evidence & facts" || page.Items[0].Published == nil {
		t.Fatalf("unexpected page %#v", page)
	}
	atom := `<feed xmlns="http://www.w3.org/2005/Atom"><entry><id>atom1</id><title>Paper</title><link rel="alternate" href="https://example.org/paper"/><summary>Abstract evidence</summary><author><name>Author</name></author></entry></feed>`
	page, err = Parse([]byte(atom), "https://example.org/feed")
	if err != nil || len(page.Items) != 1 || page.Items[0].Published != nil || len(page.Items[0].Authors) != 1 {
		t.Fatalf("atom: %#v %v", page, err)
	}
	if _, err := Parse([]byte(`<rss><channel><item><title>&xxe;</title></item></channel></rss>`), "https://example.org"); err == nil {
		t.Fatal("undefined XML entity accepted")
	}
}
func TestPublicAddressAndCanonical(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "169.254.169.254", "100.64.0.1", "::1", "::ffff:127.0.0.1", "fc00::1", "64:ff9b::7f00:1", "192.0.2.1"} {
		if Public(netip.MustParseAddr(s)) {
			t.Errorf("private/reserved address allowed: %s", s)
		}
	}
	if !Public(netip.MustParseAddr("8.8.8.8")) {
		t.Fatal("public IP rejected")
	}
	for _, s := range []string{"file:///etc/passwd", "https://user:password@example.org", "http://localhost/feed", "http://127.0.0.1"} {
		if PublicURL(s) == nil {
			t.Error("unsafe URL accepted")
		}
	}
	url, err := Canonical("https://EXAMPLE.org/p?id=2&utm_source=x#section")
	if err != nil || strings.Contains(url, "utm_") || strings.Contains(url, "#") || !strings.Contains(url, "id=2") {
		t.Fatal(url, err)
	}
}
