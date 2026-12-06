package p2p

import "testing"

func TestNetGroup(t *testing.T) {
	cases := map[string]string{
		"172.22.0.5:8333":        "172.22",
		"172.22.9.1:8333":        "172.22",
		"172.21.0.5:8333":        "172.21",
		"seed.example:8333":      "seed.example",
		"[2001:db8:1:2::1]:8333": "2001:db8::",
	}
	for in, want := range cases {
		if got := NetGroup(in); got != want {
			t.Errorf("NetGroup(%q) = %q, want %q", in, got, want)
		}
	}
}
