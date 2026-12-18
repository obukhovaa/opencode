package daemonmode

import "testing"

func TestValidGateway(t *testing.T) {
	t.Setenv("LOCAL_ENDPOINT_API_KEY", "virtual")
	for _, tc := range []struct {
		url   string
		valid bool
	}{
		{"http://gateway.invalid:4000", true}, {"https://gateway.invalid/", true}, {"", false}, {"gateway.invalid", false}, {"file:///tmp", false}, {"http://:4000", false}, {"https://user@gateway.invalid", false}, {"https://gateway.invalid/anthropic", false}, {"https://gateway.invalid?route=alt", false}, {"https://gateway.invalid/#frag", false},
	} {
		t.Run(tc.url, func(t *testing.T) {
			t.Setenv("LOCAL_ENDPOINT", tc.url)
			if ValidGateway(tc.url, "virtual", nil) != tc.valid {
				t.Fatalf("expected valid=%v", tc.valid)
			}
		})
	}
	t.Setenv("LOCAL_ENDPOINT", "http://gateway.invalid")
	t.Setenv("LOCAL_ENDPOINT_API_KEY", "")
	if ValidGateway("http://gateway.invalid", "", nil) {
		t.Fatal("empty credential accepted")
	}
}
