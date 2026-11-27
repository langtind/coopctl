// Package coop is the client for the API behind the Coop member app.
package coop

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/langtind/ctlkit"
	"github.com/langtind/ctlkit/httpx"
	"github.com/langtind/ctlkit/session"
)

const (
	service = "Coop"

	// ClientID is the public Auth0 client of the Coop member app. It has no
	// secret: the app logs in with PKCE.
	ClientID = "7WrQEdeXwUudArpQVjmZEvrTgVs1WkRr"
	// RedirectURI is where Auth0 sends the browser after the login. In a
	// desktop browser the page is a 404, and the code is in its address.
	RedirectURI = "https://login.coop.no/ios/no.coop.Coop-Medlem/callback"
	audience    = "https://api.coop.no"
	scope       = "openid profile email phone offline_access"

	// appAgent starts every User-Agent. Coop answers 403 to one that does
	// not start like the app's.
	appAgent = "iPhone(18.0)/Coop(5.0.1)/2.7.7"
)

// Client talks to two hosts: AuthURL for the login and APIURL for the
// purchases. Tests point both at one fake service.
type Client struct {
	HTTP      *http.Client
	AuthURL   string
	APIURL    string
	UserAgent string
	// Token is sent in X-Token, and DeviceID in X-DeviceId.
	Token    string
	DeviceID string
	// Renew returns a new token after the service refused Token with a 401.
	// The request is then sent once more. Nil means a 401 is final.
	Renew func(ctx context.Context) (string, error)
}

func NewClient() *Client {
	return &Client{HTTP: httpx.NewClient(), AuthURL: "https://login.coop.no", APIURL: "https://coopay.coop.no"}
}

// Agent is the User-Agent sent: the app's, with the tool's after it.
func (c *Client) Agent() string {
	if c.UserAgent == "" {
		return appAgent
	}
	return appAgent + " " + c.UserAgent
}

// Pending is a login that was started and waits for the address the
// browser ended on.
type Pending struct {
	Verifier string `json:"verifier"`
	State    string `json:"state"`
	DeviceID string `json:"deviceId"`
}

// StartLogin returns the address to open in a browser, and what the end of
// the login needs.
func (c *Client) StartLogin() (string, Pending, error) {
	verifier, err := random(32)
	if err != nil {
		return "", Pending{}, err
	}
	state, err := random(16)
	if err != nil {
		return "", Pending{}, err
	}
	device, err := NewDeviceID()
	if err != nil {
		return "", Pending{}, err
	}
	sum := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"client_id":             {ClientID},
		"redirect_uri":          {RedirectURI},
		"response_type":         {"code"},
		"scope":                 {scope},
		"audience":              {audience},
		"prompt":                {"login"},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}
	return c.AuthURL + "/authorize?" + query.Encode(), Pending{Verifier: verifier, State: state, DeviceID: device}, nil
}

// FinishLogin trades the code in the address the browser ended on for a
// session.
func (c *Client) FinishLogin(ctx context.Context, pending Pending, callback string) (session.Session, error) {
	u, err := url.Parse(strings.TrimSpace(callback))
	if err != nil {
		return session.Session{}, ctlkit.Usagef("that is not an address: %v", err)
	}
	q := u.Query()
	if q.Get("error") != "" {
		return session.Session{}, ctlkit.Authf("the login was refused: %s", q.Get("error_description")).WithHint("start the login again.")
	}
	if q.Get("code") == "" {
		return session.Session{}, ctlkit.Usagef("that address has no code in it").
			WithHint("give the whole address of the page the browser ended on, which starts with %s?code=", RedirectURI)
	}
	if q.Get("state") != pending.State {
		return session.Session{}, ctlkit.Authf("that address belongs to another login").WithHint("start the login again, and give the address from that browser.")
	}
	s, err := c.token(ctx, map[string]string{
		"grant_type":    "authorization_code",
		"client_id":     ClientID,
		"code":          q.Get("code"),
		"code_verifier": pending.Verifier,
		"redirect_uri":  RedirectURI,
	})
	if err != nil {
		return session.Session{}, err
	}
	s.Extra = map[string]string{"deviceId": pending.DeviceID}
	return s, nil
}

// RenewSession trades a refresh token for a new session. Coop rotates it:
// the old refresh token stops working, and using it again ends the login.
func (c *Client) RenewSession(ctx context.Context, refreshToken string) (session.Session, error) {
	return c.token(ctx, map[string]string{
		"grant_type":    "refresh_token",
		"client_id":     ClientID,
		"refresh_token": refreshToken,
	})
}

type tokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
}

