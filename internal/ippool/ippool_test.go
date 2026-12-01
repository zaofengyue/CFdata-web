package ippool

import (
	"net/netip"
	"testing"
)

func TestParseTargetsIPv4IPv6AndCustom(t *testing.T) {
	input := `
# comment line
1.1.1.0/24
2606:4700:4700::/48
104.16.132.229:8443#custom-edge
[2606:4700:4700::1111]:2053#v6-edge
`
	targets, err := ParseTargets(input, 5, false)
	if err != nil {
		t.Fatalf("ParseTargets failed: %v", err)
	}
	if len(targets) < 4 {
		t.Fatalf("expected at least 4 targets, got %d (%+v)", len(targets), targets)
	}

	foundCustomV4 := false
	foundCustomV6 := false
	v6Distinct := make(map[string]bool)
	for _, tgt := range targets {
		addr, err := netip.ParseAddr(tgt.IP)
		if err != nil {
			t.Fatalf("invalid parsed IP %q: %v", tgt.IP, err)
		}
		if addr.Is6() {
			v6Distinct[tgt.IP] = true
		}
		if tgt.IP == "104.16.132.229" && tgt.Port == 8443 {
			foundCustomV4 = true
		}
		if tgt.IP == "2606:4700:4700::1111" && tgt.Port == 2053 {
			foundCustomV6 = true
		}
	}
	if !foundCustomV4 || !foundCustomV6 {
		t.Fatalf("missing custom targets: v4=%v v6=%v", foundCustomV4, foundCustomV6)
	}
	if len(v6Distinct) < 2 {
		t.Fatalf("expected multiple sampled IPv6 targets, got %v", v6Distinct)
	}
}

func TestExpandAllV4Slash24s(t *testing.T) {
	subs := ExpandAllV4Slash24s("173.245.48.0/22 # cf range\n# skip\ninvalid-line\n")
	if len(subs) != 4 {
		t.Fatalf("expected 4 /24 subnets from /22, got %d (%v)", len(subs), subs)
	}
}

func TestParseTargetsIPv6LimitAndRemainder(t *testing.T) {
	// 3 prefixes with sampleLimit=10 -> should distribute remainder evenly to exactly 10
	input := "2400:cb00::/32\n2606:4700::/32\n2803:f800::/32\n"
	targets, err := ParseTargets(input, 10, true)
	if err != nil {
		t.Fatalf("ParseTargets failed: %v", err)
	}
	if len(targets) != 10 {
		t.Fatalf("expected exactly 10 IPv6 targets, got %d", len(targets))
	}

	// 5 prefixes with sampleLimit=3 -> should cap at 3
	inputMany := "2400:cb00::/32\n2606:4700::/32\n2803:f800::/32\n2405:b500::/32\n2405:8100::/32\n"
	capped, err := ParseTargets(inputMany, 3, false)
	if err != nil {
		t.Fatalf("ParseTargets capped failed: %v", err)
	}
	if len(capped) != 3 {
		t.Fatalf("expected capped 3 IPv6 targets, got %d", len(capped))
	}
}
