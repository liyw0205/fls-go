package app

import (
	"net/netip"
	"reflect"
	"testing"
)

func TestParseTrustedProxies(t *testing.T) {
	prefixes := func(values ...string) []netip.Prefix {
		t.Helper()
		result := make([]netip.Prefix, 0, len(values))
		for _, value := range values {
			prefix, err := netip.ParsePrefix(value)
			if err != nil {
				t.Fatal(err)
			}
			result = append(result, prefix.Masked())
		}
		return result
	}
	for _, row := range []struct {
		name  string
		value string
		want  []netip.Prefix
	}{
		{"empty default", "", nil},
		{"whitespace only", "  ", nil},
		{"single", "127.0.0.1/32", prefixes("127.0.0.1/32")},
		{"multiple with spaces", "10.0.0.0/8, 192.168.1.0/24", prefixes("10.0.0.0/8", "192.168.1.0/24")},
		{"masked to network", "192.168.1.7/24", prefixes("192.168.1.0/24")},
		{"host bits deduplicated", "10.0.0.1/8,10.0.0.2/8", prefixes("10.0.0.0/8")},
		{"ipv6 loopback and unspecified", "::1/128, ::/0", prefixes("::1/128", "::/0")},
		{"bare address rejected", "127.0.0.1", nil},
		{"empty entry rejected", "10.0.0.0/8,", nil},
		{"missing mask rejected", "10.0.0.0/", nil},
		{"bad mask rejected", "10.0.0.0/33", nil},
		{"domain rejected", "proxy.example/32", nil},
		{"zone rejected", "fe80::1%eth0/64", nil},
		{"ipv4-mapped rejected", "::ffff:127.0.0.1/128", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := parseTrustedProxies(row.value)
			if row.want == nil {
				if row.value == "" || row.value == "  " {
					if err != nil || len(got) != 0 {
						t.Fatalf("empty value must stay default: %v %v", got, err)
					}
					return
				}
				if err == nil {
					t.Fatalf("accepted %q", row.value)
				}
				return
			}
			if err != nil {
				t.Fatalf("rejected %q: %v", row.value, err)
			}
			if !reflect.DeepEqual(got, row.want) {
				t.Fatalf("got %v want %v", got, row.want)
			}
		})
	}
}

func TestConfigTrustedProxiesFlag(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLS_GO_DATA_DIR", root)
	t.Setenv("FLS_GO_LISTEN", "")
	cfg, err := ParseConfig([]string{"--listen", "127.0.0.1:0"})
	if err != nil || len(cfg.TrustedProxies) != 0 {
		t.Fatalf("default must trust no proxy: %+v %v", cfg.TrustedProxies, err)
	}
	cfg, err = ParseConfig([]string{"--listen", "127.0.0.1:0", "--trusted-proxies", "127.0.0.1/32,10.0.0.0/8"})
	if err != nil || len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[0].String() != "127.0.0.1/32" || cfg.TrustedProxies[1].String() != "10.0.0.0/8" {
		t.Fatalf("trusted proxies lost: %+v %v", cfg.TrustedProxies, err)
	}
	if _, err := ParseConfig([]string{"--listen", "127.0.0.1:0", "--trusted-proxies", "127.0.0.1"}); err == nil {
		t.Fatal("bare address accepted as trusted proxy CIDR")
	}
	if _, err := ParseConfig([]string{"--listen", "127.0.0.1:0", "--trusted-proxies", "bogus/24"}); err == nil {
		t.Fatal("invalid trusted proxy CIDR accepted")
	}
}