func (c *Client) token(ctx context.Context, body map[string]string) (session.Session, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return session.Session{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.AuthURL+"/oauth/token", bytes.NewReader(data))
	if err != nil {
		return session.Session{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	answer, err := httpx.Do(c.HTTP, req, service, c.Agent())
	if err != nil {
		// Auth0 answers 403 invalid_grant to a code or a refresh token it no
		// longer knows.
		if s := httpx.Status(err); s == http.StatusForbidden || s == http.StatusBadRequest {
			return session.Session{}, ctlkit.Authf("%w", err)
		}
		return session.Session{}, err
	}
	var t tokens
	if err := json.Unmarshal(answer, &t); err != nil || t.AccessToken == "" {
		return session.Session{}, ctlkit.Authf("%s gave no access token", service)
	}
	s := session.Session{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, AccessExpires: session.JWTExpiry(t.AccessToken)}
	if s.AccessExpires.IsZero() && t.ExpiresIn > 0 {
		s.AccessExpires = time.Now().Add(time.Duration(t.ExpiresIn) * time.Second)
	}
	return s, nil
}

// Purchase is one purchase in a month's list.
type Purchase struct {
	ID       string  `json:"id"`
	Time     string  `json:"time"`
	Store    string  `json:"store"`
	ChainID  string  `json:"chainId"`
	Total    float64 `json:"total"`
	Discount float64 `json:"discount"`
}

// Month is the purchases of one month, newest first, as Coop lists them.
type Month struct {
	Year      int        `json:"year"`
	Month     int        `json:"month"`
	Total     float64    `json:"total"`
	Discount  float64    `json:"discount"`
	Purchases []Purchase `json:"purchases"`
}

type purchaseJSON struct {
	SummaryID     string `json:"summaryId"`
	ChainID       string `json:"chainId"`
	StoreName     string `json:"storeName"`
	DateTime      string `json:"dateTime"`
	TotalSum      string `json:"totalSum"`
	TotalDiscount string `json:"totalDiscount"`
}

type result struct {
	ResultCode   string `json:"resultCode"`
	ErrorCode    string `json:"errorCode"`
	ErrorMessage string `json:"errorMessage"`
}

// err turns an answer that is 200 but not SUCCESS into an error.
func (r result) err() error {
	if r.ResultCode == "SUCCESS" || r.ResultCode == "" {
		return nil
	}
	return fmt.Errorf("%s: %s: %s", service, r.ErrorCode, r.ErrorMessage)
}

// Month lists the purchases of a month. The year is needed to read the
// times, which Coop writes without one.
func (c *Client) Month(ctx context.Context, year, month int, zone *time.Location) (*Month, error) {
	var answer struct {
		result
		Purchases     []purchaseJSON `json:"purchases"`
		TotalSum      string         `json:"aggregatedTotalSum"`
		TotalDiscount string         `json:"aggregatedTotalDiscount"`
	}
	query := url.Values{"year": {strconv.Itoa(year)}, "month": {strconv.Itoa(month)}}
	if err := c.do(ctx, "/user/pay/history/month", query, &answer); err != nil {
		return nil, err
	}
	if err := answer.err(); err != nil {
		return nil, err
	}
	m := &Month{Year: year, Month: month, Total: Amount(answer.TotalSum), Discount: Amount(answer.TotalDiscount), Purchases: []Purchase{}}
	for _, p := range answer.Purchases {
		m.Purchases = append(m.Purchases, Purchase{
			ID: p.SummaryID, Time: When(p.DateTime, year, zone), Store: p.StoreName, ChainID: p.ChainID,
			Total: Amount(p.TotalSum), Discount: Amount(p.TotalDiscount),
		})
	}
	return m, nil
}

// Line is one line of a receipt. Price is what was paid for the line,
// after its discount.
type Line struct {
	Name     string  `json:"name"`
	Quantity string  `json:"quantity,omitempty"`
	Price    float64 `json:"price"`
	Discount float64 `json:"discount,omitempty"`
}

// Bonus is a member bonus on a receipt.
type Bonus struct {
	Name   string  `json:"name"`
	Amount float64 `json:"amount"`
}

// Receipt is one purchase with its lines.
type Receipt struct {
	ID        string  `json:"id"`
	ReceiptID string  `json:"receiptId"`
	Time      string  `json:"time"`
	Store     string  `json:"store"`
	ChainID   string  `json:"chainId"`
	Total     float64 `json:"total"`
	Discount  float64 `json:"discount"`
	Bonuses   []Bonus `json:"bonuses"`
	Lines     []Line  `json:"lines"`
}

// Receipt fetches one purchase with its lines. year is the year it was
// made in, to read the time.
func (c *Client) Receipt(ctx context.Context, id string, year int, zone *time.Location) (*Receipt, error) {
	var answer struct {
		result
		ReceiptID string `json:"receiptId"`
		Summary   *struct {
			purchaseJSON
			Bonuses []struct {
				Name   string `json:"name"`
				Amount string `json:"amount"`
			} `json:"memberBonuses"`
			Lines []struct {
				Quantity string `json:"quantity"`
				Name     string `json:"name"`
				Discount string `json:"discount"`
				Price    string `json:"price"`
			} `json:"lines"`
		} `json:"summary"`
	}
	if err := c.do(ctx, "/user/pay/history/details", url.Values{"summaryId": {id}}, &answer); err != nil {
		return nil, err
	}
	// Coop answers an id it does not know with a temporary error.
	if answer.Summary == nil || answer.ResultCode != "SUCCESS" {
		return nil, ctlkit.NotFoundf("%s has no receipt with the id %q", service, id)
	}
	s := answer.Summary
	r := &Receipt{
		ID: s.SummaryID, ReceiptID: answer.ReceiptID, Time: When(s.DateTime, year, zone), Store: s.StoreName, ChainID: s.ChainID,
		Total: Amount(s.TotalSum), Discount: Amount(s.TotalDiscount), Bonuses: []Bonus{}, Lines: []Line{},
	}
	for _, b := range s.Bonuses {
		r.Bonuses = append(r.Bonuses, Bonus{Name: b.Name, Amount: Amount(b.Amount)})
	}
	for _, l := range s.Lines {
		r.Lines = append(r.Lines, Line{Name: l.Name, Quantity: l.Quantity, Price: Amount(l.Price), Discount: Amount(l.Discount)})
	}
	return r, nil
}

// ReceiptPDF fetches the receipt as the PDF Coop makes of it.
func (c *Client) ReceiptPDF(ctx context.Context, receiptID string) ([]byte, error) {
	var data []byte
	err := c.renewing(ctx, func() (err error) {
		data, err = c.get(ctx, "/user/pay/history/receipt.pdf", url.Values{"receiptId": {receiptID}}, "application/pdf")
		return err
	})
	if err != nil {
		return nil, err
	}
	// Coop answers an id it does not know with 200 and a line of text.
	if !bytes.HasPrefix(data, []byte("%PDF")) {
		return nil, ctlkit.NotFoundf("%s has no receipt PDF with the id %q", service, receiptID)
	}
	return data, nil
}

// ReceiptID is the id the PDF is fetched with: the part of a purchase id
// after the last slash.
func ReceiptID(id string) string {
	if i := strings.LastIndex(id, "/"); i >= 0 {
		return id[i+1:]
	}
	return id
}

func (c *Client) do(ctx context.Context, path string, query url.Values, into any) error {
	return c.renewing(ctx, func() error {
		answer, err := c.get(ctx, path, query, "application/json")
		if err != nil {
			return err
		}
		if err := json.Unmarshal(answer, into); err != nil {
			return fmt.Errorf("%s: read the answer to %s: %w", service, path, err)
		}
		return nil
	})
}

func (c *Client) renewing(ctx context.Context, send func() error) error {
	err := send()
	if httpx.Status(err) != http.StatusUnauthorized || c.Renew == nil {
		return err
	}
	token, renewErr := c.Renew(ctx)
	if renewErr != nil {
		return renewErr
	}
	c.Token = token
	return send()
}

func (c *Client) get(ctx context.Context, path string, query url.Values, accept string) ([]byte, error) {
	target := c.APIURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-Token", c.Token)
	req.Header.Set("X-DeviceId", c.DeviceID)
	return httpx.Do(c.HTTP, req, service, c.Agent())
}

// Amount reads an amount as Coop writes it: "2 275,75", with a no-break
// space between the thousands. An empty one is 0.
func Amount(s string) float64 {
	s = strings.NewReplacer(" ", "", " ", "", ",", ".").Replace(s)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return f
}

// When reads a time as Coop writes it, "31. October 12:49", in the given
// year, and returns it as RFC 3339. A time it cannot read is returned as
// it is.
func When(s string, year int, zone *time.Location) string {
	t, err := time.ParseInLocation("2. January 15:04 2006", s+" "+strconv.Itoa(year), zone)
	if err != nil {
		return s
	}
	return t.Format(time.RFC3339)
}

func random(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// NewDeviceID is a new random UUID. Coop wants one in X-DeviceId and
// accepts any.
func NewDeviceID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%X-%X-%X-%X-%X", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
