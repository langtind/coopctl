package cli

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/langtind/ctlkit"
	"github.com/langtind/ctlkit/ctltest"
	"github.com/langtind/ctlkit/keystore"
	"github.com/langtind/ctlkit/session"

	"github.com/langtind/coopctl/internal/coop"
)

// harness runs coopctl against a fake Coop, with the login in memory.
type harness struct {
	t       *testing.T
	fake    *ctltest.Fake
	tokens  *keystore.Memory
	pending *keystore.Memory
	env     map[string]string
	lockDir string
}

var (
	testZone = time.FixedZone("CET", 60*60)
	testTime = time.Date(2026, 11, 27, 15, 0, 0, 0, testZone)
)

const renewal = "POST /oauth/token"

// jwt makes an access token that runs out at exp, as Auth0's do.
func jwt(name string, exp time.Time) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, exp.Unix())))
	return "e30." + payload + "." + name
}

const month = `{"resultCode":"SUCCESS","errorCode":null,"errorMessage":null,"aggregatedTotalSum":"1 024,40","aggregatedTotalDiscount":"12,00","purchases":[
	{"summaryId":"A0:/coop-1-1-2","chainId":"07","storeName":"Extra Testveien","dateTime":"24. November 20:54","totalSum":"249,80","totalDiscount":"4,69"},
	{"summaryId":"A0:/coop-1-1-1","chainId":"02","storeName":"Obs Prøvesenter","dateTime":"3. November 09:05","totalSum":"774,60","totalDiscount":"7,31"}]}`

const details = `{"resultCode":"SUCCESS","receiptId":"coop-1-1-2","summary":{"summaryId":"A0:/coop-1-1-2","chainId":"07","storeName":"Extra Testveien","dateTime":"24. November 20:54","totalSum":"249,80","totalDiscount":"4,69",
	"memberBonuses":[{"name":"11% Frukt & grønt bonus","amount":"2,19"}],
	"lines":[{"quantity":"","name":"LETTMELK 1L","discount":null,"price":"31,90"},{"quantity":"0,988 kg","name":"EPLE RØDE KG","discount":"5,00","price":"14,81"}]}}`

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, fake: ctltest.NewFake(t), tokens: &keystore.Memory{}, pending: &keystore.Memory{}, env: map[string]string{}, lockDir: t.TempDir()}
	h.fake.Check = func(t *testing.T, c ctltest.Call) {
		if got := c.Header.Get("User-Agent"); !strings.HasPrefix(got, "iPhone(18.0)/Coop(5.0.1)/2.7.7 "+Name+"/1.2.3") {
			t.Errorf("User-Agent = %q", got)
		}
		if strings.HasPrefix(c.Path, "/user/") && (c.Header.Get("X-Token") == "" || c.Header.Get("X-DeviceId") == "") {
			t.Errorf("%s %s without X-Token or X-DeviceId", c.Method, c.Path)
		}
	}
	// Coop gives a new access token and a new refresh token at every renewal.
	renewals := 0
	h.fake.Handle(renewal, func(c ctltest.Call) ctltest.Answer {
		var body map[string]string
		_ = json.Unmarshal([]byte(c.Body), &body)
		if body["client_id"] != coop.ClientID {
			return ctltest.Answer{Status: http.StatusUnauthorized, Body: `{"error":"access_denied"}`}
		}
		switch body["grant_type"] {
		case "authorization_code":
			if body["code"] != "good-code" || body["code_verifier"] == "" || body["redirect_uri"] != coop.RedirectURI {
				return ctltest.Answer{Status: http.StatusForbidden, Body: `{"error":"invalid_grant"}`}
			}
			return ctltest.Answer{Body: fmt.Sprintf(`{"access_token":%q,"refresh_token":"first-refresh","expires_in":86400,"token_type":"Bearer"}`, jwt("first", testTime.Add(24*time.Hour)))}
		case "refresh_token":
			if body["refresh_token"] == "dead-refresh" {
				return ctltest.Answer{Status: http.StatusForbidden, Body: `{"error":"invalid_grant","error_description":"Unknown or invalid refresh token."}`}
			}
			renewals++
			return ctltest.Answer{Body: fmt.Sprintf(`{"access_token":%q,"refresh_token":"refresh-%d","expires_in":86400}`, jwt(fmt.Sprintf("renewed-%d", renewals), testTime.Add(24*time.Hour)), renewals)}
		}
		return ctltest.Answer{Status: http.StatusBadRequest, Body: `{"error":"unsupported_grant_type"}`}
	})
	h.fake.Handle("GET /user/pay/history/month", func(c ctltest.Call) ctltest.Answer {
		if c.Query == "month=13&year=2026" {
			return ctltest.Answer{Body: `{"resultCode":"PERMANENT_ERROR","errorCode":"INVALID_REQUEST","errorMessage":"Invalid request."}`}
		}
		if c.Query == "month=10&year=2026" {
			return ctltest.Answer{Body: `{"resultCode":"SUCCESS","purchases":[],"aggregatedTotalSum":"0,00","aggregatedTotalDiscount":"0,00"}`}
		}
		return ctltest.Answer{Body: month}
	})
	h.fake.Handle("GET /user/pay/history/details", func(c ctltest.Call) ctltest.Answer {
		q, _ := url.ParseQuery(c.Query)
		if q.Get("summaryId") == "A0:/coop-1-1-2" || q.Get("summaryId") == "A0:/coop-1-1-1" {
			return ctltest.Answer{Body: strings.Replace(details, "coop-1-1-2", strings.TrimPrefix(q.Get("summaryId"), "A0:/"), 2)}
		}
		// Coop answers an id it does not know like this.
		return ctltest.Answer{Body: `{"resultCode":"TEMPORARY_ERROR","errorCode":"UNEXPECTED_SERVER_ERROR","errorMessage":"A temporary error has occurred.","summary":null}`}
	})
	h.fake.Handle("GET /user/pay/history/receipt.pdf", func(c ctltest.Call) ctltest.Answer {
		if c.Query == "receiptId=coop-1-1-2" {
			return ctltest.Answer{Body: "%PDF-1.4 made up"}
		}
		return ctltest.Answer{Body: "The supplied id 'x' is not a valid receipt id"}
	})
	pause = 0
	return h
}

