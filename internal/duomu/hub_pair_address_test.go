package duomu

import "testing"

func TestPairingHTTPSAddressPrefersConfiguredPublicOrigin(t *testing.T) {
	s := &Server{publicURLs: []string{
		"http://hub.example.org",
		"https://hub.network.ts.net",
		"https://hub.local",
		"https://127.0.0.1",
		" https://public.example.org/ ",
		"https://another.example.org",
	}}
	if got := s.pairingHTTPSAddress(); got != "https://public.example.org" {
		t.Fatalf("pairing HTTPS address = %q, want configured public origin", got)
	}
	s.publicURLs = s.publicURLs[:4]
	if got := s.pairingHTTPSAddress(); got != "" {
		t.Fatalf("pairing HTTPS address = %q, want empty without a public origin", got)
	}
}
