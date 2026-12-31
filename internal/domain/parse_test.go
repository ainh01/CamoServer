package domain

import (
	"testing"
)

func TestParseGoogleLine(t *testing.T) {
	account, err := ParseGoogleLine(" person@example.test |pass|with|pipes| https://example.test/login \r\n")
	if err != nil {
		t.Fatal(err)
	}
	if account.Email != "person@example.test" || account.Password != "pass|with|pipes" || account.LoginURL != "https://example.test/login" {
		t.Fatalf("unexpected account: %#v", account)
	}
	for _, row := range []string{"", "missing separators", "invalid|pw|https://example.test", "person@example.test|pw|ftp://example.test"} {
		if _, err := ParseGoogleLine(row); err == nil {
			t.Fatalf("invalid row accepted: %q", row)
		}
	}
}

func TestParseProxyLine(t *testing.T) {
	tests := []struct {
		row, scheme, host string
		port              int
	}{
		{"proxy-one.test:8080", "http", "proxy-one.test", 8080},
		{"proxy-one.test:8080:user:pass", "socks5", "proxy-one.test", 8080},
		{"user:pass@proxy-two.test:1080", "socks5", "proxy-two.test", 1080},
		{"http://user:pass@proxy-three.test:3128", "socks5", "proxy-three.test", 3128},
	}
	for _, test := range tests {
		proxy, err := ParseProxyLine(test.row, "socks5")
		if err != nil {
			t.Fatalf("parse %q: %v", test.row, err)
		}
		if proxy.Host != test.host || proxy.Port != test.port || !proxy.Enabled {
			t.Fatalf("unexpected proxy for %q: %#v", test.row, proxy)
		}
	}
	proxy, err := ParseProxyLine("http://proxy-three.test:3128", "")
	if err != nil || proxy.Scheme != "http" {
		t.Fatalf("explicit scheme was not preserved: %#v %v", proxy, err)
	}
	proxy, err = ParseProxyLine("proxy-one.test:8080:user:pass", "socks5")
	if err != nil || proxy.Scheme != "socks5" || proxy.Username == nil || *proxy.Username != "user" || proxy.Password == nil || *proxy.Password != "pass" {
		t.Fatalf("credentials were not parsed: %#v %v", proxy, err)
	}
	for _, row := range []string{"", "not a proxy", "proxy.test", "ftp://proxy.test:21", "proxy.test:70000"} {
		if _, err := ParseProxyLine(row, "http"); err == nil {
			t.Fatalf("invalid proxy accepted: %q", row)
		}
	}
}

func TestValidateProxyPreservesDisabledState(t *testing.T) {
	proxy, err := ValidateProxy(Proxy{Scheme: "http", Host: "proxy.test", Port: 8080, Enabled: false})
	if err != nil || proxy.Enabled {
		t.Fatalf("validation changed enabled state: %#v %v", proxy, err)
	}
}

func TestFormatRunnerError(t *testing.T) {
	message := "[Rb10] CAPTCHA detected at signup: Press-and-hold button shown (proxy IP dirty)"
	if got := FormatRunnerError("MAY 6", message); got != "MAY 6 "+message {
		t.Fatalf("unexpected formatted error: %q", got)
	}
	if got := FormatRunnerError("MAY 6", "MAY 6 "+message); got != "MAY 6 "+message {
		t.Fatalf("runner name was duplicated: %q", got)
	}
	if got := FormatRunnerError("MAY 6", "registration failed"); got != "registration failed" {
		t.Fatalf("unrelated error changed: %q", got)
	}
}

func TestParseHarvestLinePreservesCookieColons(t *testing.T) {
	account, err := ParseHarvestLine("name:matkhau:cookie:value\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if account.Username == nil || *account.Username != "name" || account.Password == nil || *account.Password != "matkhau" || account.Cookie != "cookie:value" || account.State != "harvested" {
		t.Fatalf("unexpected account: %#v", account)
	}
	for _, row := range []string{"invalid", ":matkhau:cookie", "name:matkhau:"} {
		if _, err := ParseHarvestLine(row); err == nil {
			t.Fatalf("invalid harvest row accepted: %q", row)
		}
	}
}