// login stores a session. left is how long the access token has to live.
func (h *harness) login(left time.Duration) {
	h.t.Helper()
	m := session.Manager{Store: h.tokens}
	err := m.Save(session.Session{
		AccessToken:   jwt("old", testTime.Add(left)),
		AccessExpires: testTime.Add(left),
		RefreshToken:  "old-refresh",
		Extra:         map[string]string{"deviceId": "DEV-1"},
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) stored() session.Session {
	h.t.Helper()
	m := session.Manager{Store: h.tokens}
	s, _ := m.Load()
	return s
}

func (h *harness) program() *ctlkit.Program {
	app := &App{
		Client:  &coop.Client{HTTP: h.fake.Client(), AuthURL: h.fake.URL(), APIURL: h.fake.URL()},
		Session: &session.Manager{Store: h.tokens, LockPath: filepath.Join(h.lockDir, "renew.lock")},
		Pending: h.pending,
		Getenv:  func(name string) string { return h.env[name] },
		Now:     func() time.Time { return testTime },
		Zone:    testZone,
	}
	return app.program(ctlkit.Build{Version: "1.2.3"}, os.DirFS("../../skills/"+Name))
}

func (h *harness) run(stdin string, args ...string) (code int, stdout, stderr string) {
	h.t.Helper()
	h.fake.Reset()
	return ctltest.Run(h.program(), stdin, args...)
}

func TestContract(t *testing.T) {
	ctltest.Contract(t, newHarness(t).program, "../../skills/"+Name+"/SKILL.md", "../../README.md")
}

func TestRefreshRenewsEveryTime(t *testing.T) {
	h := newHarness(t)
	h.login(12 * time.Hour)
	ctltest.RefreshRenewsEveryTime(t, h.program, h.stored)
}

func TestLoginWithAPrintedURLAndTheCallback(t *testing.T) {
	h := newHarness(t)
	code, stdout, stderr := h.run("", "login", "--print-url", "--json")
	var printed loginURL
	ctltest.OneJSON(t, stdout, &printed)
	u, err := url.Parse(printed.URL)
	if code != 0 || err != nil || u.Path != "/authorize" || u.Query().Get("client_id") != coop.ClientID ||
		u.Query().Get("code_challenge_method") != "S256" || u.Query().Get("redirect_uri") != coop.RedirectURI || h.pending.Secret == "" {
		t.Fatalf("exit = %d, stderr = %q, url = %q", code, stderr, printed.URL)
	}
	if strings.Contains(stdout, "verifier") {
		t.Errorf("the verifier was printed: %s", stdout)
	}

	wrong := coop.RedirectURI + "?code=good-code&state=somebody-else"
	if code, _, stderr := h.run(wrong+"\n", "login", "--callback-stdin"); code != 4 || !strings.Contains(stderr, "another login") {
		t.Errorf("wrong state: exit = %d, stderr = %q", code, stderr)
	}

	callback := coop.RedirectURI + "?code=good-code&state=" + u.Query().Get("state")
	code, stdout, stderr = h.run(callback+"\n", "login", "--callback-stdin")
	got := h.stored()
	if code != 0 || !strings.HasPrefix(stdout, "Logged in.") || got.RefreshToken != "first-refresh" || got.Extra["deviceId"] == "" || h.pending.Secret != "" {
		t.Errorf("exit = %d, stdout = %q, stderr = %q, stored = %+v", code, stdout, stderr, got)
	}
}

func TestLoginWithoutAStartIsRefused(t *testing.T) {
	code, _, stderr := newHarness(t).run("https://x\n", "login", "--callback-stdin")
	if code != 2 || !strings.Contains(stderr, "no login has been started") {
		t.Errorf("exit = %d, stderr = %q", code, stderr)
	}
}

func TestLoginWithoutATerminalNamesTheFlag(t *testing.T) {
	code, _, stderr := newHarness(t).run("", "login")
	if code != 2 || !strings.Contains(stderr, "--callback") || !strings.Contains(stderr, "/authorize?") {
		t.Errorf("exit = %d, stderr = %q", code, stderr)
	}
}

func TestPurchasesAsMarkdown(t *testing.T) {
	h := newHarness(t)
	h.login(12 * time.Hour)
	code, stdout, stderr := h.run("", "purchases")
	want := "# Purchases 2026-11\n\nTotal: 1024,40 kr, of which discount 12,00 kr\n\n" +
		"- 2026-11-24T20:54:00+01:00 Extra Testveien: 249,80 kr\n  id: A0:/coop-1-1-2\n" +
		"- 2026-11-03T09:05:00+01:00 Obs Prøvesenter: 774,60 kr\n  id: A0:/coop-1-1-1\n"
	if code != 0 || stdout != want || stderr != "" {
		t.Errorf("exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	c := h.fake.Calls[0]
	if c.Query != "month=11&year=2026" || c.Header.Get("X-DeviceId") != "DEV-1" {
		t.Errorf("call = %+v", c)
	}
}

func TestPurchasesSaysWhenTheListIsCutOff(t *testing.T) {
	h := newHarness(t)
	h.login(12 * time.Hour)
	code, stdout, _ := h.run("", "purchases", "--year", "2026", "--month", "11", "--limit", "1", "--json")
	var list purchaseList
	ctltest.OneJSON(t, stdout, &list)
	if code != 0 || !list.Truncated || len(list.Purchases) != 1 || list.Purchases[0].Total != 249.8 || list.Total != 1024.4 {
		t.Errorf("exit = %d, list = %+v", code, list)
	}
}

func TestABadMonthIsAUsageErrorAndCoopsErrorsAreErrors(t *testing.T) {
	h := newHarness(t)
	h.login(12 * time.Hour)
	if code, _, _ := h.run("", "purchases", "--month", "13"); code != 2 || len(h.fake.Calls) != 0 {
		t.Errorf("month 13: exit = %d, calls = %s", code, h.fake.Sent())
	}
	if code, _, _ := h.run("", "purchases", "--year", "2027"); code != 2 {
		t.Errorf("a year ahead: exit = %d", code)
	}
}

func TestReceiptHasEveryLine(t *testing.T) {
	h := newHarness(t)
	h.login(12 * time.Hour)
	code, stdout, stderr := h.run("", "receipt", "A0:/coop-1-1-2")
	want := "# Extra Testveien, 2026-11-24T20:54:00+01:00\n\n- LETTMELK 1L: 31,90 kr\n- EPLE RØDE KG: 14,81 kr (0,988 kg), 5,00 kr off\n\n" +
		"Total: 249,80 kr, of which discount 4,69 kr\nBonus: 11% Frukt & grønt bonus, 2,19 kr\nid: A0:/coop-1-1-2\n"
	if code != 0 || stdout != want {
		t.Errorf("exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}

func TestAnUnknownReceiptIsNotFound(t *testing.T) {
	h := newHarness(t)
	h.login(12 * time.Hour)
	code, stdout, _ := h.run("", "receipt", "A0:/nope", "--json")
	var doc ctltest.ErrorDocument
	ctltest.OneJSON(t, stdout, &doc)
	if code != 3 || doc.Error.Kind != "not_found" || doc.Error.Hint != `run "coopctl purchases" to see the ids.` {
		t.Errorf("exit = %d, error = %+v", code, doc.Error)
	}
	if code, _, _ := h.run("", "receipt-pdf", "A0:/nope"); code != 3 {
		t.Errorf("pdf: exit = %d", code)
	}
}

func TestReceiptPDFIsSavedAndNeverReplaced(t *testing.T) {
	t.Chdir(t.TempDir())
	h := newHarness(t)
	h.login(12 * time.Hour)
	code, stdout, stderr := h.run("", "receipt-pdf", "A0:/coop-1-1-2")
	if code != 0 || !strings.HasPrefix(stdout, "Saved coop-1-1-2.pdf") || h.fake.Calls[0].Query != "receiptId=coop-1-1-2" {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if code, _, _ = h.run("", "receipt-pdf", "A0:/coop-1-1-2"); code != 5 {
		t.Errorf("second run: exit = %d", code)
	}
}

func TestExportFetchesEveryReceiptOfTheMonths(t *testing.T) {
	h := newHarness(t)
	h.login(12 * time.Hour)
	code, stdout, stderr := h.run("", "export", "--month", "11")
	var out exported
	ctltest.OneJSON(t, stdout, &out)
	if code != 0 || len(out.Receipts) != 2 || out.Receipts[1].ID != "A0:/coop-1-1-1" || len(out.Receipts[0].Lines) != 2 ||
		h.fake.Sent() != "GET /user/pay/history/month, GET /user/pay/history/details, GET /user/pay/history/details" {
		t.Errorf("exit = %d, stderr = %q, sent = %s, receipts = %d", code, stderr, h.fake.Sent(), len(out.Receipts))
	}

	code, stdout, _ = h.run("", "export")
	ctltest.OneJSON(t, stdout, &out)
	if code != 0 || len(out.Months) != 11 || len(out.Receipts) != 20 {
		t.Errorf("whole year: exit = %d, months = %v, receipts = %d", code, out.Months, len(out.Receipts))
	}
}

func TestWithoutALoginNothingIsSent(t *testing.T) {
	h := newHarness(t)
	code, _, stderr := h.run("", "purchases")
	if code != 4 || stderr != "Error: not logged in\nHint: run \"coopctl login\", or set COOPCTL_TOKEN.\n" || len(h.fake.Calls) != 0 {
		t.Errorf("exit = %d, stderr = %q, calls = %s", code, stderr, h.fake.Sent())
	}
	h.env[envToken] = "env-token"
	if code, _, _ := h.run("", "purchases"); code != 0 || h.fake.Calls[0].Header.Get("X-Token") != "env-token" {
		t.Errorf("with %s: exit = %d, sent = %s", envToken, code, h.fake.Sent())
	}
}

func TestAnAccessTokenAboutToRunOutIsRenewedFirst(t *testing.T) {
	h := newHarness(t)
	h.login(2 * time.Minute)
	code, _, stderr := h.run("", "purchases")
	if code != 0 || h.fake.Sent() != "POST /oauth/token, GET /user/pay/history/month" || !strings.HasSuffix(h.fake.Calls[1].Header.Get("X-Token"), ".renewed-1") {
		t.Fatalf("exit = %d, stderr = %q, sent = %s", code, stderr, h.fake.Sent())
	}
	// Coop takes a refresh token only once, so the new one is stored, and the
	// device id is kept.
	if got := h.stored(); got.RefreshToken != "refresh-1" || got.Extra["deviceId"] != "DEV-1" {
		t.Errorf("stored = %+v", got)
	}
}

func TestATokenCoopRefusesIsRenewedAndTheRequestSentAgain(t *testing.T) {
	h := newHarness(t)
	h.login(12 * time.Hour)
	h.fake.Handle("GET /user/pay/history/month", func(c ctltest.Call) ctltest.Answer {
		if strings.HasSuffix(c.Header.Get("X-Token"), ".old") {
			return ctltest.Answer{Status: http.StatusUnauthorized, Body: `{"resultCode":"PERMANENT_ERROR","errorCode":"INVALID_TOKEN"}`}
		}
		return ctltest.Answer{Body: month}
	})
	if code, _, stderr := h.run("", "purchases"); code != 0 || h.fake.Sent() != "GET /user/pay/history/month, POST /oauth/token, GET /user/pay/history/month" {
		t.Errorf("exit = %d, stderr = %q, sent = %s", code, stderr, h.fake.Sent())
	}
}

func TestADeadRefreshTokenSaysToLogInAgain(t *testing.T) {
	h := newHarness(t)
	h.login(-time.Hour)
	m := session.Manager{Store: h.tokens}
	s := h.stored()
	s.RefreshToken = "dead-refresh"
	if err := m.Save(s); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := h.run("", "purchases")
	if code != 4 || !strings.Contains(stderr, "run \"coopctl login\" again.") {
		t.Errorf("exit = %d, stderr = %q", code, stderr)
	}
}

func TestStatusLogoutAndRefresh(t *testing.T) {
	h := newHarness(t)
	h.login(12 * time.Hour)
	code, stdout, _ := h.run("", "status")
	if code != 0 || !strings.HasPrefix(stdout, "Logged in.\nAccess token until: 2026-11-28T03:00:00+01:00\n") || len(h.fake.Calls) != 0 {
		t.Errorf("status: exit = %d, stdout = %q", code, stdout)
	}
	code, stdout, _ = h.run("", "refresh", "--json")
	var status loginStatus
	ctltest.OneJSON(t, stdout, &status)
	if code != 0 || h.fake.Sent() != "POST /oauth/token" || !status.LoggedIn || !status.Renewable {
		t.Errorf("refresh: exit = %d, sent = %s, status = %+v", code, h.fake.Sent(), status)
	}
	if code, _, _ := h.run("", "logout"); code != 0 || h.tokens.Secret != "" {
		t.Errorf("logout: exit = %d", code)
	}
	if _, stdout, _ = h.run("", "status"); stdout != "Not logged in. Run \"coopctl login\".\n" {
		t.Errorf("not logged in: %q", stdout)
	}
}

// A login moves to another machine through a pipe, whole and without a
// word to Coop, and leaves the machine it came from.
func TestALoginMovesToAnotherMachine(t *testing.T) {
	from, to := newHarness(t), newHarness(t)
	from.login(12 * time.Hour)
	sent := from.stored()

	code, line, stderr := from.run("", "login", "move")
	if code != 0 || from.tokens.Secret != "" || strings.Contains(stderr, sent.RefreshToken) || !strings.Contains(stderr, "If receiving fails, log in again there.") {
		t.Fatalf("move: exit = %d, stderr = %q, left behind = %q", code, stderr, from.tokens.Secret)
	}
	code, stdout, stderr := to.run(line, "login", "receive")
	if code != 0 || !strings.HasPrefix(stdout, "Received the login.") || strings.Contains(stdout+stderr, sent.RefreshToken) {
		t.Errorf("receive: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if got := to.stored(); got.RefreshToken != sent.RefreshToken || got.AccessToken != sent.AccessToken || got.Extra["deviceId"] != "DEV-1" {
		t.Errorf("received = %+v", got)
	}
	if len(from.fake.Calls)+len(to.fake.Calls) != 0 {
		t.Errorf("the move called Coop: %s %s", from.fake.Sent(), to.fake.Sent())
	}
	if _, stdout, _ = to.run("", "status"); !strings.HasPrefix(stdout, "Logged in.") {
		t.Errorf("status after receive: %q", stdout)
	}
	if code, _, stderr = to.run(line, "login", "receive"); code != 5 || !strings.Contains(stderr, "--replace") {
		t.Errorf("a second receive: exit = %d, stderr = %q", code, stderr)
	}
}
