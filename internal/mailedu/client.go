package mailedu

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"camoucat.local/server/internal/domain"
)

const (
	APIKey         = "d5d1db4d51c3e884523af2fbf2f81d8eN0BrbWy4QVAlKnxMJZsizpPum2Uhc7av"
	ProfileURL     = "https://mailedu.vn/api/profile.php"
	BuyURL         = "https://mailedu.vn/api/buy_product"
	ProductID      = "2341"
	UnitPriceVND   = 126
	maxResponseLen = 1 << 20
)

type Client struct {
	HTTP       *http.Client
	ProfileURL string
	BuyURL     string
	APIKey     string
	Product    string
	Price      int
}

func New() *Client {
	return &Client{
		HTTP:       &http.Client{Timeout: 30 * time.Second},
		ProfileURL: ProfileURL,
		BuyURL:     BuyURL,
		APIKey:     APIKey,
		Product:    ProductID,
		Price:      UnitPriceVND,
	}
}

type profileResponse struct {
	Status string `json:"status"`
	Msg    string `json:"msg"`
	Data   struct {
		Username string          `json:"username"`
		Money    json.RawMessage `json:"money"`
	} `json:"data"`
}

func (c *Client) Profile(ctx context.Context) (username string, money float64, err error) {
	u, err := url.Parse(c.ProfileURL)
	if err != nil {
		return "", 0, err
	}
	q := u.Query()
	q.Set("api_key", c.APIKey)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", 0, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	body, err := readLimited(resp.Body)
	if err != nil {
		return "", 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("mailedu returned HTTP %d", resp.StatusCode)
	}
	var profile profileResponse
	if err := json.Unmarshal(body, &profile); err != nil {
		return "", 0, err
	}
	if profile.Status != "success" {
		msg := profile.Msg
		if msg == "" {
			msg = "mailedu profile request failed"
		}
		return "", 0, fmt.Errorf("%s", msg)
	}
	raw := profile.Data.Money
	var num float64
	if err := json.Unmarshal(raw, &num); err == nil {
		return profile.Data.Username, num, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", 0, fmt.Errorf("invalid money value from mailedu")
	}
	num, err = strconv.ParseFloat(s, 64)
	if err != nil {
		return "", 0, fmt.Errorf("invalid money value from mailedu")
	}
	return profile.Data.Username, num, nil
}

type buyResponse struct {
	Status string   `json:"status"`
	Msg    string   `json:"msg"`
	Data   []string `json:"data"`
}

// Buy purchases amount Google accounts and returns the raw email|password|login entries.
func (c *Client) Buy(ctx context.Context, amount int) ([]string, error) {
	if amount < 1 {
		return nil, fmt.Errorf("amount must be at least 1")
	}
	form := url.Values{}
	form.Set("action", "buyProduct")
	form.Set("id", c.Product)
	form.Set("amount", strconv.Itoa(amount))
	form.Set("coupon", "")
	form.Set("api_key", c.APIKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BuyURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := readLimited(resp.Body)
	if err != nil {
		return nil, err
	}
	var out buyResponse
	if err := json.Unmarshal(body, &out); err != nil {
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("mailedu buy returned HTTP %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("invalid mailedu buy response: %w", err)
	}
	if resp.StatusCode != http.StatusOK || out.Status != "success" {
		msg := out.Msg
		if msg == "" {
			msg = fmt.Sprintf("mailedu buy returned HTTP %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("mailedu buy failed: %s", msg)
	}
	return out.Data, nil
}

func ParseAccount(entry string) (domain.GoogleAccount, error) {
	parts := strings.SplitN(strings.TrimSpace(entry), "|", 3)
	if len(parts) < 2 {
		return domain.GoogleAccount{}, fmt.Errorf("expected email|password|login URL")
	}
	if len(parts) == 2 {
		return domain.GoogleAccount{}, fmt.Errorf("expected email|password|login URL")
	}
	return domain.ParseGoogleLine(parts[0] + "|" + parts[1] + "|" + parts[2])
}

func readLimited(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxResponseLen+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxResponseLen {
		return nil, fmt.Errorf("mailedu response is too large")
	}
	return body, nil
}
