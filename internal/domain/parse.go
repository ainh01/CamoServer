package domain

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

type ImportError struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

func ParseGoogleLine(row string) (GoogleAccount, error) {
	row = strings.TrimSpace(row)
	first := strings.IndexByte(row, '|')
	last := strings.LastIndexByte(row, '|')
	if first <= 0 || last <= first {
		return GoogleAccount{}, fmt.Errorf("expected email|password|login URL")
	}
	parts := []string{row[:first], row[first+1 : last], row[last+1:]}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	if strings.Count(parts[0], "@") != 1 || strings.HasPrefix(parts[0], "@") || strings.HasSuffix(parts[0], "@") {
		return GoogleAccount{}, fmt.Errorf("invalid email")
	}
	if parts[1] == "" || hasControl(parts[0]) || hasControl(parts[1]) {
		return GoogleAccount{}, fmt.Errorf("email and password must be nonempty text")
	}
	u, err := url.Parse(parts[2])
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || hasControl(parts[2]) {
		return GoogleAccount{}, fmt.Errorf("invalid login URL")
	}
	return GoogleAccount{Email: parts[0], Password: parts[1], LoginURL: parts[2]}, nil
}

func ParseProxyLine(row, defaultScheme string) (Proxy, error) {
	row = strings.TrimSpace(row)
	if row == "" || hasControl(row) || strings.ContainsAny(row, " \t") {
		return Proxy{}, fmt.Errorf("proxy must be one nonempty line without whitespace")
	}
	if defaultScheme == "" {
		defaultScheme = "http"
	}
	if defaultScheme != "http" && defaultScheme != "socks5" {
		return Proxy{}, fmt.Errorf("default scheme must be http or socks5")
	}
	if strings.Contains(row, "://") {
		u, err := url.Parse(row)
		if err != nil || (u.Scheme != "http" && u.Scheme != "socks5") {
			return Proxy{}, fmt.Errorf("scheme must be http or socks5")
		}
		port, err := strconv.Atoi(u.Port())
		if err != nil || u.Hostname() == "" {
			return Proxy{}, fmt.Errorf("invalid proxy address")
		}
		p := Proxy{Scheme: u.Scheme, Host: u.Hostname(), Port: port, Enabled: true}
		if u.User != nil {
			name := u.User.Username()
			pass, _ := u.User.Password()
			p.Username, p.Password = &name, &pass
		}
		return ValidateProxy(p)
	}
	var username, password *string
	address := row
	if at := strings.LastIndex(row, "@"); at >= 0 {
		left, right := row[:at], row[at+1:]
		if validPort(lastPart(right)) {
			username, password = splitCredential(left)
			address = right
		} else if validPort(lastPart(left)) {
			username, password = splitCredential(right)
			address = left
		} else {
			return Proxy{}, fmt.Errorf("invalid proxy address")
		}
	} else {
		parts := strings.Split(row, ":")
		if len(parts) == 4 {
			if validPort(parts[1]) {
				username, password = &parts[2], &parts[3]
				address = parts[0] + ":" + parts[1]
			} else if validPort(parts[3]) {
				username, password = &parts[0], &parts[1]
				address = parts[2] + ":" + parts[3]
			}
		}
	}
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return Proxy{}, fmt.Errorf("invalid proxy address")
	}
	port, _ := strconv.Atoi(portText)
	p := Proxy{Scheme: defaultScheme, Host: host, Port: port, Username: username, Password: password, Enabled: true}
	return ValidateProxy(p)
}

func ParseHarvestLine(row string) (RobloxAccount, error) {
	row = strings.TrimSpace(row)
	parts := strings.SplitN(row, ":", 3)
	if len(parts) != 3 || parts[0] == "" || parts[2] == "" || hasControl(row) {
		return RobloxAccount{}, fmt.Errorf("expected username:password:<cookie>")
	}
	var password *string
	if parts[1] != "" {
		value := parts[1]
		password = &value
	}
	return RobloxAccount{Username: &parts[0], Password: password, Cookie: parts[2], State: "harvested"}, nil
}

func ValidateProxy(p Proxy) (Proxy, error) {
	if p.Scheme != "http" && p.Scheme != "socks5" {
		return Proxy{}, fmt.Errorf("scheme must be http or socks5")
	}
	if p.Host == "" || strings.ContainsAny(p.Host, "/@") || hasControl(p.Host) || p.Port < 1 || p.Port > 65535 {
		return Proxy{}, fmt.Errorf("invalid proxy host or port")
	}
	return p, nil
}

func splitCredential(value string) (*string, *string) {
	parts := strings.SplitN(value, ":", 2)
	if len(parts) == 1 {
		return &parts[0], new(string)
	}
	return &parts[0], &parts[1]
}

func lastPart(value string) string {
	parts := strings.Split(value, ":")
	return parts[len(parts)-1]
}

func validPort(value string) bool {
	port, err := strconv.Atoi(value)
	return err == nil && port >= 1 && port <= 65535
}

func RunnerErrorNeedsName(message string) bool {
	lower := strings.ToLower(message)
	return strings.Contains(lower, "captcha detected at signup") || strings.Contains(lower, "proxy ip dirty")
}

func FormatRunnerError(runnerName, message string) string {
	if !RunnerErrorNeedsName(message) {
		return message
	}
	message = strings.TrimSpace(message)
	name := strings.TrimSpace(runnerName)
	if message == "" || name == "" || strings.HasPrefix(message, name+" ") || strings.HasPrefix(message, name+":") {
		return message
	}
	return name + " " + message
}

const maxDownloadLinkLength = 2048

func ValidateDownloadLink(link DownloadLink) (DownloadLink, error) {
	var err error
	if link.DownloadURL, err = validateDownloadURL("download URL", link.DownloadURL); err != nil {
		return DownloadLink{}, err
	}
	if link.DocsURL, err = validateDownloadURL("guide URL", link.DocsURL); err != nil {
		return DownloadLink{}, err
	}
	return link, nil
}

func validateDownloadURL(label, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("%s is required", label)
	}
	if len(value) > maxDownloadLinkLength {
		return "", fmt.Errorf("%s must be at most %d characters", label, maxDownloadLinkLength)
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || hasControl(value) {
		return "", fmt.Errorf("%s must be an http or https URL", label)
	}
	return value, nil
}

func hasControl(value string) bool {
	return strings.IndexFunc(value, unicode.IsControl) >= 0
}
